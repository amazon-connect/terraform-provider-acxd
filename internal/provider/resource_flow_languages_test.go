// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// Locks on `ai_description` and `language_codes`, the two attributes whose absence let a
// replacement silently re-create a flow en-US only and without its AI description (verified live:
// an imported en-US + fr-CA flow with an AI description lost both on its first nodes_json edit).
//
// The write side: what a create sends, and that a configuration setting neither still sends the body
// it always did. The read side: how a flow record settles each attribute, including the one place a
// missing key is information rather than silence.

func flowBodyModel() flowModel {
	return flowModel{
		FlowID:        types.StringValue(flowCreateTestID),
		NodesJSON:     types.StringValue(flowCreateTestNodes),
		Description:   types.StringNull(),
		Untrained:     types.BoolNull(),
		MainLanguage:  types.StringNull(),
		AIDescription: types.StringNull(),
		LanguageCodes: types.ListNull(types.StringType),
	}
}

func TestFlowBody_LanguagesAndAIDescription(t *testing.T) {
	// The backward-compatibility lock: a configuration that sets neither sends exactly the keys a
	// create sent before either attribute existed.
	for _, ai := range []types.String{types.StringNull(), types.StringUnknown()} {
		for _, codes := range []types.List{types.ListNull(types.StringType), types.ListUnknown(types.StringType)} {
			m := flowBodyModel()
			m.AIDescription, m.LanguageCodes = ai, codes
			body, err := m.body()
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"description", "flowId", "languageCodes", "mainLanguageCode", "nodes", "slotTypes", "untrained"}
			if got := flowBodyKeys(body); !reflect.DeepEqual(got, want) {
				t.Errorf("ai %v, list %v: keys = %v, want %v", ai, codes, got, want)
			}
			if !reflect.DeepEqual(body["languageCodes"], []any{"en-US"}) {
				t.Errorf("languageCodes = %#v, want [en-US]", body["languageCodes"])
			}
		}
	}

	t.Run("both set are sent verbatim", func(t *testing.T) {
		m := flowBodyModel()
		m.AIDescription = types.StringValue("Routes balance questions")
		m.LanguageCodes = stringListValue([]string{"en-US", "fr-CA"})
		body, err := m.body()
		if err != nil {
			t.Fatal(err)
		}
		if body["aiDescription"] != "Routes balance questions" {
			t.Errorf("aiDescription = %#v", body["aiDescription"])
		}
		if !reflect.DeepEqual(body["languageCodes"], []any{"en-US", "fr-CA"}) {
			t.Errorf("languageCodes = %#v", body["languageCodes"])
		}
		if body["mainLanguageCode"] != "en-US" {
			t.Errorf("mainLanguageCode = %#v", body["mainLanguageCode"])
		}
	})

	t.Run("an empty AI description sends no key", func(t *testing.T) {
		m := flowBodyModel()
		m.AIDescription = types.StringValue("")
		body, err := m.body()
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := body["aiDescription"]; ok {
			t.Errorf("aiDescription sent for \"\": %#v", body)
		}
	})
}

