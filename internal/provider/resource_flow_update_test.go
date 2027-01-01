// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	rschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Locks on the one thing acxd_flow's Update can get wrong silently.
//
// `untrained` and `main_language_code` used to reach a request body only from Create, so
// changing either planned as an in-place update, applied clean, and changed nothing at the
// service — and because steady-state Read left them alone, no later plan revealed it. For
// `untrained` that is not cosmetic: an untrained flow does not capture NLX.Date/NLX.Number
// slots, so a user setting it false to FIX slot capture was told the fix had landed when it had
// not.
//
// A live probe against the service settled the fix: `PATCH /sdk/flows/{id}` carrying only
// scalars returns 200, the values read back, and the node tree survives. So they belong in
// Update's body, and these tests pin that body — an attribute that reaches Update without
// appearing in the request is a no-op apply, which is the whole defect.

// flowUpdateBody builds Update's PATCH with flowPatchBody, the builder Update calls, sends it to a
// fake server the way Update does, and returns the body that arrived, or nil when there was nothing
// to send. TestFlowUpdate_UsesPatchBodyBuilder pins Update to the builder, and
// TestFlowUpdate_ThroughTheRealUpdate drives Update itself, so the wiring is covered too.
func flowUpdateBody(t *testing.T, plan, prior flowModel) map[string]any {
	t.Helper()
	var sent map[string]any
	var method, path string
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&sent)
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	body, err := flowPatchBody(plan, prior)
	if err != nil {
		t.Fatalf("flowPatchBody: %v", err)
	}
	if len(body) > 0 && plan.FlowID.ValueString() != "" {
		if _, err := c.Do(t.Context(), "PATCH", "/sdk/flows/"+plan.FlowID.ValueString(), body); err != nil {
			t.Fatalf("PATCH failed: %v", err)
		}
	}
	if sent != nil && (method != http.MethodPatch || path != "/sdk/flows/"+plan.FlowID.ValueString()) {
		t.Fatalf("wrong request: %s %s (nodes must never be sent, and only this path is safe)", method, path)
	}
	return sent
}

// flowFixture is a single-language flow with no AI description, which is what ModifyPlan plans for
// a flow whose configuration sets neither.
func flowFixture(desc string, untrained bool, lang string) flowModel {
	return flowModel{
		ID:            types.StringValue("zzprobeFlow"),
		FlowID:        types.StringValue("zzprobeFlow"),
		Description:   types.StringValue(desc),
		Untrained:     types.BoolValue(untrained),
		MainLanguage:  types.StringValue(lang),
		NodesJSON:     types.StringValue(`{}`),
		AIDescription: types.StringNull(),
		LanguageCodes: stringListValue([]string{lang}),
		// Typed nulls: a zero-value Object or List has no element type, and setting one fails.
		Metadata:         types.ObjectNull(flowMetadataAttrTypes),
		ContextVariables: types.ListNull(flowContextVariableType()),
		MCPJSON:          types.StringNull(),
	}
}

