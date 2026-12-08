// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// A typed webhook block whose value is known only after apply must plan.
//
// A configuration can build the whole `webhook`, its `flow_module`, its `headers` list, its
// `environments` map or one of its entries from another resource's output, so that part is unknown
// on the first plan. Terraform
// plans that fine; the provider has to as well. These run the real Terraform CLI against the local
// fake in write_only_e2e_test.go, with `terraform_data` as the source of the unknown value. No live
// service and no credentials.

func TestDataRequestTypedWebhook_UnknownObjectsPlan(t *testing.T) {
	requireTerraformBinary(t)

	cases := map[string]string{
		// Control: the object is known and only its attributes are unknown.
		"flow_module attributes": `
resource "terraform_data" "src" {
  input = { module_id = "11111111-2222-3333-4444-555555555555", alias = "$LATEST" }
}
resource "acxd_data_request" "t" {
  data_request_id = "zzprobeUnknownFM"
  type            = "object"
  webhook = {
    implementation = "flow-module"
    flow_module = {
      module_id     = terraform_data.src.output.module_id
      alias         = terraform_data.src.output.alias
      version       = null
      mock_response = null
    }
  }
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`,
		"whole flow_module": `
resource "terraform_data" "src" {
  input = { module_id = "11111111-2222-3333-4444-555555555555", alias = "$LATEST", version = null, mock_response = null }
}
resource "acxd_data_request" "t" {
  data_request_id = "zzprobeUnknownFMWhole"
  type            = "object"
  webhook = {
    implementation = "flow-module"
    flow_module    = terraform_data.src.output
  }
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`,
		"environments entry": `
resource "terraform_data" "src" {
  input = { url = "https://example.com/prod/", headers = null }
}
resource "acxd_data_request" "t" {
  data_request_id = "zzprobeUnknownEnv"
  type            = "object"
  webhook = {
    implementation = "external"
    method         = "POST"
    url            = "https://example.com/webhook/"
    environments = {
      production  = terraform_data.src.output
      development = { url = "https://example.com/dev/" }
    }
  }
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`,
		"headers element attributes": `
resource "terraform_data" "src" {
  input = { value = "abc" }
}
resource "acxd_data_request" "t" {
  data_request_id = "zzprobeUnknownHdr"
  type            = "object"
  webhook = {
    implementation = "external"
    method         = "POST"
    url            = "https://example.com/webhook/"
    headers        = [{ key = "x-trace", value = terraform_data.src.output.value }]
  }
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`,
		"whole webhook": `
resource "terraform_data" "src" {
  input = { implementation = "external", method = "POST", url = "https://example.com/w/", version = null, send_context = null, code = null, headers = null, environments = null, flow_module = null, flow_module_environments = null }
}
resource "acxd_data_request" "t" {
  data_request_id = "zzprobeUnknownWebhook"
  type            = "object"
  webhook         = terraform_data.src.output
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`,
		"whole headers list": `
resource "terraform_data" "src" {
  input = [{ key = "x-a", value = "v", value_wo = null, value_wo_version = null, dynamic = null, required = null, sensitive = null }]
}
resource "acxd_data_request" "t" {
  data_request_id = "zzprobeUnknownHdrList"
  type            = "object"
  webhook = {
    implementation = "external"
    method         = "POST"
    url            = "https://example.com/w/"
    headers        = terraform_data.src.output
  }
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`,
		"whole environments map": `
resource "terraform_data" "src" {
  input = { production = { url = "https://example.com/p/", headers = null }, development = { url = "https://example.com/d/", headers = null } }
}
resource "acxd_data_request" "t" {
  data_request_id = "zzprobeUnknownEnvMap"
  type            = "object"
  webhook = {
    implementation = "external"
    method         = "POST"
    environments   = terraform_data.src.output
  }
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`,
		"flow_module_environments entry": `
resource "terraform_data" "src" {
  input = { module_id = "11111111-2222-3333-4444-555555555555", alias = "$LATEST", version = null }
}
resource "acxd_data_request" "t" {
  data_request_id = "zzprobeUnknownFMEnv"
  type            = "object"
  webhook = {
    implementation = "flow-module"
    flow_module    = { module_id = "11111111-2222-3333-4444-555555555555", alias = "$LATEST" }
    flow_module_environments = { development = terraform_data.src.output }
  }
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`,
	}

	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			fake := newFakeACXD()
			srv := httptest.NewServer(fake)
			defer srv.Close()
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{{
					Config: woProviderBlock(srv.URL) + body,
					Check:  resource.TestCheckResourceAttrSet("acxd_data_request.t", "id"),
				}},
			})
		})
	}
}

