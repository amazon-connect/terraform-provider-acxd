// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// A PROVIDER WITHOUT A TOKEN CONFIGURES, AND ONLY AN API CALL FAILS. Terraform configures the
// provider whenever a module uses it, even at `count = 0` with nothing in state, which is how a
// module is bootstrapped before any token exists. Configure used to reject the missing token, so
// that plan failed with nothing to call. These run a real `terraform plan` with no token in the
// configuration or the environment, and check that no request reaches the server either way.
func TestNoToken_PlanWithNothingToCallSucceeds(t *testing.T) {
	requireTerraformBinary(t)
	srv, hits := noTokenServer(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: noTokenProviderBlock(srv.URL) + `
resource "acxd_flow" "disabled" {
  count      = 0
  flow_id    = "zzNoToken"
  untrained  = true
  nodes_json = jsonencode({ s = { nodeId = "s", type = "start", childNodes = [] } })
}
`,
			PlanOnly: true,
		}},
	})
	if n := hits.Load(); n != 0 {
		t.Errorf("a plan with nothing to call sent %d request(s); it must send none", n)
	}
}

func TestNoToken_FirstAPICallFailsClosed(t *testing.T) {
	requireTerraformBinary(t)
	srv, hits := noTokenServer(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:      noTokenProviderBlock(srv.URL) + `data "acxd_workspaces" "all" {}`,
			PlanOnly:    true,
			ExpectError: regexp.MustCompile(`api_token is required`),
		}},
	})
	if n := hits.Load(); n != 0 {
		t.Errorf("a data source read without a token sent %d request(s); it must send none", n)
	}
}

// noTokenServer counts requests and clears both token env vars, so neither the configuration nor
// the environment supplies one.
func noTokenServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Setenv("ACXD_SDK_API_TOKEN", "")
	t.Setenv("NLX_SDK_API_TOKEN", "")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		writeJSON(w, http.StatusOK, map[string]any{})
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// noTokenProviderBlock sets a workspace so that, with a token, the configure-time preflight would
// send `GET /sdk/team`. Without one it must not.
func noTokenProviderBlock(url string) string {
	return fmt.Sprintf(`provider "acxd" {
  endpoint     = %q
  workspace_id = "w"
}
`, url)
}
