// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// TestAccFlow_fieldsSurviveReplacement checks the flow fields a replacement used to drop, against the
// service: metadata, context variables, MCP and each slot's regex and examples are sent on create,
// kept through a declared replacement and changed in place, and a replacement that would drop them is
// refused.
func TestAccFlow_fieldsSurviveReplacement(t *testing.T) {
	skipUnlessAcc(t)
	const id = "zzprobeAccFlowFields"
	const addr = "acxd_flow.t"
	cfg := func(nodes, fields string) string {
		return fmt.Sprintf(`resource "acxd_flow" "t" {
  flow_id    = %q
  nodes_json = %q
  slot_types = [{ name = "customerId", type = "NLX.AlphaNumeric"%s }]
%s
}`, id, nodes, slotFields(fields), fields)
	}
	all := `  metadata          = { path = "zzprobe/acc", tags = ["zzprobe"] }
  context_variables = [{ name = "zzprobeVar", type = "text" }]
  mcp_json          = jsonencode({ input = { name = "in", schema = { type = "object" } } })
`
	edited := strings.Replace(nodesJSONA, "Acceptance probe.", "Acceptance probe, edited.", 1)
	live := func(want map[string]any, slot map[string]any) resource.TestCheckFunc {
		return func(*terraform.State) error {
			g := liveGet(t, "/sdk/flows/"+id)
			for k, w := range want {
				if !reflect.DeepEqual(g[k], w) {
					return fmt.Errorf("flow %s = %#v, want %#v", k, g[k], w)
				}
			}
			s := listItem(g, "slotTypes", "name", "customerId")
			for k, w := range slot {
				if !reflect.DeepEqual(s[k], w) {
					return fmt.Errorf("slot %s = %#v, want %#v", k, s[k], w)
				}
			}
			return nil
		}
	}
	mcp := map[string]any{"input": map[string]any{"name": "in", "schema": map[string]any{"type": "object"}}}
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: cfg(nodesJSONA, all),
				Check: live(map[string]any{
					"metadata":         map[string]any{"path": "zzprobe/acc", "tags": []any{"zzprobe"}},
					"contextVariables": []any{map[string]any{"name": "zzprobeVar", "type": "text"}},
					"mcp":              mcp,
				}, map[string]any{"regex": "^[A-Z0-9]+$", "examples": []any{"AB12"}}),
			},
			{Config: cfg(nodesJSONA, all), PlanOnly: true},
			{
				// A node edit with every field left out: the replacement would drop them all.
				Config:      cfg(edited, ""),
				ExpectError: regexp.MustCompile(`(?s)would\s+reset.*metadata.*context_variables.*mcp_json.*regex.*examples`),
			},
			{
				// Declared, the replacement carries them over.
				Config: cfg(edited, all),
				Check: live(map[string]any{
					"metadata": map[string]any{"path": "zzprobe/acc", "tags": []any{"zzprobe"}},
					"mcp":      mcp,
				}, map[string]any{"regex": "^[A-Z0-9]+$", "examples": []any{"AB12"}}),
			},
			{
				// Changed in place.
				Config: cfg(edited, strings.Replace(all, `"zzprobe/acc"`, `"zzprobe/moved"`, 1)),
				Check: live(map[string]any{
					"metadata": map[string]any{"path": "zzprobe/moved", "tags": []any{"zzprobe"}},
				}, nil),
			},
			{
				// Cleared in place. The service ignores `metadata: {}`; the provider sends the empty fields.
				Config: cfg(edited, strings.Replace(all, `{ path = "zzprobe/acc", tags = ["zzprobe"] }`, `{}`, 1)),
				Check: live(map[string]any{
					"metadata": map[string]any{"path": "", "tags": []any{}},
				}, nil),
			},
			{Config: cfg(edited, strings.Replace(all, `{ path = "zzprobe/acc", tags = ["zzprobe"] }`, `{}`, 1)), PlanOnly: true},
			{
				ResourceName: addr, ImportState: true, ImportStateId: id, ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{"nodes_json"},
			},
		},
	})
}

// slotFields adds regex and examples to the slot whenever the flow-level fields are declared.
func slotFields(fields string) string {
	if fields == "" {
		return ""
	}
	return `, regex = "^[A-Z0-9]+$", examples = ["AB12"]`
}
