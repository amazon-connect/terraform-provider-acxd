// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// A replacement Terraform forces by itself (here a taint, as `-replace` or `replace_triggered_by`
// would) creates the resource from configuration alone, and the provider is never told it was
// forced, so it cannot refuse it. What it can do is show it: with the flag omitted, the plan must
// read `true -> false`, not `(known after apply)`. Measured live 2026-12-04: the new resource does
// come back false.
func TestAccSensitiveFlags_forcedReplacementShowsFalse(t *testing.T) {
	skipUnlessAcc(t)
	cases := []struct {
		name, addr, attr, path, config string
		mark                           func(t *testing.T, path string) map[string]any
	}{
		{
			name: "slot_type", addr: "acxd_slot_type.t", attr: "sensitive", path: "/sdk/slot-types/zzprobeAccReplSlot",
			config: `resource "acxd_slot_type" "t" {
  slot_type_id = "zzprobeAccReplSlot"
  description  = "probe"
  values       = [{ value = "alpha" }]
}`,
			mark: func(*testing.T, string) map[string]any {
				return map[string]any{"values": []any{map[string]any{"value": "alpha"}}, "description": "probe", "sensitive": true}
			},
		},
		{
			name: "modality", addr: "acxd_modality.t", attr: "is_sensitive", path: "/sdk/modalities/zzprobeAccReplMod",
			config: `resource "acxd_modality" "t" {
  modality_id = "zzprobeAccReplMod"
  type        = "string"
  description = "probe"
}`,
			mark: func(*testing.T, string) map[string]any {
				return map[string]any{"schema": map[string]any{"type": "string", "description": "probe", "isSensitive": true}}
			},
		},
		{
			name: "data_request", addr: "acxd_data_request.t", attr: "sensitive", path: "/sdk/data-requests/zzprobeAccReplDR",
			config: `resource "acxd_data_request" "t" {
  data_request_id = "zzprobeAccReplDR"
  type            = "object"
  webhook = {
    implementation = "external"
    method         = "POST"
    send_context   = false
    url            = "https://example.com/webhook/"
    environments   = { production = { url = "https://example.com/webhook/" } }
  }
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`,
			mark: func(t *testing.T, path string) map[string]any {
				c, err := accClient()
				if err != nil {
					t.Fatal(err)
				}
				res, err := c.Do(t.Context(), "GET", path, nil)
				if err != nil {
					t.Fatal(err)
				}
				return map[string]any{"type": res.Body["type"], "webhook": res.Body["webhook"],
					"responseSchema": res.Body["responseSchema"], "sensitive": true}
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resource.Test(t, resource.TestCase{
				PreCheck:                 func() { testAccPreCheck(t) },
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				CheckDestroy:             testAccCheckDestroyed(t),
				Steps: []resource.TestStep{
					{
						Config: c.config,
						ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
							plancheck.ExpectKnownValue(c.addr, tfjsonpath.New(c.attr), knownvalue.Bool(false)),
						}},
					},
					{
						PreConfig: func() {
							cl, err := accClient()
							if err != nil {
								t.Fatal(err)
							}
							if _, err := cl.Do(t.Context(), "PATCH", c.path, c.mark(t, c.path)); err != nil {
								t.Fatalf("out-of-band PATCH failed, so the scenario was never set up: %v", err)
							}
						},
						RefreshState: true,
						Check:        resource.TestCheckResourceAttr(c.addr, c.attr, "true"),
					},
					{
						Config: c.config,
						Taint:  []string{c.addr},
						ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
							plancheck.ExpectResourceAction(c.addr, plancheck.ResourceActionDestroyBeforeCreate),
							plancheck.ExpectKnownValue(c.addr, tfjsonpath.New(c.attr), knownvalue.Bool(false)),
						}},
						Check: resource.TestCheckResourceAttr(c.addr, c.attr, "false"),
					},
				},
			})
		})
	}
}