// A whole `headers` element known only after apply still fails to plan, and not because of this
// provider. terraform-plugin-framework v1.19.0 reads a nested attribute of an unknown list element
// as null, so its own Required check (internal/fwserver/attribute_validation.go) reports
// `webhook.headers[0].key` as missing before the provider sees the value. Build the element in
// configuration with an unknown `value`, as the passing case above does. This pins the framework's
// behavior so an upgrade that fixes it shows up here.
func TestDataRequestTypedWebhook_UnknownHeaderElementIsAFrameworkLimit(t *testing.T) {
	requireTerraformBinary(t)
	fake := newFakeACXD()
	srv := httptest.NewServer(fake)
	defer srv.Close()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: woProviderBlock(srv.URL) + `
resource "terraform_data" "src" {
  input = { key = "x-trace", value = "abc", value_wo = null, value_wo_version = null, dynamic = null, required = null, sensitive = null }
}
resource "acxd_data_request" "t" {
  data_request_id = "zzprobeUnknownHdrWhole"
  type            = "object"
  webhook = {
    implementation = "external"
    method         = "POST"
    url            = "https://example.com/webhook/"
    headers        = [terraform_data.src.output]
  }
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`,
			ExpectError: regexp.MustCompile(`Missing Configuration for Required Attribute`),
		}},
	})
}

// An unknown leaf, such as a URL or module id from another resource, must not switch off the
// plan-time checks on the parts of the block that are known. Each case is invalid in a known part.
func TestDataRequestTypedWebhook_KnownPartsStillValidatedAtPlan(t *testing.T) {
	requireTerraformBinary(t)
	cases := map[string]struct {
		body string
		want *regexp.Regexp
	}{
		"header value and value_wo both set, url unknown": {`
resource "terraform_data" "src" { input = "https://example.com/" }
resource "acxd_data_request" "t" {
  data_request_id = "zzvalHdr"
  type            = "object"
  webhook = {
    implementation = "external"
    method         = "POST"
    url            = terraform_data.src.output
    headers        = [{ key = "x-a", value = "v", value_wo = "w" }]
  }
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`, regexp.MustCompile(`set exactly one of`)},
		"flow module version 0, module_id unknown": {`
resource "terraform_data" "src" { input = "11111111-2222-3333-4444-555555555555" }
resource "acxd_data_request" "t" {
  data_request_id = "zzvalFMv0"
  type            = "object"
  webhook = {
    implementation = "flow-module"
    flow_module = { module_id = terraform_data.src.output, version = 0 }
  }
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`, regexp.MustCompile(`version must be 1 or greater`)},
		"environment sets alias and version, module_id unknown": {`
resource "terraform_data" "src" { input = "11111111-2222-3333-4444-555555555555" }
resource "acxd_data_request" "t" {
  data_request_id = "zzvalFMenv"
  type            = "object"
  webhook = {
    implementation = "flow-module"
    flow_module = { module_id = terraform_data.src.output, alias = "$LATEST" }
    flow_module_environments = { development = { alias = "a", version = 2 } }
  }
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`, regexp.MustCompile(`sets both alias and version`)},
		"flow-module naming no module, url unknown": {`
resource "terraform_data" "src" { input = "https://example.com/" }
resource "acxd_data_request" "t" {
  data_request_id = "zzvalFMnone"
  type            = "object"
  webhook = {
    implementation = "flow-module"
    url            = terraform_data.src.output
  }
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`, regexp.MustCompile(`names no flow module`)},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(newFakeACXD())
			defer srv.Close()
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{{
					Config: woProviderBlock(srv.URL) + c.body, PlanOnly: true, ExpectError: c.want,
				}},
			})
		})
	}
}

// A whole flow_module unknown at plan and invalid once known. The plan cannot see the defect, so
// Terraform's apply-time validation has to stop it before any request reaches the API.
func TestDataRequestTypedWebhook_UnknownThenInvalidStoppedBeforeAPI(t *testing.T) {
	requireTerraformBinary(t)
	fake := newFakeACXD()
	srv := httptest.NewServer(fake)
	defer srv.Close()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: woProviderBlock(srv.URL) + `
resource "terraform_data" "src" {
  input = { module_id = "m1", alias = null, version = 0, mock_response = null }
}
resource "acxd_data_request" "t" {
  data_request_id = "zzvalFMlate"
  type            = "object"
  webhook = {
    implementation = "flow-module"
    flow_module    = terraform_data.src.output
  }
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`,
			ExpectError: regexp.MustCompile(`Flow module version must be 1 or greater`),
		}},
	})
	if fake.sawInWrites("zzvalFMlate") {
		t.Fatalf("an invalid data request reached the API")
	}
}

// Both front doors set while the typed block holds an unknown object: still rejected at plan.
func TestDataRequestTypedWebhook_BothDoorsWithUnknownTyped(t *testing.T) {
	requireTerraformBinary(t)
	srv := httptest.NewServer(newFakeACXD())
	defer srv.Close()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: woProviderBlock(srv.URL) + `
resource "terraform_data" "src" { input = { url = "https://example.com/", headers = null } }
resource "acxd_data_request" "t" {
  data_request_id = "zzvalBoth"
  type            = "object"
  webhook = {
    implementation = "external"
    environments = { production = terraform_data.src.output }
  }
  webhook_json = jsonencode({ implementation = "external", url = "https://example.com/" })
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`, PlanOnly: true, ExpectError: regexp.MustCompile(`two front doors`),
		}},
	})
}