func TestFlowUpdate_PatchesEachChangedScalar(t *testing.T) {
	base := flowFixture("before", true, "en-US")

	t.Run("untrained alone is sent", func(t *testing.T) {
		plan := flowFixture("before", false, "en-US")
		body := flowUpdateBody(t, plan, base)
		if body == nil {
			t.Fatal("no PATCH issued: flipping untrained would apply clean and change nothing at " +
				"the service, which is the silent-corruption bug this test exists for")
		}
		if v, ok := body["untrained"].(bool); !ok || v {
			t.Errorf("untrained not sent as false: %#v", body)
		}
		if _, ok := body["description"]; ok {
			t.Error("description was re-asserted although it did not change")
		}
	})

	t.Run("main_language_code carries languageCodes with it", func(t *testing.T) {
		plan := flowFixture("before", true, "en-GB")
		body := flowUpdateBody(t, plan, base)
		if body == nil {
			t.Fatal("no PATCH issued for a main_language_code change")
		}
		if body["mainLanguageCode"] != "en-GB" {
			t.Errorf("mainLanguageCode = %#v, want en-GB", body["mainLanguageCode"])
		}
		// body() derives languageCodes from mainLanguageCode on create, so an update that moved
		// one without the other would leave the flow claiming a language it no longer speaks.
		lc, ok := body["languageCodes"].([]any)
		if !ok || len(lc) != 1 || lc[0] != "en-GB" {
			t.Errorf("languageCodes = %#v, want [en-GB]", body["languageCodes"])
		}
	})

	t.Run("description alone is sent", func(t *testing.T) {
		plan := flowFixture("after", true, "en-US")
		body := flowUpdateBody(t, plan, base)
		if body == nil || body["description"] != "after" {
			t.Errorf("description not patched: %#v", body)
		}
		if _, ok := body["untrained"]; ok {
			t.Error("untrained was re-asserted although it did not change")
		}
	})

	t.Run("all three at once", func(t *testing.T) {
		plan := flowFixture("after", false, "en-GB")
		body := flowUpdateBody(t, plan, base)
		got := flowBodyKeys(body)
		want := []string{"description", "languageCodes", "mainLanguageCode", "untrained"}
		if len(got) != len(want) {
			t.Fatalf("body keys = %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("body keys = %v, want %v", got, want)
			}
		}
	})

	t.Run("nodes are NEVER sent", func(t *testing.T) {
		// Sending nodes is what corrupts the build-time conversation tree; nodes_json forces
		// replacement precisely so it cannot arrive here.
		plan := flowFixture("after", false, "en-GB")
		plan.NodesJSON = types.StringValue(`{"a":{"type":"start"}}`)
		body := flowUpdateBody(t, plan, base)
		for _, forbidden := range []string{"nodes", "nodesJson", "slotTypes"} {
			if _, ok := body[forbidden]; ok {
				t.Errorf("%q reached the PATCH body: this is the request that breaks the build tree", forbidden)
			}
		}
	})

	t.Run("no change means no API call", func(t *testing.T) {
		if body := flowUpdateBody(t, base, base); body != nil {
			t.Errorf("PATCH issued for pure Computed churn: %#v", body)
		}
	})
}

func flowBodyKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TestFlowUpdateCoversEveryConfigurableAttribute states, as data, how a change to each attribute
// reaches the service. Anything absent is a silent no-op waiting to happen.
func TestFlowUpdateCoversEveryConfigurableAttribute(t *testing.T) {
	handling := map[string]string{
		"flow_id":            "replace (RequiresReplace)",
		"nodes_json":         "replace (RequiresReplace)",
		"slot_types":         "replace (listRequiresReplace)",
		"description":        "PATCH",
		"untrained":          "PATCH",
		"main_language_code": "PATCH",
		"ai_description":     "PATCH",
		"language_codes":     "PATCH (with mainLanguageCode)",
		"metadata":           "PATCH",
		"context_variables":  "PATCH",
		"mcp_json":           "PATCH",
		// Not a PATCH: there is no move-between-workspaces operation, and there could not be a safe
		// one — a workspace is the tenancy boundary, so a different workspace is a different object.
		"workspace_id": "replace (RequiresReplace)",
	}
	var sr = flowSchemaForTest(t)
	for name := range sr.Attributes {
		if name == "id" {
			continue // Computed-only, not a user-facing change
		}
		if _, ok := handling[name]; !ok {
			t.Errorf("acxd_flow.%s is configurable but this test does not say how a change to it "+
				"reaches the service. It must be in Update's PATCH body or force replacement; if "+
				"neither, changing it is a silent no-op.", name)
		}
	}
}

func flowSchemaForTest(t *testing.T) rschema.Schema {
	t.Helper()
	var sr resource.SchemaResponse
	NewFlowResource().Schema(t.Context(), resource.SchemaRequest{}, &sr)
	return sr.Schema
}

// TestFlowUpdate_UsesPatchBodyBuilder pins Update to flowPatchBody: the tests above assert the
// builder's body, which is only the provider's body while Update builds nothing of its own. A key
// assigned inline in Update would be a field those tests never see.
func TestFlowUpdate_UsesPatchBodyBuilder(t *testing.T) {
	src, err := os.ReadFile("resource_flow.go")
	if err != nil {
		t.Fatalf("read source: %v", err)
	}
	body := string(src)
	start := strings.Index(body, "func (r *flowResource) Update(")
	if start < 0 {
		t.Fatal("Update not found")
	}
	end := strings.Index(body[start:], "\nfunc ")
	updateSrc := body[start : start+end]
	if !strings.Contains(updateSrc, "flowPatchBody(") {
		t.Error("Update no longer calls flowPatchBody, so the PATCH-body tests assert a body the provider does not send")
	}
	if m := regexp.MustCompile(`body\["\w+"\]\s*=`).FindString(updateSrc); m != "" {
		t.Errorf("Update assigns %s itself: build the body in flowPatchBody, where the tests can see it", m)
	}
}