func TestRefreshAIDescription(t *testing.T) {
	record := func(extra map[string]any) map[string]any {
		b := map[string]any{"flowId": flowCreateTestID}
		for k, v := range extra {
			b[k] = v
		}
		return b
	}
	for _, tc := range []struct {
		name  string
		body  map[string]any
		prior types.String
		want  types.String
	}{
		{"absent clears a prior value", record(nil), types.StringValue("X"), types.StringNull()},
		{"absent with a null prior", record(nil), types.StringNull(), types.StringNull()},
		{"absent keeps a configured empty string", record(nil), types.StringValue(""), types.StringValue("")},
		{"JSON null is absent", record(map[string]any{"aiDescription": nil}), types.StringValue("X"), types.StringNull()},
		{"JSON null keeps a configured empty string", record(map[string]any{"aiDescription": nil}), types.StringValue(""), types.StringValue("")},
		{"empty string with a null prior", record(map[string]any{"aiDescription": ""}), types.StringNull(), types.StringNull()},
		{"a console edit is adopted", record(map[string]any{"aiDescription": "Y"}), types.StringValue("X"), types.StringValue("Y")},
		{"import fills it", record(map[string]any{"aiDescription": "Y"}), types.StringNull(), types.StringValue("Y")},
		{"not a flow record keeps the prior", map[string]any{"message": "ok"}, types.StringValue("X"), types.StringValue("X")},
		{"no body keeps the prior", nil, types.StringValue("X"), types.StringValue("X")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := refreshAIDescription(tc.prior, tc.body); !got.Equal(tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestResolveFlowLanguageCodes(t *testing.T) {
	prior := stringListValue([]string{"fr-CA", "en-US"})
	t.Run("a reordered same set keeps the prior order", func(t *testing.T) {
		if got := resolveFlowLanguageCodes(prior, []any{"en-US", "fr-CA"}); !got.Equal(prior) {
			t.Errorf("got %v, want %v", got, prior)
		}
	})
	t.Run("a membership change adopts the server's list", func(t *testing.T) {
		want := stringListValue([]string{"en-US"})
		if got := resolveFlowLanguageCodes(prior, []any{"en-US"}); !got.Equal(want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})
	t.Run("an absent or empty value keeps the prior", func(t *testing.T) {
		for _, v := range []any{nil, []any{}} {
			if got := resolveFlowLanguageCodes(prior, v); !got.Equal(prior) {
				t.Errorf("%#v: got %v, want %v", v, got, prior)
			}
		}
		if got := resolveFlowLanguageCodes(types.ListUnknown(types.StringType), nil); !got.Equal(types.ListNull(types.StringType)) {
			t.Errorf("an unknown prior with nothing reported must settle to null, got %v", got)
		}
	})
	t.Run("a null prior adopts the server's list", func(t *testing.T) {
		want := stringListValue([]string{"en-US", "fr-CA"})
		if got := resolveFlowLanguageCodes(types.ListNull(types.StringType), []any{"en-US", "fr-CA"}); !got.Equal(want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})
}

// liveFlowRecord is GET /sdk/flows/{id} with the full key set a live read returned.
func liveFlowRecord(withAI bool) map[string]any {
	rec := map[string]any{
		"flowId":           flowCreateTestID,
		"description":      "Answers balance questions",
		"untrained":        false,
		"mainLanguageCode": "en-US",
		"languageCodes":    []any{"en-US", "fr-CA"},
		"slotTypes":        []any{},
		"nodes":            map[string]any{"1b9d1f2e-3a4b-4c5d-8e9f-0a1b2c3d4e5f": map[string]any{"type": "start"}},
		"metadata":         map[string]any{},
		"saveId":           "save-1",
		"createdAt":        "2026-10-01T00:00:00Z",
		"updatedAt":        "2026-10-02T00:00:00Z",
		"updatedBy":        "someone",
	}
	if withAI {
		rec["aiDescription"] = "Routes balance questions"
	}
	return rec
}

func runFlowRead(t *testing.T, record map[string]any, set map[string]tftypes.Value) *resource.ReadResponse {
	t.Helper()
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != flowItemPath {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("content-type", "application/json")
		_ = json.NewEncoder(w).Encode(record)
	}))
	s := schemaOf(t, NewFlowResource())
	vals := map[string]tftypes.Value{"flow_id": tfString(flowCreateTestID)}
	for k, v := range set {
		vals[k] = v
	}
	st := tfsdk.State{Schema: s, Raw: objectOf(t, s, vals)}
	resp := &resource.ReadResponse{State: st}
	(&flowResource{c: c}).Read(t.Context(), resource.ReadRequest{State: st}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Read: %v", resp.Diagnostics)
	}
	return resp
}

func TestFlowRead_LiveKeySet(t *testing.T) {
	t.Run("import fills every new attribute", func(t *testing.T) {
		resp := runFlowRead(t, liveFlowRecord(true), nil)
		var m flowModel
		if d := resp.State.Get(t.Context(), &m); d.HasError() {
			t.Fatal(d)
		}
		if m.AIDescription.ValueString() != "Routes balance questions" {
			t.Errorf("ai_description = %v", m.AIDescription)
		}
		if !m.LanguageCodes.Equal(stringListValue([]string{"en-US", "fr-CA"})) {
			t.Errorf("language_codes = %v", m.LanguageCodes)
		}
		if m.NodesJSON.IsNull() || m.NodesJSON.ValueString() == "" {
			t.Error("nodes_json not hydrated on import")
		}
		if m.Untrained.IsNull() || m.Untrained.ValueBool() {
			t.Errorf("untrained = %v, want false from the record", m.Untrained)
		}
	})
	t.Run("a record without the key clears the AI description", func(t *testing.T) {
		resp := runFlowRead(t, liveFlowRecord(false), map[string]tftypes.Value{
			"nodes_json":     tfString(flowCreateTestNodes),
			"ai_description": tfString("X"),
			"language_codes": codesValue("en-US", "fr-CA"),
		})
		var ai types.String
		resp.State.GetAttribute(t.Context(), path.Root("ai_description"), &ai)
		if !ai.IsNull() {
			t.Errorf("ai_description = %v, want null: the console removed it", ai)
		}
	})
}

func TestFlowCreate_SettlesNewAttributes(t *testing.T) {
	run := func(t *testing.T, set map[string]tftypes.Value) (*resource.CreateResponse, map[string]any) {
		t.Helper()
		shortenCreateWaits(t)
		var mu sync.Mutex
		var posted map[string]any
		c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			w.Header().Set("content-type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == flowItemPath:
				w.WriteHeader(404)
			case r.Method == http.MethodPost && r.URL.Path == "/sdk/flows":
				mu.Lock()
				_ = json.Unmarshal(raw, &posted)
				mu.Unlock()
				_, _ = w.Write(raw)
			default:
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusTeapot)
			}
		}))
		resp := runFlowCreateWith(t, c, set)
		if resp.Diagnostics.HasError() {
			t.Fatalf("Create: %v", resp.Diagnostics)
		}
		return resp, posted
	}

	t.Run("both set are sent and echoed", func(t *testing.T) {
		resp, posted := run(t, map[string]tftypes.Value{
			"ai_description": tfString("Routes balance questions"),
			"language_codes": codesValue("en-US", "fr-CA"),
		})
		if posted["aiDescription"] != "Routes balance questions" ||
			!reflect.DeepEqual(posted["languageCodes"], []any{"en-US", "fr-CA"}) {
			t.Errorf("POST body = %#v", posted)
		}
		var m flowModel
		resp.State.Get(t.Context(), &m)
		if m.AIDescription.ValueString() != "Routes balance questions" ||
			!m.LanguageCodes.Equal(stringListValue([]string{"en-US", "fr-CA"})) {
			t.Errorf("state ai = %v, language_codes = %v", m.AIDescription, m.LanguageCodes)
		}
	})
	t.Run("both unknown settle to what was sent", func(t *testing.T) {
		resp, posted := run(t, map[string]tftypes.Value{
			"ai_description": tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
			"language_codes": tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, tftypes.UnknownValue),
		})
		if _, ok := posted["aiDescription"]; ok {
			t.Errorf("aiDescription sent for an unknown value: %#v", posted)
		}
		if !resp.State.Raw.IsFullyKnown() {
			t.Error("state holds an unknown value after apply, which Terraform rejects")
		}
		var m flowModel
		resp.State.Get(t.Context(), &m)
		if !m.AIDescription.IsNull() || !m.LanguageCodes.Equal(stringListValue([]string{"en-US"})) {
			t.Errorf("state ai = %v, language_codes = %v; want null and [en-US]", m.AIDescription, m.LanguageCodes)
		}
	})
}

