// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	tfresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

func TestKeepHeaderSensitivity(t *testing.T) {
	decode := func(s string) any {
		var v any
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			t.Fatalf("bad fixture %s: %v", s, err)
		}
		return v
	}
	current := decode(`{
	  "headers": [{"key": "X-Token", "sensitive": true}, {"key": "X-Plain", "sensitive": false}],
	  "environments": {"production": {"headers": [{"key": "X-Env", "sensitive": true}]}}
	}`)
	cases := []struct{ name, out, want string }{
		{"omitted flag is kept, key compared without case",
			`{"headers": [{"key": "x-token", "value": "v"}]}`,
			`{"headers": [{"key": "x-token", "value": "v", "sensitive": true}]}`},
		{"explicit false wins over the current true",
			`{"headers": [{"key": "X-Token", "value": "v", "sensitive": false}]}`,
			`{"headers": [{"key": "X-Token", "value": "v", "sensitive": false}]}`},
		{"current false is kept as false",
			`{"headers": [{"key": "X-Plain", "value": "v"}]}`,
			`{"headers": [{"key": "X-Plain", "value": "v", "sensitive": false}]}`},
		{"a new header stays unset",
			`{"headers": [{"key": "X-New", "value": "v"}]}`,
			`{"headers": [{"key": "X-New", "value": "v"}]}`},
		{"environment headers match within their own environment",
			`{"environments": {"production": {"headers": [{"key": "X-Env", "value": "v"}]}, "development": {"headers": [{"key": "X-Env", "value": "v"}]}}}`,
			`{"environments": {"production": {"headers": [{"key": "X-Env", "value": "v", "sensitive": true}]}, "development": {"headers": [{"key": "X-Env", "value": "v"}]}}}`},
		{"a top-level header does not borrow an environment's flag",
			`{"headers": [{"key": "X-Env", "value": "v"}]}`,
			`{"headers": [{"key": "X-Env", "value": "v"}]}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := decode(c.out)
			keepHeaderSensitivity(out, current)
			if want := decode(c.want); !reflect.DeepEqual(out, want) {
				got, _ := json.Marshal(out)
				t.Fatalf("got %s, want %s", got, c.want)
			}
		})
	}
	// Shapes the service does not promise must not panic.
	keepHeaderSensitivity(nil, nil)
	keepHeaderSensitivity(decode(`{"headers": "x"}`), decode(`{"headers": [1]}`))
	keepHeaderSensitivity(decode(`{"headers": [{"key": "X-Token"}]}`), nil)
}

// Terraform-free check of the replace guard, so CI runs it.
func runDataRequestModifyPlan(t *testing.T, ws string, cfgSensitive any) string {
	t.Helper()
	ctx := context.Background()
	var sresp resource.SchemaResponse
	(&dataRequestResource{}).Schema(ctx, resource.SchemaRequest{}, &sresp)
	objT := sresp.Schema.Type().TerraformType(ctx).(tftypes.Object)
	mk := func(ws string, sens any) tftypes.Value {
		vals := map[string]tftypes.Value{}
		for name, at := range objT.AttributeTypes {
			vals[name] = tftypes.NewValue(at, nil)
		}
		vals["data_request_id"] = tftypes.NewValue(tftypes.String, "zzunit")
		vals["workspace_id"] = tftypes.NewValue(tftypes.String, ws)
		vals["sensitive"] = tftypes.NewValue(tftypes.Bool, sens)
		return tftypes.NewValue(objT, vals)
	}
	plan := tfsdk.Plan{Schema: sresp.Schema, Raw: mk(ws, true)}
	state := tfsdk.State{Schema: sresp.Schema, Raw: mk("w1", true)}
	cfg := tfsdk.Config{Schema: sresp.Schema, Raw: mk(ws, cfgSensitive)}
	resp := resource.ModifyPlanResponse{Plan: plan}
	(&dataRequestResource{}).ModifyPlan(ctx, resource.ModifyPlanRequest{Plan: plan, State: state, Config: cfg}, &resp)
	var b strings.Builder
	for _, d := range resp.Diagnostics {
		b.WriteString(d.Summary() + "\n")
	}
	return b.String()
}

func TestDataRequestModifyPlan_ReplaceGuard(t *testing.T) {
	if got := runDataRequestModifyPlan(t, "w2", nil); !strings.Contains(got, dataRequestReplaceSensitiveSummary) {
		t.Fatalf("a workspace change with sensitive omitted on a sensitive data request must be refused, got %q", got)
	}
	if got := runDataRequestModifyPlan(t, "w2", true); got != "" {
		t.Fatalf("an explicit sensitive must let the replacement through, got %q", got)
	}
	if got := runDataRequestModifyPlan(t, "w1", nil); got != "" {
		t.Fatalf("an in-place update must not trip the replace guard, got %q", got)
	}
}

// fakeDataRequests stores what a PATCH leaves out as unset, as the live service does (measured
// 2026-12-04): a missing `sensitive` becomes false, and the webhook is replaced as sent, so a header
// without `sensitive` loses the flag.
type fakeDataRequests struct {
	mu      sync.Mutex
	objects map[string]map[string]any
	patches []string
	// withholdHeaderValues models a service whose read leaves webhook header values out and whose
	// PATCH rejects a header without one (the hypothesis for the 2026-12-29 nightly failure).
	withholdHeaderValues bool
}

// headersLackValue reports whether a webhook in a request body has a header without a value.
func headersLackValue(body map[string]any) bool {
	wh, _ := body["webhook"].(map[string]any)
	hs, _ := wh["headers"].([]any)
	for _, h := range hs {
		m, _ := h.(map[string]any)
		if v, _ := m["value"].(string); v == "" {
			return true
		}
	}
	return false
}

// withoutHeaderValues returns a deep copy of a stored record with webhook header values removed.
func withoutHeaderValues(obj map[string]any) map[string]any {
	raw, _ := json.Marshal(obj)
	var cp map[string]any
	_ = json.Unmarshal(raw, &cp)
	wh, _ := cp["webhook"].(map[string]any)
	hs, _ := wh["headers"].([]any)
	for _, h := range hs {
		if m, ok := h.(map[string]any); ok {
			delete(m, "value")
		}
	}
	return cp
}

func (f *fakeDataRequests) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/sdk/data-requests":
		if _, ok := body["sensitive"]; !ok {
			body["sensitive"] = false
		}
		f.objects["/sdk/data-requests/"+fmt.Sprint(body["dataRequestId"])] = body
		writeJSON(w, http.StatusCreated, body)
	case strings.HasPrefix(r.URL.Path, "/sdk/data-requests/"):
		obj, ok := f.objects[r.URL.Path]
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"message": "not found"})
			return
		}
		switch r.Method {
		case http.MethodGet:
			if f.withholdHeaderValues {
				writeJSON(w, http.StatusOK, withoutHeaderValues(obj))
				return
			}
			writeJSON(w, http.StatusOK, obj)
		case http.MethodPatch:
			f.patches = append(f.patches, string(raw))
			if f.withholdHeaderValues && headersLackValue(body) {
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"__type": "ValidationException", "message": "webhook.headers[0].value is required."})
				return
			}
			if _, ok := body["sensitive"]; !ok {
				body["sensitive"] = false
			}
			for k, v := range body {
				obj[k] = v
			}
			writeJSON(w, http.StatusOK, obj)
		case http.MethodDelete:
			delete(f.objects, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		}
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"message": "no route"})
	}
}

// markInConsole stands in for console edits made outside Terraform.
func (f *fakeDataRequests) markInConsole(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	obj := f.objects["/sdk/data-requests/"+id]
	obj["sensitive"] = true
	wh, _ := obj["webhook"].(map[string]any)
	for _, h := range wh["headers"].([]any) {
		h.(map[string]any)["sensitive"] = true
	}
}

func (f *fakeDataRequests) want(id string, sensitive, header bool) tfresource.TestCheckFunc {
	return func(*terraform.State) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		obj := f.objects["/sdk/data-requests/"+id]
		wh, _ := obj["webhook"].(map[string]any)
		hs, _ := wh["headers"].([]any)
		h0, _ := hs[0].(map[string]any)
		hv, _ := h0["sensitive"].(bool)
		if obj["sensitive"] != sensitive || hv != header {
			return fmt.Errorf("service holds sensitive=%v header sensitive=%v, want %v and %v; PATCH bodies: %v",
				obj["sensitive"], h0["sensitive"], sensitive, header, f.patches)
		}
		return nil
	}
}

func dataRequestSensitiveConfig(url, door, extraProp, extra string) string {
	webhook := `webhook = {
    implementation = "external"
    method         = "POST"
    send_context   = false
    url            = "https://example.com/webhook/"
    headers        = [{ key = "X-Probe", value = "placeholder" }]
  }`
	if door == "json" {
		webhook = `webhook_json = jsonencode({
    implementation = "external"
    method         = "POST"
    sendContext    = false
    url            = "https://example.com/webhook/"
    headers        = [{ key = "X-Probe", value = "placeholder" }]
  })`
	}
	return woProviderBlock(url) + fmt.Sprintf(`
resource "acxd_data_request" "t" {
  data_request_id = "zzprobeDRSens"
  type            = "object"
  %s
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" }%s } })
  %s
}`, webhook, extraProp, extra)
}

// An unrelated edit keeps both flags set in the console, through either webhook front door; the
// console change shows on refresh; an explicit false turns the top-level flag off.
func TestDataRequestSensitive_UnrelatedEditKeepsFlags(t *testing.T) {
	requireTerraformBinary(t)
	for _, tc := range []struct {
		door     string
		withhold bool
	}{{"typed", false}, {"json", false}, {"typed", true}, {"json", true}} {
		door := tc.door
		name := door
		if tc.withhold {
			// The provider sends header values from configuration, so a read that withholds them
			// must change nothing here.
			name += "/read_withholds_header_values"
		}
		t.Run(name, func(t *testing.T) {
			fake := &fakeDataRequests{objects: map[string]map[string]any{}, withholdHeaderValues: tc.withhold}
			srv := httptest.NewServer(fake)
			t.Cleanup(srv.Close)
			const id, addr = "zzprobeDRSens", "acxd_data_request.t"
			cfg := func(extraProp, extra string) string {
				return dataRequestSensitiveConfig(srv.URL, door, extraProp, extra)
			}
			tfresource.UnitTest(t, tfresource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []tfresource.TestStep{
					{Config: cfg("", ""), Check: tfresource.ComposeAggregateTestCheckFunc(
						tfresource.TestCheckResourceAttr(addr, "sensitive", "false"), fake.want(id, false, false))},
					{
						PreConfig: func() { fake.markInConsole(id) },
						Config:    cfg("", ""),
						ConfigPlanChecks: tfresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
							plancheck.ExpectEmptyPlan(),
						}},
						Check: tfresource.TestCheckResourceAttr(addr, "sensitive", "true"),
					},
					{
						Config: cfg(`, note = { type = "string" }`, ""),
						Check: tfresource.ComposeAggregateTestCheckFunc(
							fake.want(id, true, true), tfresource.TestCheckResourceAttr(addr, "sensitive", "true")),
					},
					{Config: cfg(`, note = { type = "string" }`, ""), PlanOnly: true},
					{Config: cfg(`, note = { type = "string" }`, "sensitive = false"), Check: fake.want(id, false, true)},
				},
			})
		})
	}
}

// A create, including the create half of a replacement, plans an omitted flag as false, so a
// replacement that drops it reads `true -> false` instead of `(known after apply)`.
func TestSensitivityFlags_CreatePlansOmittedAsFalse(t *testing.T) {
	type planner interface {
		resource.Resource
		resource.ResourceWithModifyPlan
	}
	cases := []struct {
		name string
		r    planner
		attr string
	}{
		{"slot_type", &slotTypeResource{}, "sensitive"},
		{"modality", &modalityResource{}, "is_sensitive"},
		{"data_request", &dataRequestResource{}, "sensitive"},
	}
	for _, c := range cases {
		run := func(cfgVal any) tftypes.Value {
			ctx := context.Background()
			var sresp resource.SchemaResponse
			c.r.Schema(ctx, resource.SchemaRequest{}, &sresp)
			objT := sresp.Schema.Type().TerraformType(ctx).(tftypes.Object)
			mk := func(v any) tftypes.Value {
				vals := map[string]tftypes.Value{}
				for name, at := range objT.AttributeTypes {
					vals[name] = tftypes.NewValue(at, nil)
				}
				vals[c.attr] = tftypes.NewValue(tftypes.Bool, v)
				return tftypes.NewValue(objT, vals)
			}
			plan := tfsdk.Plan{Schema: sresp.Schema, Raw: mk(tftypes.UnknownValue)}
			req := resource.ModifyPlanRequest{
				Plan:   plan,
				State:  tfsdk.State{Schema: sresp.Schema, Raw: tftypes.NewValue(objT, nil)},
				Config: tfsdk.Config{Schema: sresp.Schema, Raw: mk(cfgVal)},
			}
			resp := resource.ModifyPlanResponse{Plan: plan}
			c.r.ModifyPlan(ctx, req, &resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("%s: %v", c.name, resp.Diagnostics)
			}
			got, _, err := tftypes.WalkAttributePath(resp.Plan.Raw, tftypes.NewAttributePath().WithAttributeName(c.attr))
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			return got.(tftypes.Value)
		}
		t.Run(c.name, func(t *testing.T) {
			if got := run(nil); !got.Equal(tftypes.NewValue(tftypes.Bool, false)) {
				t.Fatalf("omitted %s on create planned %v, want false", c.attr, got)
			}
			if got := run(tftypes.UnknownValue); got.IsKnown() {
				t.Fatalf("a %s known only after apply must stay unknown, got %v", c.attr, got)
			}
		})
	}
}

func TestKeepSchemaSensitivity(t *testing.T) {
	decode := func(s string) any {
		var v any
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			t.Fatalf("bad fixture %s: %v", s, err)
		}
		return v
	}
	current := decode(`{"type": "object", "properties": {
	  "acct": {"type": "string", "isSensitive": true},
	  "name": {"type": "string", "isSensitive": false},
	  "cards": {"type": "array", "items": {"type": "object", "properties": {"pan": {"type": "string", "isSensitive": true}}}}
	}}`)
	cases := []struct{ name, out, want string }{
		{"an omitted mark is kept",
			`{"type": "object", "properties": {"acct": {"type": "string"}}}`,
			`{"type": "object", "properties": {"acct": {"type": "string", "isSensitive": true}}}`},
		{"an explicit false wins",
			`{"type": "object", "properties": {"acct": {"type": "string", "isSensitive": false}}}`,
			`{"type": "object", "properties": {"acct": {"type": "string", "isSensitive": false}}}`},
		{"a current false is kept as false",
			`{"type": "object", "properties": {"name": {"type": "string"}}}`,
			`{"type": "object", "properties": {"name": {"type": "string", "isSensitive": false}}}`},
		{"nested under items",
			`{"type": "object", "properties": {"cards": {"type": "array", "items": {"type": "object", "properties": {"pan": {"type": "string"}}}}}}`,
			`{"type": "object", "properties": {"cards": {"type": "array", "items": {"type": "object", "properties": {"pan": {"type": "string", "isSensitive": true}}}}}}`},
		{"a property the service does not have stays unset",
			`{"type": "object", "properties": {"new": {"type": "string"}}}`,
			`{"type": "object", "properties": {"new": {"type": "string"}}}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := decode(c.out)
			keepSchemaSensitivity(out, current)
			if want := decode(c.want); !reflect.DeepEqual(out, want) {
				got, _ := json.Marshal(out)
				t.Fatalf("got %s, want %s", got, c.want)
			}
		})
	}
	keepSchemaSensitivity(nil, current)
	keepSchemaSensitivity(decode(`{"properties": {"acct": "x"}}`), current)
	keepSchemaSensitivity(decode(`[{"a": 1}, {"b": 2}]`), decode(`[{"isSensitive": true}]`))
}

