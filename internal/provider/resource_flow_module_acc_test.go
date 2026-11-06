// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// Live coverage for the two features that were, until this file, tested only against the local fake
// API in write_only_e2e_test.go and data_request_webhook_test.go: flow-module data requests through
// `webhook_json`, and write-only secret values.
//
// A FLOW-MODULE DATA REQUEST NEEDS NO CONNECT INSTANCE HERE. The service validates only the shape on
// save — that `moduleId` is present and `mockResponse` parses — and does not check that the module
// exists, is published or is externally invocable (documented under "Resolve flow module data request
// errors"). So the fixture names a module that does not exist and is never invoked: these tests hold
// no conversation. The shape is the control plane's own: webhook.flowModule = { moduleId, alias |
// version, mockResponse }, with mockResponse a JSON STRING, defaulted to "{}" when omitted.

const zzFlowModuleID = "zzprobe-module-does-not-exist"

// withMock also declares sendContext, which the service otherwise defaults to true: with both set,
// the configuration says everything GetDataRequest returns, so the import step can compare exactly.
func zzDRFlowModule(withMock bool) string {
	mock, sendContext := "", ""
	if withMock {
		mock = `, mockResponse = jsonencode({ ok = true })`
		sendContext = "\n sendContext = true"
	}
	return fmt.Sprintf(`resource "acxd_data_request" "fm" {
 data_request_id = "zzprobeFlowModuleDR"
 type = "object"

 webhook_json = jsonencode({
 implementation = "flow-module"%s
 flowModule = { moduleId = %q, alias = "$LATEST"%s }
 })

 response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`, sendContext, zzFlowModuleID, mock)
}

func TestAccDataRequest_flowModule(t *testing.T) {
	skipUnlessAcc(t)
	cfg := zzDRFlowModule(true)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrWith("acxd_data_request.fm", "webhook_json", func(v string) error {
						return mustContain(v, zzFlowModuleID, "the module reference should survive a refresh")
					}),
					resource.TestCheckNoResourceAttr("acxd_data_request.fm", "webhook.implementation"),
				),
			},
			{Config: cfg, PlanOnly: true},
			// IMPORT is the path this provider got wrong before 1.0.0-rc.4: it flattened the webhook into
			// the typed block, which has no flowModule field, so the module reference was lost and the
			// next apply would have sent a webhook without it.
			{
				ResourceName:      "acxd_data_request.fm",
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateCheck: func(s []*terraform.InstanceState) error {
					if len(s) != 1 {
						return fmt.Errorf("expected one imported instance, got %d", len(s))
					}
					if err := mustContain(s[0].Attributes["webhook_json"], zzFlowModuleID,
						"import must keep the module reference in webhook_json"); err != nil {
						return err
					}
					if v := s[0].Attributes["webhook.implementation"]; v != "" {
						return fmt.Errorf("import filled the typed webhook block (implementation %q), "+
							"which cannot represent a flow module", v)
					}
					return nil
				},
			},
		},
	})
}

// TestAccDataRequest_flowModuleDefaultMockResponse leaves out mockResponse, which the service then
// fills with "{}". A configuration that omits it must still plan clean.
func TestAccDataRequest_flowModuleDefaultMockResponse(t *testing.T) {
	skipUnlessAcc(t)
	cfg := zzDRFlowModule(false)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{Config: cfg},
			{Config: cfg, PlanOnly: true},
		},
	})
}

// Throwaway values that must never reach state. They are not secrets.
const (
	zzLiveWO1     = "zzprobe-live-write-only-1"
	zzLiveWO2     = "zzprobe-live-write-only-2"
	zzLiveWOHdr   = "zzprobe-live-write-only-header"
	zzLiveWOEnvHd = "zzprobe-live-write-only-env-header"
)

func TestAccWriteOnlySecret(t *testing.T) {
	skipUnlessAcc(t)
	cfg := func(value string, version int) string {
		return fmt.Sprintf(`resource "acxd_secret" "t" {
  name             = "zzprobeAccSecretWO"
  value_wo         = %q
  value_wo_version = %d
  description      = "acceptance probe (write-only)"
}`, value, version)
	}
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: cfg(zzLiveWO1, 1),
				Check: resource.ComposeAggregateTestCheckFunc(
					stateNeverContains(zzLiveWO1),
					resource.TestCheckNoResourceAttr("acxd_secret.t", "value"),
					resource.TestCheckNoResourceAttr("acxd_secret.t", "value_wo"),
					resource.TestCheckResourceAttr("acxd_secret.t", "value_wo_version", "1"),
				),
			},
			{Config: cfg(zzLiveWO1, 1), PlanOnly: true},
			// Rotation: bumping the version sends the new value through the real Update.
			{
				Config: cfg(zzLiveWO2, 2),
				Check: resource.ComposeAggregateTestCheckFunc(
					stateNeverContains(zzLiveWO1, zzLiveWO2),
					resource.TestCheckResourceAttr("acxd_secret.t", "value_wo_version", "2"),
				),
			},
			{Config: cfg(zzLiveWO2, 2), PlanOnly: true},
		},
	})
}