func listRequestOf(t *testing.T, v types.List) validator.ListRequest {
	t.Helper()
	return validator.ListRequest{Path: path.Root("language_codes"), ConfigValue: v}
}

func diagOnPath(d diag.Diagnostics, p path.Path) bool {
	for _, x := range d.Errors() {
		if wp, ok := x.(diag.DiagnosticWithPath); ok && wp.Path().Equal(p) {
			return true
		}
	}
	return false
}

func TestFlowLanguageCodesShape(t *testing.T) {
	check := func(v types.List) diag.Diagnostics {
		var resp validator.ListResponse
		flowLanguageCodesShape{}.ValidateList(t.Context(), listRequestOf(t, v), &resp)
		return resp.Diagnostics
	}
	if d := check(stringListValue(nil)); !d.HasError() || d.Errors()[0].Summary() != "language_codes is empty" {
		t.Errorf("[]: %v", d)
	}
	d := check(stringListValue([]string{"en-US", "fr-CA", "en-US"}))
	if !d.HasError() || d.Errors()[0].Summary() != "language_codes repeats a code" ||
		!diagOnPath(d, path.Root("language_codes").AtListIndex(2)) {
		t.Errorf("duplicate: %v, want the repeat reported at index 2", d)
	}
	if d := check(types.ListUnknown(types.StringType)); d.HasError() {
		t.Errorf("unknown: %v", d)
	}
	if d := check(types.ListNull(types.StringType)); d.HasError() {
		t.Errorf("null: %v", d)
	}
}

