// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"net/http/httptest"
	"reflect"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// Flow fields set outside Terraform must survive: refresh adopts them, an in-place edit keeps them, a
// replacement that would drop them is refused, and a declared replacement carries them over.

func (f *fakeFlows) setFields(id string, fields map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, v := range fields {
		f.flows[id][k] = v
	}
}

func (f *fakeFlows) storedField(id, key string, want any) resource.TestCheckFunc {
	return func(*terraform.State) error {
		rec, ok := f.stored(id)
		if !ok {
			return fmt.Errorf("no flow %s", id)
		}
		if !reflect.DeepEqual(rec[key], want) {
			return fmt.Errorf("stored %s = %#v, want %#v", key, rec[key], want)
		}
		return nil
	}
}

func TestFlowFields_SurviveAndGuardReplacement(t *testing.T) {
	requireTerraformBinary(t)
	shortenFlowRecheck(t)
	fake := newFakeFlows()
	srv := httptest.NewServer(fake)
	defer srv.Close()
	const addr = "acxd_flow.t"
	slot := `
  slot_types = [{ name = "customerId", type = "NLX.AlphaNumeric" }]`
	declared := `
  metadata          = { path = "zzprobe/folder", tags = ["t1"] }
  context_variables = [{ name = "zzVar", type = "text" }]
  mcp_json          = jsonencode({ input = { name = "in", schema = { type = "object" } } })
  slot_types = [{ name = "customerId", type = "NLX.AlphaNumeric", regex = "^[A-Z0-9]+$", examples = ["AB12"] }]`
	metadata := map[string]any{"path": "zzprobe/folder", "tags": []any{"t1"}}
	cvs := []any{map[string]any{"name": "zzVar", "type": "text"}}
	mcp := map[string]any{"input": map[string]any{"name": "in", "schema": map[string]any{"type": "object"}}}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: flowE2EConfig(srv.URL, flowCreateTestID, e2eNodes, slot),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(addr, "metadata"),
					resource.TestCheckNoResourceAttr(addr, "mcp_json"),
					fake.storedField(flowCreateTestID, "metadata", nil),
				),
			},
			{
				// Organized and configured in the console. Refresh adopts all of it.
				PreConfig: func() {
					fake.setFields(flowCreateTestID, map[string]any{
						"metadata": metadata, "contextVariables": cvs, "mcp": mcp,
						"slotTypes": []any{map[string]any{"name": "customerId", "type": "NLX.AlphaNumeric", "sensitive": false,
							"regex": "^[A-Z0-9]+$", "examples": []any{"AB12"}}},
					})
				},
				Config: flowE2EConfig(srv.URL, flowCreateTestID, e2eNodes, slot),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(addr, "metadata.path", "zzprobe/folder"),
					resource.TestCheckResourceAttr(addr, "context_variables.0.name", "zzVar"),
					resource.TestCheckResourceAttr(addr, "slot_types.0.regex", "^[A-Z0-9]+$"),
					resource.TestCheckResourceAttr(addr, "slot_types.0.examples.0", "AB12"),
				),
			},
			{
				// An in-place edit keeps all of it and sends none of it.
				Config: flowE2EConfig(srv.URL, flowCreateTestID, e2eNodes, slot+`
  description = "edited"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(addr, plancheck.ResourceActionUpdate),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					fake.storedField(flowCreateTestID, "metadata", metadata),
					fake.storedField(flowCreateTestID, "contextVariables", cvs),
					fake.storedField(flowCreateTestID, "mcp", mcp),
					func(*terraform.State) error {
						for _, k := range []string{"metadata", "contextVariables", "mcp"} {
							if _, sent := fake.lastPatch()[k]; sent {
								return fmt.Errorf("an unrelated edit sent %s: %v", k, fake.lastPatch())
							}
						}
						return nil
					},
				),
			},
			{
				// A node edit replaces the flow, which would drop all of it: refused, naming each.
				Config: flowE2EConfig(srv.URL, flowCreateTestID, e2eNodesEdited, slot+`
  description = "edited"`),
				ExpectError: regexp.MustCompile(`(?s)would\s+reset.*metadata.*context_variables.*mcp_json.*regex.*examples`),
			},
			{
				// Declared, the replacement carries every one over.
				Config: flowE2EConfig(srv.URL, flowCreateTestID, e2eNodesEdited, declared+`
  description = "edited"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(addr, plancheck.ResourceActionDestroyBeforeCreate),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					fake.storedField(flowCreateTestID, "metadata", metadata),
					fake.storedField(flowCreateTestID, "contextVariables", cvs),
					fake.storedField(flowCreateTestID, "mcp", mcp),
					func(*terraform.State) error {
						rec, _ := fake.stored(flowCreateTestID)
						s := rec["slotTypes"].([]any)[0].(map[string]any)
						if s["regex"] != "^[A-Z0-9]+$" || !reflect.DeepEqual(s["examples"], []any{"AB12"}) {
							return fmt.Errorf("slot after the replacement = %#v", s)
						}
						return nil
					},
				),
			},
			{Config: flowE2EConfig(srv.URL, flowCreateTestID, e2eNodesEdited, declared+`
  description = "edited"`), PlanOnly: true},
			{
				// Changed in place.
				Config: flowE2EConfig(srv.URL, flowCreateTestID, e2eNodesEdited, `
  metadata          = { path = "zzprobe/other", tags = ["t2"] }
  context_variables = [{ name = "zzVar", type = "number" }]
  mcp_json          = jsonencode({ input = { name = "in", schema = { type = "object" } } })
  slot_types = [{ name = "customerId", type = "NLX.AlphaNumeric", regex = "^[A-Z0-9]+$", examples = ["AB12"] }]
  description = "edited"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(addr, plancheck.ResourceActionUpdate),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					fake.storedField(flowCreateTestID, "metadata", map[string]any{"path": "zzprobe/other", "tags": []any{"t2"}}),
					fake.storedField(flowCreateTestID, "contextVariables", []any{map[string]any{"name": "zzVar", "type": "number"}}),
				),
			},
		},
	})
}