func TestAccWriteOnlyWebhookHeaders(t *testing.T) {
	skipUnlessAcc(t)
	cfg := fmt.Sprintf(`resource "acxd_data_request" "t" {
  data_request_id = "zzprobeAccWriteOnlyDR"
  type            = "object"
  webhook = {
    implementation = "external"
    method         = "POST"
    send_context   = false
    url            = %[1]q
    headers        = [{ key = "x-shared-secret", value_wo = %[2]q, value_wo_version = 1 }]
    environments = {
      production = { url = %[1]q, headers = [{ key = "x-env-secret", value_wo = %[3]q, value_wo_version = 1 }] }
    }
  }
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`, zzWebhookURL, zzLiveWOHdr, zzLiveWOEnvHd)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					stateNeverContains(zzLiveWOHdr, zzLiveWOEnvHd),
					resource.TestCheckResourceAttr("acxd_data_request.t", "webhook.headers.0.key", "x-shared-secret"),
					resource.TestCheckNoResourceAttr("acxd_data_request.t", "webhook.headers.0.value_wo"),
				),
			},
			{Config: cfg, PlanOnly: true},
		},
	})
}

// TestAccDataRequest_flowModuleTyped drives the typed `flow_module` and `flow_module_environments`
// attributes against the live service. A clean re-plan is not enough on its own here — Read does not
// refresh the typed block — so the check also GETs the data request and asserts the service STORED
// both containers, which is the first live evidence that `flowModuleEnvironments` is accepted.
func TestAccDataRequest_flowModuleTyped(t *testing.T) {
	skipUnlessAcc(t)
	const id = "zzprobeTypedFlowModuleDR"
	cfg := fmt.Sprintf(`resource "acxd_data_request" "fm" {
  data_request_id = %q
  type            = "object"
  webhook = {
    implementation = "flow-module"
    send_context   = true
    flow_module = {
      module_id     = %[2]q
      alias         = "$LATEST"
      mock_response = jsonencode({ ok = true })
    }
    flow_module_environments = {
      production  = { module_id = %[2]q, alias = "$LATEST" }
      development = { module_id = %[2]q, version = 1 }
    }
  }
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`, id, zzFlowModuleID)

	stored := func(*terraform.State) error {
		c, err := accClient()
		if err != nil {
			return err
		}
		res, err := c.Do(t.Context(), "GET", "/sdk/data-requests/"+id, nil)
		if err != nil {
			return err
		}
		wh, _ := res.Body["webhook"].(map[string]any)
		fm, _ := wh["flowModule"].(map[string]any)
		if fm["moduleId"] != zzFlowModuleID || fm["alias"] != "$LATEST" {
			return fmt.Errorf("the service did not store flowModule as sent: %v", fm)
		}
		envs, _ := wh["flowModuleEnvironments"].(map[string]any)
		prod, _ := envs["production"].(map[string]any)
		dev, _ := envs["development"].(map[string]any)
		if prod["moduleId"] != zzFlowModuleID || prod["alias"] != "$LATEST" {
			return fmt.Errorf("flowModuleEnvironments.production was not stored as sent: %v", envs)
		}
		if v, _ := dev["version"].(float64); dev["moduleId"] != zzFlowModuleID || v != 1 {
			return fmt.Errorf("flowModuleEnvironments.development was not stored as sent: %v", envs)
		}
		return nil
	}

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					stored,
					resource.TestCheckResourceAttr("acxd_data_request.fm", "webhook.flow_module.module_id", zzFlowModuleID),
					resource.TestCheckResourceAttr("acxd_data_request.fm", "webhook.flow_module_environments.development.version", "1"),
					resource.TestCheckNoResourceAttr("acxd_data_request.fm", "webhook_json"),
				),
			},
			{Config: cfg, PlanOnly: true},
			// Import still lands a flow-module webhook in webhook_json; it must keep BOTH containers.
			{
				ResourceName:  "acxd_data_request.fm",
				ImportState:   true,
				ImportStateId: id,
				ImportStateCheck: func(s []*terraform.InstanceState) error {
					if len(s) != 1 {
						return fmt.Errorf("expected one imported instance, got %d", len(s))
					}
					js := s[0].Attributes["webhook_json"]
					for _, want := range []string{zzFlowModuleID, "flowModuleEnvironments", "development"} {
						if err := mustContain(js, want, "import must keep the flow-module config"); err != nil {
							return err
						}
					}
					return nil
				},
			},
		},
	})
}
