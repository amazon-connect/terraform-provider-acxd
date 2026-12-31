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

// TestAccGuardrail_fallbackAndModel checks what the fake in guardrail_fallback_test.go assumes against
// the service: a model filled in on create, a fallback kept when the configuration leaves it out and
// replaced whole when it does not, and the same through the data source and an import.
func TestAccGuardrail_fallbackAndModel(t *testing.T) {
	skipUnlessAcc(t)
	const addr = "acxd_guardrail.t"
	cfg := func(desc, extra string) string {
		return fmt.Sprintf(`resource "acxd_guardrail" "t" {
  name        = "zzprobeAccFallback"
  trigger     = "input"
  description = %q
  active      = true # an import fills it in, so the check at the end needs it declared
  rules = [{
    name        = "judge-probe"
    active      = true
    detection   = { method = "llmJudge", prompt = "Does the message mention zzprobe?" }
    enforcement = { action = "flag" }
  }]
  %s
}`, desc, extra)
	}
	system := []any{map[string]any{"type": "system", "name": "System.userId", "modification": "set", "value": map[string]any{"type": "constant", "value": "x"}}}
	const systemHCL = `jsonencode([{ type = "system", name = "System.userId", modification = "set", value = { type = "constant", value = "x" } }])`
	var id string
	live := func(want map[string]any) resource.TestCheckFunc {
		return func(s *terraform.State) error {
			id = s.RootModule().Resources[addr].Primary.ID
			g := liveGet(t, "/sdk/guardrails/"+id)
			for k, w := range want {
				if !reflect.DeepEqual(g[k], w) {
					return fmt.Errorf("guardrail %s = %#v, want %#v", k, g[k], w)
				}
			}
			return nil
		}
	}
	console := map[string]any{"type": "routeToFlow", "flowId": "zzprobeFlow", "stateModifications": system}
	declared := `model_type = "anthropic.claude-haiku-5-5"
  fallback_behavior = { type = "routeToFlow", flow_id = "zzprobeOther", state_modifications_json = ` + systemHCL + ` }`
	dataSource := `
data "acxd_guardrail" "t" {
  id = acxd_guardrail.t.id
}`
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: cfg("first", ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet(addr, "model_type"),
					resource.TestCheckNoResourceAttr(addr, "fallback_behavior.type"),
					live(nil), // records the id
				),
			},
			{Config: cfg("first", ""), PlanOnly: true},
			{
				// Set in the console, then an unrelated edit.
				PreConfig: func() {
					livePatch(t, "/sdk/guardrails/"+id, map[string]any{"fallbackBehavior": console, "modelType": "openai.gpt-5.6-terra"})
				},
				Config: cfg("second", ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					live(map[string]any{"fallbackBehavior": console, "modelType": "openai.gpt-5.6-terra", "description": "second"}),
					resource.TestCheckResourceAttr(addr, "fallback_behavior.flow_id", "zzprobeFlow"),
				),
			},
			{
				Config: cfg("second", `fallback_behavior = { type = "continue" }`),
				Check:  live(map[string]any{"fallbackBehavior": map[string]any{"type": "continue"}}),
			},
			{
				Config: cfg("second", declared) + dataSource,
				Check: resource.ComposeAggregateTestCheckFunc(
					live(map[string]any{"modelType": "anthropic.claude-haiku-5-5",
						"fallbackBehavior": map[string]any{"type": "routeToFlow", "flowId": "zzprobeOther", "stateModifications": system}}),
					resource.TestCheckResourceAttr("data.acxd_guardrail.t", "model_type", "anthropic.claude-haiku-5-5"),
					resource.TestCheckResourceAttr("data.acxd_guardrail.t", "fallback_behavior.flow_id", "zzprobeOther"),
				),
			},
			{Config: cfg("second", declared) + dataSource, PlanOnly: true},
			{ResourceName: addr, ImportState: true, ImportStateVerify: true},
		},
	})
}