// The configured schema reaches the service with its `isSensitive` marks, and an unrelated edit
// keeps a mark set in the console that the configuration does not declare.
func TestDataRequestSchemaSensitivity_EndToEnd(t *testing.T) {
	requireTerraformBinary(t)
	fake := &fakeDataRequests{objects: map[string]map[string]any{}}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	const id = "zzprobeDRSchemaSens"
	path := "/sdk/data-requests/" + id
	cfg := func(extraProp string) string {
		return woProviderBlock(srv.URL) + fmt.Sprintf(`
resource "acxd_data_request" "t" {
  data_request_id = %q
  type            = "object"
  webhook = {
    implementation = "external"
    method         = "POST"
    send_context   = false
    url            = "https://example.com/webhook/"
  }
  request_schema  = jsonencode({ type = "object", properties = { acct = { type = "string" } } })
  response_schema = jsonencode({ type = "object", properties = { pin = { type = "string", isSensitive = true }%s } })
}`, id, extraProp)
	}
	mark := func(schemaKey, prop string) any {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		s, _ := fake.objects[path][schemaKey].(map[string]any)
		props, _ := s["properties"].(map[string]any)
		p, _ := props[prop].(map[string]any)
		return p["isSensitive"]
	}
	want := func(schemaKey, prop string, v bool) tfresource.TestCheckFunc {
		return func(*terraform.State) error {
			if got := mark(schemaKey, prop); got != v {
				return fmt.Errorf("service %s.%s isSensitive = %v, want %v; PATCH bodies: %v", schemaKey, prop, got, v, fake.patches)
			}
			return nil
		}
	}
	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []tfresource.TestStep{
			{Config: cfg(""), Check: want("responseSchema", "pin", true)},
			{Config: cfg(""), PlanOnly: true},
			{
				PreConfig: func() {
					fake.mu.Lock()
					defer fake.mu.Unlock()
					s := fake.objects[path]["requestSchema"].(map[string]any)
					s["properties"].(map[string]any)["acct"].(map[string]any)["isSensitive"] = true
				},
				Config: cfg(`, note = { type = "string" }`),
				Check: tfresource.ComposeAggregateTestCheckFunc(
					want("requestSchema", "acct", true), want("responseSchema", "pin", true)),
			},
			{Config: cfg(`, note = { type = "string" }`), PlanOnly: true},
		},
	})
}