// The webhook_json door is unchanged: an invalid flow-module webhook still fails at plan.
func TestDataRequestJSONWebhook_FlowModuleStillValidated(t *testing.T) {
	requireTerraformBinary(t)
	srv := httptest.NewServer(newFakeACXD())
	defer srv.Close()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: woProviderBlock(srv.URL) + `
resource "acxd_data_request" "t" {
  data_request_id = "zzvalJSON"
  type            = "object"
  webhook_json = jsonencode({ implementation = "flow-module", flowModule = { moduleId = "m", version = 0 } })
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`, PlanOnly: true, ExpectError: regexp.MustCompile(`version must be 1 or greater`),
		}},
	})
}

// A known-invalid header beside an unknown container is skipped at plan; the apply-time
// re-validation must still stop it before the API.
func TestDataRequestTypedWebhook_KnownDefectBesideUnknownContainerStoppedBeforeAPI(t *testing.T) {
	requireTerraformBinary(t)
	fake := newFakeACXD()
	srv := httptest.NewServer(fake)
	defer srv.Close()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: woProviderBlock(srv.URL) + `
resource "terraform_data" "src" { input = { url = "https://example.com/p/", headers = null } }
resource "acxd_data_request" "t" {
  data_request_id = "zzvalHdrLate"
  type            = "object"
  webhook = {
    implementation = "external"
    method         = "POST"
    headers        = [{ key = "x-a", value = "v", value_wo = "w" }]
    environments   = { production = terraform_data.src.output, development = { url = "https://example.com/d/" } }
  }
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`,
			ExpectError: regexp.MustCompile(`set exactly one of`),
		}},
	})
	if fake.sawInWrites("zzvalHdrLate") {
		t.Fatalf("an invalid data request reached the API")
	}
}

// Update path: a known flow_module becomes unknown on the next plan (its source changes), and
// then invalid once known. The PATCH must not be sent.
func TestDataRequestTypedWebhook_UpdateUnknownThenInvalidStoppedBeforeAPI(t *testing.T) {
	requireTerraformBinary(t)
	fake := newFakeACXD()
	srv := httptest.NewServer(fake)
	defer srv.Close()
	cfg := func(version string) string {
		return woProviderBlock(srv.URL) + fmt.Sprintf(`
resource "terraform_data" "src" {
  input = { module_id = "m1", alias = null, version = %s, mock_response = null }
}
resource "acxd_data_request" "t" {
  data_request_id = "zzvalUpd"
  type            = "object"
  webhook = {
    implementation = "flow-module"
    flow_module    = terraform_data.src.output
  }
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`, version)
	}
	var writesAfterStep1 int
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: cfg("3"), Check: func(*terraform.State) error {
				fake.mu.Lock()
				writesAfterStep1 = len(fake.received)
				fake.mu.Unlock()
				return nil
			}},
			{Config: cfg("4"), Check: func(*terraform.State) error {
				fake.mu.Lock()
				defer fake.mu.Unlock()
				last := fake.received[len(fake.received)-1]
				if !strings.Contains(last, `"version":4`) {
					return fmt.Errorf("update did not send version 4: %s", last)
				}
				writesAfterStep1 = len(fake.received)
				return nil
			}},
			{Config: cfg("0"), ExpectError: regexp.MustCompile(`Flow module version must be 1 or greater`)},
		},
	})
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.received) != writesAfterStep1 {
		t.Fatalf("an invalid update reached the API: %v", fake.received[writesAfterStep1:])
	}
}

// A whole `webhook` known only after apply is still "set": with `webhook_json` also set, the plan
// must reject the two front doors rather than treat the unknown block as absent.
func TestDataRequestTypedWebhook_BothDoorsWithWholeUnknownWebhook(t *testing.T) {
	requireTerraformBinary(t)
	srv := httptest.NewServer(newFakeACXD())
	defer srv.Close()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: woProviderBlock(srv.URL) + `
resource "terraform_data" "src" {
  input = { implementation = "external", method = "POST", url = "https://example.com/", version = null, send_context = null, code = null, headers = null, environments = null, flow_module = null, flow_module_environments = null }
}
resource "acxd_data_request" "t" {
  data_request_id = "zzvalWholeBoth"
  type            = "object"
  webhook         = terraform_data.src.output
  webhook_json    = jsonencode({ implementation = "external", url = "https://example.com/" })
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`,
			// Not at plan: an unknown webhook may still turn out null, so the plan does not judge it
			// (`webhook = x == null ? null : {...}` is the module case). It is rejected at apply, by
			// buildWebhookBody, before any request reaches the service.
			ExpectError: regexp.MustCompile(`two front doors`),
		}},
	})
}