func TestFlowLanguageCodes_EnumMembers(t *testing.T) {
	var resp validator.ListResponse
	languageCodeMembers{}.ValidateList(t.Context(), listRequestOf(t, stringListValue([]string{"en-US", "fr-ca"})), &resp)
	if !diagOnPath(resp.Diagnostics, path.Root("language_codes").AtListIndex(1)) {
		t.Errorf("a bad code was not reported at its index: %v", resp.Diagnostics)
	}
	// And the flow attribute actually carries both validators.
	la, ok := flowSchemaForTest(t).Attributes["language_codes"]
	if !ok {
		t.Fatal("acxd_flow has no language_codes")
	}
	var members, shape bool
	for _, v := range la.(interface{ ListValidators() []validator.List }).ListValidators() {
		switch v.(type) {
		case languageCodeMembers:
			members = true
		case flowLanguageCodesShape:
			shape = true
		}
	}
	if !members || !shape {
		t.Errorf("language_codes validators: members %v, shape %v; want both", members, shape)
	}
}

func TestFlowValidateConfig_MainInLanguageCodes(t *testing.T) {
	s := schemaOf(t, NewFlowResource())
	validate := func(set map[string]tftypes.Value) diag.Diagnostics {
		set["flow_id"] = tfString(flowCreateTestID)
		var resp resource.ValidateConfigResponse
		(&flowResource{}).ValidateConfig(t.Context(), resource.ValidateConfigRequest{
			Config: tfsdk.Config{Schema: s, Raw: objectOf(t, s, set)},
		}, &resp)
		return resp.Diagnostics
	}
	d := validate(map[string]tftypes.Value{"main_language_code": tfString("en-US"), "language_codes": codesValue("fr-CA")})
	if !diagOnPath(d, path.Root("language_codes")) || d.Errors()[0].Summary() != flowMainNotListedSummary {
		t.Errorf("main outside the list: %v", d)
	}
	for name, set := range map[string]map[string]tftypes.Value{
		"unknown main": {"main_language_code": tftypes.NewValue(tftypes.String, tftypes.UnknownValue), "language_codes": codesValue("fr-CA")},
		"unknown list": {"main_language_code": tfString("en-US"), "language_codes": tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, tftypes.UnknownValue)},
		"unknown element": {"main_language_code": tfString("en-US"), "language_codes": tftypes.NewValue(tftypes.List{ElementType: tftypes.String},
			[]tftypes.Value{tftypes.NewValue(tftypes.String, tftypes.UnknownValue)})},
		"main in the list": {"main_language_code": tfString("fr-CA"), "language_codes": codesValue("en-US", "fr-CA")},
	} {
		if d := validate(set); d.HasError() {
			t.Errorf("%s: %v", name, d)
		}
	}
}
