// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// fakeGuardrailRecord is a one-guardrail service: it fills in modelType on create, gives every rule sent
// without an id one ("id-of-<name>" here, a UUID there), and a PATCH replaces each top-level key it
// carries and keeps the rest (measured live 2026-12-31).
type fakeGuardrailRecord struct {
	mu  sync.Mutex
	rec map[string]any
}

func (f *fakeGuardrailRecord) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	if rules, ok := body["rules"].([]any); ok {
		for _, it := range rules {
			if m := it.(map[string]any); m["id"] == nil {
				m["id"] = fmt.Sprintf("id-of-%v", m["name"])
			}
		}
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/sdk/guardrails":
		f.rec = map[string]any{"guardrailId": "g-1", "modelType": "amazon-nova-2-lite"}
		for k, v := range body {
			f.rec[k] = v
		}
		writeJSON(w, http.StatusCreated, f.rec)
	case f.rec == nil || !strings.HasPrefix(r.URL.Path, "/sdk/guardrails/"):
		http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
	case r.Method == http.MethodPatch:
		for k, v := range body {
			f.rec[k] = v
		}
		writeJSON(w, http.StatusOK, f.rec)
	case r.Method == http.MethodDelete:
		f.rec = nil
		w.WriteHeader(http.StatusNoContent)
	default:
		writeJSON(w, http.StatusOK, f.rec)
	}
}

func (f *fakeGuardrailRecord) set(k string, v any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rec[k] = v
}

func (f *fakeGuardrailRecord) holds(k string, want any) resource.TestCheckFunc {
	return func(*terraform.State) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		if !reflect.DeepEqual(f.rec[k], want) {
			return fmt.Errorf("service %s = %#v, want %#v", k, f.rec[k], want)
		}
		return nil
	}
}

func TestGuardrailFallbackAndModel_EndToEnd(t *testing.T) {
	requireTerraformBinary(t)
	fake := &fakeGuardrailRecord{}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	const addr = "acxd_guardrail.t"
	cfg := func(desc, extra string) string {
		return woProviderBlock(srv.URL) + fmt.Sprintf(`
resource "acxd_guardrail" "t" {
  name        = "zzprobeFallback"
  trigger     = "input"
  description = %q
  rules       = [{ name = "r", detection = { method = "regex", pattern = "x" }, enforcement = { action = "flag" } }]
  %s
}`, desc, extra)
	}
	mods := []any{map[string]any{"type": "context", "name": "failed", "modification": "set", "value": map[string]any{"type": "constant", "value": true}}}
	const modsHCL = `jsonencode([{ type = "context", name = "failed", modification = "set", value = { type = "constant", value = true } }])`
	route := `fallback_behavior = { type = "routeToFlow", flow_id = "checkFailed", state_modifications_json = ` + modsHCL + ` }`
	isUpdate := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(addr, plancheck.ResourceActionUpdate)}}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg("one", ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(addr, "model_type", "amazon-nova-2-lite"),
					resource.TestCheckNoResourceAttr(addr, "fallback_behavior.type"),
				),
			},
			{
				// Set in the console: adopted, and kept by an unrelated edit.
				PreConfig: func() {
					fake.set("modelType", "anthropic.claude-haiku-5-5")
					fake.set("fallbackBehavior", map[string]any{"type": "routeToFlow", "flowId": "console", "stateModifications": mods})
				},
				Config: cfg("two", ""), ConfigPlanChecks: isUpdate,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(addr, "model_type", "anthropic.claude-haiku-5-5"),
					resource.TestCheckResourceAttr(addr, "fallback_behavior.flow_id", "console"),
					fake.holds("modelType", "anthropic.claude-haiku-5-5"),
					fake.holds("fallbackBehavior", map[string]any{"type": "routeToFlow", "flowId": "console", "stateModifications": mods}),
				),
			},
			{Config: cfg("two", ""), PlanOnly: true}, // and it settles: no rule id planned unknown
			{
				// Declared, it sets every field: the console's modifications go, and the plan says so.
				Config: cfg("two", `fallback_behavior = { type = "continue" }`), ConfigPlanChecks: isUpdate,
				Check: fake.holds("fallbackBehavior", map[string]any{"type": "continue"}),
			},
			{
				Config: cfg("two", route+"\n  model_type = \"openai.gpt-5.6-terra\""), ConfigPlanChecks: isUpdate,
				Check: resource.ComposeAggregateTestCheckFunc(
					fake.holds("fallbackBehavior", map[string]any{"type": "routeToFlow", "flowId": "checkFailed", "stateModifications": mods}),
					fake.holds("modelType", "openai.gpt-5.6-terra"),
				),
			},
			{Config: cfg("two", route+"\n  model_type = \"openai.gpt-5.6-terra\""), PlanOnly: true},
			{
				Config:      cfg("two", `fallback_behavior = { type = "routeToFlow" }`),
				ExpectError: regexp.MustCompile(`flow_id is required for type = "routeToFlow"`),
			},
			{
				// Removed from the configuration: kept.
				Config: cfg("three", ""), ConfigPlanChecks: isUpdate,
				Check: fake.holds("fallbackBehavior", map[string]any{"type": "routeToFlow", "flowId": "checkFailed", "stateModifications": mods}),
			},
		},
	})
}

func TestGuardrailFallbackFromWire(t *testing.T) {
	obj := func(typ, flow, mods types.String) types.Object {
		return types.ObjectValueMust(guardrailFallbackAttrTypes, map[string]attr.Value{"type": typ, "flow_id": flow, "state_modifications_json": mods})
	}
	null, s := types.StringNull(), types.StringValue
	none := types.ObjectNull(guardrailFallbackAttrTypes)
	list := []any{map[string]any{"a": "b"}}
	for _, c := range []struct {
		name  string
		prior types.Object
		wire  any
		want  types.Object
	}{
		{"absent", none, nil, none},
		{"cleared to {}", obj(s("continue"), null, null), map[string]any{}, none},
		{"new", none, map[string]any{"type": "continue", "stateModifications": list}, obj(s("continue"), null, s(`[{"a":"b"}]`))},
		{"formatting kept", obj(s("continue"), null, s(`[ {"a": "b"} ]`)), map[string]any{"type": "continue", "stateModifications": list}, obj(s("continue"), null, s(`[ {"a": "b"} ]`))},
		{"[] kept when absent", obj(s("continue"), null, s(`[]`)), map[string]any{"type": "continue"}, obj(s("continue"), null, s(`[]`))},
		{"[] from the service is none", none, map[string]any{"type": "continue", "stateModifications": []any{}}, obj(s("continue"), null, null)},
		{"modifications removed elsewhere", obj(s("continue"), null, s(`[{"a":"b"}]`)), map[string]any{"type": "continue"}, obj(s("continue"), null, null)},
	} {
		if got := guardrailFallbackFromWire(c.prior, c.wire); !got.Equal(c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
