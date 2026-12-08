// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// Live coverage for the unknown typed webhook fix: the shapes data_request_unknown_typed_e2e_test.go
// plans against a fake, applied against the service, with a check that it stored what was sent.

// checkDestroyedSkippingTerraformData runs the suite's CheckDestroy without the terraform_data
// helper, which lives only in state and has no service record to probe.
func checkDestroyedSkippingTerraformData(t *testing.T) resource.TestCheckFunc {
	inner := testAccCheckDestroyed(t)
	return func(s *terraform.State) error {
		for k := range s.RootModule().Resources {
			if strings.HasPrefix(k, "terraform_data.") {
				delete(s.RootModule().Resources, k)
			}
		}
		return inner(s)
	}
}

// TestAccDataRequestTypedWebhook_unknownObjects plans and applies a typed webhook whose whole
// `flow_module`, or whole `environments` entry, comes from another resource's output, then checks
// the service stored what Terraform sent and the next plan is empty.
func TestAccDataRequestTypedWebhook_unknownObjects(t *testing.T) {
	skipUnlessAcc(t)
	cases := map[string]struct {
		id, cfg string
		stored  func(wh map[string]any) error
	}{
		"whole flow_module": {
			id: "zzprobeAccUnknownFM",
			cfg: fmt.Sprintf(`resource "terraform_data" "src" {
  input = { module_id = %[2]q, alias = "$LATEST", version = null, mock_response = jsonencode({ ok = true }) }
}
resource "acxd_data_request" "t" {
  data_request_id = %[1]q
  type            = "object"
  webhook = {
    implementation = "flow-module"
    flow_module    = terraform_data.src.output
  }
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`, "zzprobeAccUnknownFM", zzFlowModuleID),
			stored: func(wh map[string]any) error {
				fm, _ := wh["flowModule"].(map[string]any)
				if fm["moduleId"] != zzFlowModuleID || fm["alias"] != "$LATEST" {
					return fmt.Errorf("flowModule not stored as sent: %v", fm)
				}
				return nil
			},
		},
		"environments entry": {
			id: "zzprobeAccUnknownEnv",
			cfg: fmt.Sprintf(`resource "terraform_data" "src" {
  input = { url = %[2]q, headers = null }
}
resource "acxd_data_request" "t" {
  data_request_id = %[1]q
  type            = "object"
  webhook = {
    implementation = "external"
    method         = "POST"
    url            = %[2]q
    environments   = { production = terraform_data.src.output }
  }
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`, "zzprobeAccUnknownEnv", zzWebhookURL),
			stored: func(wh map[string]any) error {
				envs, _ := wh["environments"].(map[string]any)
				prod, _ := envs["production"].(map[string]any)
				if prod["url"] != zzWebhookURL {
					return fmt.Errorf("environments.production not stored as sent: %v", envs)
				}
				return nil
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			stored := func(*terraform.State) error {
				c, err := accClient()
				if err != nil {
					return err
				}
				res, err := c.Do(t.Context(), "GET", "/sdk/data-requests/"+tc.id, nil)
				if err != nil {
					return err
				}
				wh, _ := res.Body["webhook"].(map[string]any)
				return tc.stored(wh)
			}
			resource.Test(t, resource.TestCase{
				PreCheck:                 func() { testAccPreCheck(t) },
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				CheckDestroy:             checkDestroyedSkippingTerraformData(t),
				Steps: []resource.TestStep{
					{Config: tc.cfg, Check: stored},
					{Config: tc.cfg, PlanOnly: true},
				},
			})
		})
	}
}
