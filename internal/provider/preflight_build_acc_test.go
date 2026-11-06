// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// The gate, end to end against the live service.
//
// Two directions matter equally. It must FAIL a build whose flow references something that does not
// exist — the failure the service reports as `BUILT` — and it must NOT fail a build that is fine, which
// is the direction that decides whether anyone leaves the feature switched on.

const zzPreflightFlowNodes = `{
  "11111111-1111-4111-8111-111111111111": {
    "nodeId":"11111111-1111-4111-8111-111111111111","type":"start","messages":[],"modalities":{},
    "metadata":{"stateModifications":[],"name":null},
    "canvasMetadata":{"x":0,"y":0,"width":240,"height":100,"isMinimized":false},
    "childNodes":[{"name":null,"conditions":[],"nodeId":"22222222-2222-4222-8222-222222222222"}]
  },
  "22222222-2222-4222-8222-222222222222": {
    "nodeId":"22222222-2222-4222-8222-222222222222","type":"basic",
    "messages":[{"messageId":"33333333-3333-4333-8333-333333333333","type":"text",
                 "body":"Hello {zzprobeNoSuchContextVar:NLX.Context}","skipTranslation":false}],
    "modalities":{},"metadata":{"stateModifications":[],"name":null},
    "canvasMetadata":{"x":300,"y":0,"width":240,"height":100,"isMinimized":false},"childNodes":[]
  }
}`

func zzPreflightConfig(skip bool) string {
	skipLine := ""
	if skip {
		skipLine = "  skip_preflight = true\n"
	}
	return `
resource "acxd_flow" "pf" {
  flow_id            = "zzprobePreflightFlow"
  untrained          = true
  main_language_code = "en-US"
  nodes_json         = <<-EOT
` + zzPreflightFlowNodes + `
EOT
}

resource "acxd_application" "pf" {
  name     = "zzprobePreflightApp"
  flow_ids = [acxd_flow.pf.flow_id]
  settings = {
    language_code  = "en-US"
    language_codes = ["en-US"]
    default_flows  = { welcome = { flow_id = acxd_flow.pf.flow_id } }
  }
}

resource "acxd_application_build" "pf" {
  application_id = acxd_application.pf.id
  version        = "v0.0.1"
  content_hash   = "preflight-probe"
` + skipLine + `}
`
}

// The build must be REFUSED, naming the missing context variable — before the build is cut, because
// afterwards the service reports BUILT and says nothing.
func TestAccBuildPreflightBlocksUnresolvedReference(t *testing.T) {
	skipUnlessAcc(t)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{{
			Config: zzPreflightConfig(false),
			// Matching the guidance, not merely the failure: an error that does not name the variable is
			// no more useful than the silence it replaces.
			ExpectError: regexp.MustCompile(`(?s)context variable that does not exist.*zzprobeNoSuchContextVar`),
		}},
	})
}

// THE DIRECTION THAT DECIDES ADOPTION: the same application builds when the escape hatch is set, so a
// caller is never stuck behind a gate that is wrong about them.
func TestAccBuildPreflightEscapeHatchWorks(t *testing.T) {
	skipUnlessAcc(t)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{{
			Config: zzPreflightConfig(true),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("acxd_application_build.pf", "status", "BUILT"),
			),
		}},
	})
}