// The out-of-band edit in TestAccDataRequestSensitive_unrelatedEditKeepsFlags must set its scenario
// up against a service whose read withholds header values and whose PATCH requires them. Echoing
// the header as read gets the 400 the 2026-12-29 nightly run saw; drConsoleEditBody does not.
func TestDRConsoleEditBody_ReadWithholdsHeaderValues(t *testing.T) {
	fake := &fakeDataRequests{objects: map[string]map[string]any{}, withholdHeaderValues: true}
	c := newTestClient(t, fake)
	ctx := context.Background()
	const path = "/sdk/data-requests/zzprobeAccDRSens"
	if _, err := c.Do(ctx, "POST", "/sdk/data-requests", map[string]any{
		"dataRequestId": "zzprobeAccDRSens", "type": "object",
		"webhook": map[string]any{"implementation": "external", "method": "POST",
			"url": "https://example.com/webhook/", "headers": []any{map[string]any{"key": "X-Probe", "value": "placeholder"}}},
		"responseSchema": map[string]any{"type": "object"},
	}); err != nil {
		t.Fatalf("create: %v", err)
	}
	read := func() map[string]any {
		res, err := c.Do(ctx, "GET", path, nil)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		return res.Body
	}

	got := read()
	wh, _ := got["webhook"].(map[string]any)
	wh["headers"].([]any)[0].(map[string]any)["sensitive"] = true
	res, err := c.Do(ctx, "PATCH", path, map[string]any{"type": got["type"], "webhook": wh, "sensitive": true})
	if err == nil || res == nil || res.Status != http.StatusBadRequest {
		t.Fatalf("echoing a header read without its value must be the 400 the service answers, got status %v, err %v", res, err)
	}

	body, err := drConsoleEditBody(read(), "placeholder")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(ctx, "PATCH", path, body); err != nil {
		t.Fatalf("the console-edit PATCH must set the scenario up: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	stored := fake.objects[path]
	h0 := stored["webhook"].(map[string]any)["headers"].([]any)[0].(map[string]any)
	if stored["sensitive"] != true || h0["sensitive"] != true || h0["value"] != "placeholder" {
		t.Fatalf("stored %v; want sensitive data request and header, header value kept", stored)
	}
}
