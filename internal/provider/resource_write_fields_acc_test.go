// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// Live coverage for the fields an update used to erase, and for request shapes the service refused.
// Each case sets the field the way the console would, straight through the API, then applies an
// unrelated change through Terraform and reads the service back. Found 2026-12-22 by checking every
// write request in the public SDK model against what the provider sends.

func liveGet(t *testing.T, p string) map[string]any {
	t.Helper()
	c, err := accClient()
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	res, err := c.Do(t.Context(), "GET", p, nil)
	if err != nil {
		t.Fatalf("GET %s: %v", p, err)
	}
	return res.Body
}

func livePatch(t *testing.T, p string, body map[string]any) {
	t.Helper()
	c, err := accClient()
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	if _, err := c.Do(t.Context(), "PATCH", p, body); err != nil {
		t.Fatalf("out-of-band PATCH %s failed, so the scenario was never set up: %v", p, err)
	}
}

// listItem returns the element of body[list] whose key field equals want.
func listItem(body map[string]any, list, key, want string) map[string]any {
	items, _ := body[list].([]any)
	for _, it := range items {
		if m, ok := it.(map[string]any); ok && m[key] == want {
			return m
		}
	}
	return nil
}

func liveFieldsEqual(t *testing.T, p, list, key, want string, fields map[string]any) resource.TestCheckFunc {
	return func(*terraform.State) error {
		item := listItem(liveGet(t, p), list, key, want)
		if item == nil {
			return fmt.Errorf("%s has no %s entry with %s = %q", p, list, key, want)
		}
		for f, w := range fields {
			if !reflect.DeepEqual(item[f], w) {
				return fmt.Errorf("%s %s[%s=%q].%s = %#v, want %#v", p, list, key, want, f, item[f], w)
			}
		}
		return nil
	}
}

func TestAccSlotType_valueFieldsSurviveUpdate(t *testing.T) {
	skipUnlessAcc(t)
	const id = "zzprobeAccValueFields"
	const addr = "acxd_slot_type.t"
	const p = "/sdk/slot-types/" + id
	cfg := func(values string) string {
		return fmt.Sprintf(`resource "acxd_slot_type" "t" {
  slot_type_id = %q
  values       = %s
}`, id, values)
	}
	kept := map[string]any{"choicePayload": "payloadA", "skipTraining": true, "skipTranslation": true}
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{Config: cfg(`[{ value = "alpha" }]`)},
			{
				// Set in the console.
				PreConfig: func() {
					alpha := listItem(liveGet(t, p), "values", "value", "alpha")
					for k, v := range kept {
						alpha[k] = v
					}
					livePatch(t, p, map[string]any{"slotTypeId": id, "values": []any{alpha}})
				},
				RefreshState: true,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(addr, "values.0.choice_payload", "payloadA"),
					resource.TestCheckResourceAttr(addr, "values.0.skip_training", "true"),
					resource.TestCheckResourceAttr(addr, "values.0.skip_translation", "true"),
				),
			},
			{
				// A synonym, and a value inserted before alpha. Before 1.6.0 this erased all three.
				Config: cfg(`[{ value = "beta" }, { value = "alpha", synonyms = ["a"] }]`),
				Check: resource.ComposeAggregateTestCheckFunc(
					liveFieldsEqual(t, p, "values", "value", "alpha", kept),
					resource.TestCheckResourceAttr(addr, "values.1.choice_payload", "payloadA"),
				),
			},
			{Config: cfg(`[{ value = "beta" }, { value = "alpha", synonyms = ["a"] }]`), PlanOnly: true},
			{
				Config: cfg(`[{ value = "beta" }, { value = "alpha", synonyms = ["a"], skip_training = false, choice_payload = "payloadB" }]`),
				Check: liveFieldsEqual(t, p, "values", "value", "alpha",
					map[string]any{"skipTraining": false, "choicePayload": "payloadB", "skipTranslation": true}),
			},
			{Config: cfg(`[{ value = "beta" }, { value = "alpha", synonyms = ["a"], skip_training = false, choice_payload = "payloadB" }]`), PlanOnly: true},
			{ResourceName: addr, ImportState: true, ImportStateVerify: true},
		},
	})
}

