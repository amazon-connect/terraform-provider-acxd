// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// A configuration-driven module passes every nested list in from a variable, a module input or
// another resource. Terraform validates such a configuration with those values unknown, on
// `terraform validate` and at the start of every plan. Validators that decoded the whole configuration
// into a model with Go slices or struct pointers failed there with "Value Conversion Error", so the
// module could not even be planned. This runs a real `terraform plan` on such a configuration for every
// resource whose validator reads a nested list or object.
func TestValidateConfig_ValuesFromVariables(t *testing.T) {
	requireTerraformBinary(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{})
	}))
	t.Cleanup(srv.Close)

	config := woProviderBlock(srv.URL) + `
variable "guardrails" {
  type = any
  default = {
    g1 = {
      trigger = "input"
      rules = [{
        name        = "r1"
        detection   = { method = "keyword", keywords = ["sue"] }
        enforcement = { action = "flag" }
      }]
    }
  }
}

resource "acxd_guardrail" "this" {
  for_each = var.guardrails
  name     = each.key
  trigger  = each.value.trigger
  rules    = each.value.rules
}

variable "slot_types" {
  type    = list(object({ name = string, type = string }))
  default = [{ name = "account", type = "NLX.AlphaNumeric" }]
}

resource "acxd_flow" "this" {
  flow_id    = "zzVarFlow"
  untrained  = true
  slot_types = var.slot_types
  nodes_json = jsonencode({ s = { nodeId = "s", type = "start", childNodes = [] } })
}

variable "flow_ids" {
  type    = list(string)
  default = ["zzVarFlow"]
}

resource "acxd_application" "this" {
  name          = "zzVarApp"
  flow_ids      = var.flow_ids
  settings_json = jsonencode({ languageCode = "en-US" })
}

variable "workspace_roles" {
  type    = list(object({ workspace_id = string, role = string }))
  default = [{ workspace_id = "00000000-0000-4000-8000-000000000000", role = "read-only" }]
}

resource "acxd_programmatic_user" "this" {
  name            = "zzVarUser"
  workspace_roles = var.workspace_roles
}

variable "webhook" {
  type = any
  default = {
    implementation = "external"
    method         = "POST"
    send_context   = false
    url            = "https://example.com/webhook/"
  }
}

resource "acxd_data_request" "this" {
  data_request_id = "zzVarDR"
  type            = "object"
  webhook         = var.webhook
}
`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps:                    []resource.TestStep{{Config: config, PlanOnly: true, ExpectNonEmptyPlan: true}},
	})
}

// The checks still run once the values are known: the same variables carrying an invalid value fail
// the plan with the validator's own error, not a conversion error.
func TestValidateConfig_ValuesFromVariablesStillChecked(t *testing.T) {
	requireTerraformBinary(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{})
	}))
	t.Cleanup(srv.Close)
	cases := []struct{ name, config, want string }{
		{"guardrail keyword without keywords", `
variable "rules" {
  type    = any
  default = [{ name = "r1", detection = { method = "keyword" }, enforcement = { action = "flag" } }]
}
resource "acxd_guardrail" "this" {
  name    = "zzVarGuard"
  trigger = "input"
  rules   = var.rules
}`, `keywords are required for method = "keyword"`},
		{"programmatic user with both role and role_id", `
variable "roles" {
  type    = any
  default = [{ workspace_id = "00000000-0000-4000-8000-000000000000", role = "read-only", role_id = "00000000-0000-4000-8000-000000000001" }]
}
resource "acxd_programmatic_user" "this" {
  name            = "zzVarUser"
  workspace_roles = var.roles
}`, `role and role_id are mutually exclusive`},
		{"flow main language not among its languages", `
variable "codes" {
  type    = list(string)
  default = ["fr-FR"]
}
resource "acxd_flow" "this" {
  flow_id            = "zzVarFlow"
  untrained          = true
  main_language_code = "en-US"
  language_codes     = var.codes
  nodes_json         = jsonencode({ s = { nodeId = "s", type = "start", childNodes = [] } })
}`, `(?s)main.*language`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{{
					Config:      woProviderBlock(srv.URL) + c.config,
					PlanOnly:    true,
					ExpectError: regexp.MustCompile(c.want),
				}},
			})
		})
	}
}