// TestFlowPatchBody pins the in-place wire contract for the attributes added with it: what reaches
// a PATCH, what never does, and the two updates that stop instead of sending.
func TestFlowPatchBody(t *testing.T) {
	base := flowFixture("same", true, "en-US")
	withAI := func(m flowModel, v types.String) flowModel { m.AIDescription = v; return m }
	withCodes := func(m flowModel, codes types.List) flowModel { m.LanguageCodes = codes; return m }
	withMain := func(m flowModel, lang string) flowModel { m.MainLanguage = types.StringValue(lang); return m }

	t.Run("an AI description change sends only aiDescription", func(t *testing.T) {
		body, err := flowPatchBody(withAI(base, types.StringValue("b")), withAI(base, types.StringValue("a")))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(body, map[string]any{"aiDescription": "b"}) {
			t.Errorf("body = %#v, want only aiDescription", body)
		}
	})
	t.Run("null to empty sends nothing", func(t *testing.T) {
		body, err := flowPatchBody(withAI(base, types.StringValue("")), base)
		if err != nil || len(body) != 0 {
			t.Errorf("body = %#v, err = %v; want nothing sent: the flow has no AI description to clear", body, err)
		}
	})
	t.Run("an AI description clear is sent as an empty string", func(t *testing.T) {
		body, err := flowPatchBody(withAI(base, types.StringValue("")), withAI(base, types.StringValue("x")))
		if err != nil || !reflect.DeepEqual(body, map[string]any{"aiDescription": ""}) {
			t.Errorf("body = %#v, err = %v; want aiDescription \"\"", body, err)
		}
	})
	t.Run("a description clear is refused", func(t *testing.T) {
		plan := base
		plan.Description = types.StringValue("")
		_, err := flowPatchBody(plan, base)
		var pe *flowPatchError
		if !errors.As(err, &pe) || pe.attr != "description" || pe.summary != ignoredClearSummary("description") {
			t.Errorf("err = %#v, want the refusal on description", err)
		}
	})
	t.Run("adding a language sends the pair", func(t *testing.T) {
		body, err := flowPatchBody(withCodes(base, stringListValue([]string{"en-US", "fr-CA"})), base)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]any{"mainLanguageCode": "en-US", "languageCodes": []any{"en-US", "fr-CA"}}
		if !reflect.DeepEqual(body, want) {
			t.Errorf("body = %#v, want %#v", body, want)
		}
	})
	t.Run("a main change sends the planned list with it", func(t *testing.T) {
		prior := withCodes(base, stringListValue([]string{"en-US", "fr-CA"}))
		plan := withCodes(withMain(base, "en-GB"), stringListValue([]string{"en-GB", "fr-CA"}))
		body, err := flowPatchBody(plan, prior)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]any{"mainLanguageCode": "en-GB", "languageCodes": []any{"en-GB", "fr-CA"}}
		if !reflect.DeepEqual(body, want) {
			t.Errorf("body = %#v, want %#v", body, want)
		}
	})
	for name, codes := range map[string]types.List{
		"null":    types.ListNull(types.StringType),
		"unknown": types.ListUnknown(types.StringType),
	} {
		t.Run("a main change with a "+name+" list is refused", func(t *testing.T) {
			_, err := flowPatchBody(withCodes(withMain(base, "en-GB"), codes), base)
			var pe *flowPatchError
			if !errors.As(err, &pe) || pe.attr != "language_codes" || pe.summary != flowLanguagesSummary {
				t.Errorf("err = %#v, want the languages refusal on language_codes", err)
			}
		})
	}
	t.Run("an unchanged AI description is never re-asserted", func(t *testing.T) {
		prior := withAI(base, types.StringValue("same"))
		plan := prior
		plan.Description = types.StringValue("changed")
		body, err := flowPatchBody(plan, prior)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := body["aiDescription"]; ok {
			t.Errorf("aiDescription re-asserted although it did not change: %#v", body)
		}
	})
	t.Run("nodes and slotTypes are never sent", func(t *testing.T) {
		plan := withCodes(withMain(withAI(base, types.StringValue("new")), "en-GB"), stringListValue([]string{"en-GB"}))
		plan.NodesJSON = types.StringValue(`{"a":{"type":"start"}}`)
		plan.SlotTypes = []slotTypeModel{{Name: types.StringValue("customerId"), Type: types.StringValue("NLX.AlphaNumeric"), Sensitive: types.BoolValue(true),
			Regex: types.StringNull(), Examples: types.ListNull(types.StringType)}}
		body, err := flowPatchBody(plan, base)
		if err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{"nodes", "nodesJson", "slotTypes"} {
			if _, ok := body[forbidden]; ok {
				t.Errorf("%q reached the PATCH body: this is the request that breaks the build tree", forbidden)
			}
		}
	})
}