func TestAccGuardrail_ruleFieldsSurviveUpdate(t *testing.T) {
	skipUnlessAcc(t)
	const name = "zzprobeAccRuleFields"
	const addr = "acxd_guardrail.t"
	cfg := func(desc, extra string) string {
		return fmt.Sprintf(`resource "acxd_guardrail" "t" {
  name        = %q
  trigger     = "input"
  description = %q
  rules = [{
    name        = "flag-probe"
    description = "probe rule"
    detection   = { method = "regex", pattern = "zzprobe" }
    enforcement = { action = "flag" }
    %s
  }]
}`, name, desc, extra)
	}
	stateMods := []any{map[string]any{"type": "context", "name": "zzprobeFlagged", "modification": "set",
		"value": map[string]any{"type": "constant", "value": "x"}}}
	var id string
	guardrailPath := func(s *terraform.State) error {
		id = s.RootModule().Resources[addr].Primary.ID
		return nil
	}
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{Config: cfg("first", ""), Check: guardrailPath},
			{
				// Set in the console: a state modification and a rule-level analytics tag.
				PreConfig: func() {
					g := liveGet(t, "/sdk/guardrails/"+id)
					rule := listItem(g, "rules", "name", "flag-probe")
					rule["stateModifications"] = stateMods
					rule["tags"] = []any{map[string]any{"label": "zzprobe"}}
					livePatch(t, "/sdk/guardrails/"+id, map[string]any{"name": name, "trigger": "input", "rules": []any{rule}})
				},
				// An edit to the guardrail's description alone. Before 1.6.0 it erased both.
				Config: cfg("second", ""),
				Check: func(s *terraform.State) error {
					return liveFieldsEqual(t, "/sdk/guardrails/"+id, "rules", "name", "flag-probe",
						map[string]any{"stateModifications": stateMods, "tags": []any{map[string]any{"label": "zzprobe"}}})(s)
				},
			},
			{
				// Declared, the configuration wins; [] clears.
				Config: cfg("third", `state_modifications_json = jsonencode([])
    analytics_tags = ["zzprobeOther"]`),
				Check: func(s *terraform.State) error {
					return liveFieldsEqual(t, "/sdk/guardrails/"+id, "rules", "name", "flag-probe",
						map[string]any{"stateModifications": []any{}, "tags": []any{map[string]any{"label": "zzprobeOther"}}})(s)
				},
			},
			{Config: cfg("third", `state_modifications_json = jsonencode([])
    analytics_tags = ["zzprobeOther"]`), PlanOnly: true},
		},
	})
}

func TestAccModality_arrayItems(t *testing.T) {
	skipUnlessAcc(t)
	const id = "zzprobeAccModArray"
	const addr = "acxd_modality.t"
	cfg := func(desc string) string {
		return fmt.Sprintf(`resource "acxd_modality" "t" {
  modality_id = %q
  type        = "array"
  description = %q
  items_json  = jsonencode({ type = "string", description = "one item" })
}`, id, desc)
	}
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{Config: cfg("first")},
			{
				// Before 1.6.0 every update of an array modality was refused: 400 "schema.items is required."
				Config: cfg("second"),
				Check: func(*terraform.State) error {
					sch, _ := liveGet(t, "/sdk/modalities/"+id)["schema"].(map[string]any)
					items, _ := sch["items"].(map[string]any)
					if sch["description"] != "second" || items["type"] != "string" {
						return fmt.Errorf("schema after the update = %#v", sch)
					}
					return nil
				},
			},
			{Config: cfg("second"), PlanOnly: true},
			// items_json is refreshed only when declared, like properties_json, so import leaves it null.
			{ResourceName: addr, ImportState: true, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"items_json"}},
		},
	})
}

func TestAccLiveSyncScript_tagsAreLabelObjects(t *testing.T) {
	skipUnlessAcc(t)
	const addr = "acxd_live_sync_script.t"
	cfg := `resource "acxd_live_sync_script" "t" {
  name               = "zzprobe acc livesync tags"
  main_language_code = "en-US"
  language_codes     = ["en-US"]
  steps = [{
    step_id    = "6b7c8d9e-0f1a-4b2c-9d3e-4f5a6b7c8d9e"
    name       = "greet"
    body       = "hi"
    action     = "end"
    tags       = ["zzprobeStep"]
    variations = [{ body = "hello", percentage = 50, tags = ["zzprobeVariation"] }]
  }]
}`
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				// Before 1.6.0: 400 "steps[0].tags[0] must be an object."
				Config: cfg,
				Check: func(s *terraform.State) error {
					id := s.RootModule().Resources[addr].Primary.ID
					step, _ := liveGet(t, "/sdk/live-sync-scripts/"+id)["steps"].([]any)
					if len(step) == 0 {
						return fmt.Errorf("no steps")
					}
					st := step[0].(map[string]any)
					want := []any{map[string]any{"label": "zzprobeStep"}}
					if !reflect.DeepEqual(st["tags"], want) {
						return fmt.Errorf("step tags = %#v, want %#v", st["tags"], want)
					}
					vars, _ := st["variations"].([]any)
					if len(vars) == 0 || !reflect.DeepEqual(vars[0].(map[string]any)["tags"], []any{map[string]any{"label": "zzprobeVariation"}}) {
						return fmt.Errorf("variation tags = %#v", vars)
					}
					return nil
				},
			},
			{Config: cfg, PlanOnly: true},
			{ResourceName: addr, ImportState: true, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"metadata", "updated_at"}},
		},
	})
}
