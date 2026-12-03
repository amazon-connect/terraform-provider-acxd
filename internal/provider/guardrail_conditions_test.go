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
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// fakeGuardrails models the guardrail API as measured on 2026-12-03: it stores conditional
// detections exactly as sent, assigns rule ids, and rejects the two invalid combinations with the
// service's own 400 messages.
type fakeGuardrails struct {
	mu      sync.Mutex
	stored  map[string]map[string]any
	patches []map[string]any
}

func (f *fakeGuardrails) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	reject := func() bool {
		rules, _ := body["rules"].([]any)
		for i, it := range rules {
			rule, _ := it.(map[string]any)
			det, _ := rule["detection"].(map[string]any)
			_, hasConds := det["conditions"]
			switch {
			case det["method"] == "conditional" && !hasConds:
				writeJSON(w, http.StatusBadRequest, map[string]any{"__type": "ValidationException",
					"message": fmt.Sprintf("rules[%d].detection.conditions must have at least one group of conditions.", i)})
				return true
			case det["method"] != "conditional" && hasConds:
				writeJSON(w, http.StatusBadRequest, map[string]any{"__type": "ValidationException",
					"message": fmt.Sprintf("rules[%d].detection.conditions is only allowed with the conditional method.", i)})
				return true
			}
			if rule["id"] == nil {
				rule["id"] = fmt.Sprintf("rule-%d", i+1)
			}
		}
		return false
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/sdk/guardrails":
		if reject() {
			return
		}
		body["guardrailId"] = "gr-1"
		f.stored["gr-1"] = body
		writeJSON(w, http.StatusCreated, body)
	case strings.HasPrefix(r.URL.Path, "/sdk/guardrails/"):
		id := strings.TrimPrefix(r.URL.Path, "/sdk/guardrails/")
		rec, ok := f.stored[id]
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"message": "not found"})
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, rec)
		case http.MethodPatch:
			if reject() {
				return
			}
			f.patches = append(f.patches, body)
			for k, v := range body {
				rec[k] = v
			}
			writeJSON(w, http.StatusOK, rec)
		case http.MethodDelete:
			delete(f.stored, id)
			w.WriteHeader(http.StatusNoContent)
		}
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"message": "no route"})
	}
}

func (f *fakeGuardrails) storedConditions() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec := f.stored["gr-1"]
	rules, _ := rec["rules"].([]any)
	if len(rules) == 0 {
		return nil
	}
	det, _ := rules[0].(map[string]any)["detection"].(map[string]any)
	c, _ := det["conditions"].(map[string]any)
	return c
}

func conditionsHCL(channel string) string {
	return fmt.Sprintf(`jsonencode({
        operator = "or"
        items = [{
          operator   = "and"
          conditions = [{ left = { type = "system", name = "channel" }, operator = "eq", right = { type = "constant", value = %q } }]
        }]
      })`, channel)
}

func guardrailConditionsConfig(url, method, detectionExtra string) string {
	return woProviderBlock(url) + fmt.Sprintf(`
resource "acxd_guardrail" "t" {
  name    = "zzprobeConditional"
  trigger = "input"
  rules = [{
    name = "voice-only"
    detection = {
      method = %q
      %s
    }
    enforcement = { action = "flag" }
  }]
}`, method, detectionExtra)
}

// Create sends the conditions, read keeps them without drift, an edit PATCHes the new ones, and
// both invalid combinations stop at plan time with nothing sent.
func TestGuardrailConditions_EndToEnd(t *testing.T) {
	requireTerraformBinary(t)
	fake := &fakeGuardrails{stored: map[string]map[string]any{}}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	want := func(channel string) map[string]any {
		return map[string]any{"operator": "or", "items": []any{map[string]any{"operator": "and", "conditions": []any{
			map[string]any{"left": map[string]any{"type": "system", "name": "channel"}, "operator": "eq",
				"right": map[string]any{"type": "constant", "value": channel}}}}}}
	}
	storedIs := func(channel string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			if got := fake.storedConditions(); !reflect.DeepEqual(got, want(channel)) {
				return fmt.Errorf("the service holds conditions %v, want %v", got, want(channel))
			}
			return nil
		}
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      guardrailConditionsConfig(srv.URL, "conditional", ""),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`conditions_json is required for method = "conditional"`),
			},
			{
				Config:      guardrailConditionsConfig(srv.URL, "keyword", `keywords = ["sue"]`+"\n      conditions_json = "+conditionsHCL("voice")),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`conditions_json is only allowed with method = "conditional"`),
			},
			{
				Config: guardrailConditionsConfig(srv.URL, "conditional", "conditions_json = "+conditionsHCL("voice")),
				Check:  storedIs("voice"),
			},
			{
				Config: guardrailConditionsConfig(srv.URL, "conditional", "conditions_json = "+conditionsHCL("voice")),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{
				Config: guardrailConditionsConfig(srv.URL, "conditional", "conditions_json = "+conditionsHCL("chat")),
				Check:  storedIs("chat"),
			},
		},
	})
	if len(fake.patches) != 1 {
		t.Errorf("%d PATCHes, want exactly the one for the edit", len(fake.patches))
	}
}

func TestGuardrailConditionsJSONValidator(t *testing.T) {
	cases := []struct{ name, in, wantErr string }{
		{"valid", `{"operator":"or","items":[{"operator":"and","conditions":[{"left":{"type":"system"},"operator":"exists"}]}]}`, ""},
		{"not an object", `[1]`, "must be a JSON object"},
		{"no top operator", `{"items":[{"operator":"and","conditions":[{}]}]}`, "needs an operator"},
		{"no groups", `{"operator":"or","items":[]}`, "1 to 10 groups, got 0"},
		{"eleven groups", `{"operator":"or","items":[` + strings.TrimSuffix(strings.Repeat(`{"operator":"and","conditions":[{}]},`, 11), ",") + `]}`, "got 11"},
		{"group without operator", `{"operator":"or","items":[{"conditions":[{}]}]}`, "Group 1 needs an operator"},
		{"empty group", `{"operator":"or","items":[{"operator":"and","conditions":[]}]}`, "Group 1 must hold 1 to 10 conditions, got 0"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resp := &validator.StringResponse{}
			guardrailConditionsJSON{}.ValidateString(context.Background(),
				validator.StringRequest{Path: path.Root("conditions_json"), ConfigValue: types.StringValue(c.in)}, resp)
			if c.wantErr == "" {
				if resp.Diagnostics.HasError() {
					t.Fatalf("unexpected error: %v", resp.Diagnostics)
				}
				return
			}
			if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), c.wantErr) {
				t.Fatalf("want an error containing %q, got %v", c.wantErr, resp.Diagnostics)
			}
		})
	}
}