// TestFlowUpdate_ThroughTheRealUpdate drives flowResource.Update itself, with plan and state built
// through tfsdk, so the wiring between the builder, the PATCH and the state write is covered.
func TestFlowUpdate_ThroughTheRealUpdate(t *testing.T) {
	s := flowSchemaForTest(t)
	run := func(t *testing.T, plan, prior flowModel) (*resource.UpdateResponse, []map[string]any) {
		t.Helper()
		var mu sync.Mutex
		var patches []map[string]any
		c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPatch || r.URL.Path != "/sdk/flows/zzprobeFlow" {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			}
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			mu.Lock()
			patches = append(patches, b)
			mu.Unlock()
			w.Header().Set("content-type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		}))
		req := resource.UpdateRequest{
			Plan:  tfsdk.Plan{Schema: s, Raw: objectOf(t, s, nil)},
			State: tfsdk.State{Schema: s, Raw: objectOf(t, s, nil)},
		}
		if d := req.Plan.Set(t.Context(), &plan); d.HasError() {
			t.Fatalf("plan: %v", d)
		}
		if d := req.State.Set(t.Context(), &prior); d.HasError() {
			t.Fatalf("state: %v", d)
		}
		resp := &resource.UpdateResponse{State: tfsdk.State{Schema: s, Raw: req.State.Raw}}
		(&flowResource{c: c}).Update(t.Context(), req, resp)
		return resp, patches
	}

	t.Run("a bilingual main change sends the derived pair", func(t *testing.T) {
		prior := flowFixture("same", true, "en-US")
		prior.LanguageCodes = stringListValue([]string{"en-US", "fr-CA"})
		plan := flowFixture("same", true, "en-GB")
		plan.LanguageCodes = stringListValue([]string{"en-GB", "fr-CA"})
		resp, patches := run(t, plan, prior)
		if resp.Diagnostics.HasError() {
			t.Fatalf("diagnostics: %v", resp.Diagnostics)
		}
		want := []map[string]any{{"mainLanguageCode": "en-GB", "languageCodes": []any{"en-GB", "fr-CA"}}}
		if !reflect.DeepEqual(patches, want) {
			t.Errorf("PATCHes = %#v, want %#v", patches, want)
		}
		var got types.List
		resp.State.GetAttribute(t.Context(), path.Root("language_codes"), &got)
		if !got.Equal(stringListValue([]string{"en-GB", "fr-CA"})) {
			t.Errorf("state language_codes = %v, want [en-GB fr-CA]", got)
		}
	})
	t.Run("a description clear stops before the PATCH", func(t *testing.T) {
		prior := flowFixture("same", true, "en-US")
		plan := prior
		plan.Description = types.StringValue("")
		resp, patches := run(t, plan, prior)
		if !resp.Diagnostics.HasError() || resp.Diagnostics[0].Summary() != ignoredClearSummary("description") {
			t.Errorf("diagnostics = %v, want the in-place clear refusal", resp.Diagnostics)
		}
		if len(patches) != 0 {
			t.Errorf("PATCH sent although the update was refused: %#v", patches)
		}
	})
}
