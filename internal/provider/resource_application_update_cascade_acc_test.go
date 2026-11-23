// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// An ordinary edit to an application must update it in place and leave its build alone. In 1.0.0
// acxd_application.id had no UseStateForUnknown, so ANY update planned the id as unknown, and the
// build's application_id (RequiresReplace) replaced the build — and with it, in a real
// configuration, the deployment. No test edited an application that a build depended on.
const zzCascadeFlowNodes = `{
  "11111111-1111-4111-8111-111111111111": {
    "nodeId":"11111111-1111-4111-8111-111111111111","type":"start","messages":[],"modalities":{},
    "metadata":{"stateModifications":[],"name":null},
    "canvasMetadata":{"x":0,"y":0,"width":240,"height":100,"isMinimized":false},
    "childNodes":[{"name":null,"conditions":[],"nodeId":"22222222-2222-4222-8222-222222222222"}]
  },
  "22222222-2222-4222-8222-222222222222": {
    "nodeId":"22222222-2222-4222-8222-222222222222","type":"basic",
    "messages":[{"messageId":"33333333-3333-4333-8333-333333333333","type":"text",
                 "body":"Hello","skipTranslation":false}],
    "modalities":{},"metadata":{"stateModifications":[],"name":null},
    "canvasMetadata":{"x":300,"y":0,"width":240,"height":100,"isMinimized":false},"childNodes":[]
  }
}`

func zzCascadeConfig(description string) string {
	return fmt.Sprintf(`
resource "acxd_flow" "c" {
  flow_id            = "zzprobeCascadeFlow"
  untrained          = true
  main_language_code = "en-US"
  nodes_json         = <<-EOT
%s
EOT
}

resource "acxd_application" "c" {
  name        = "zzprobeCascadeApp"
  description = %q
  flow_ids    = [acxd_flow.c.flow_id]
  settings = {
    language_code  = "en-US"
    language_codes = ["en-US"]
    default_flows  = { welcome = { flow_id = acxd_flow.c.flow_id } }
  }
}

resource "acxd_application_build" "c" {
  application_id = acxd_application.c.id
  version        = "v0.0.1"
  content_hash   = "cascade-probe"
}
`, zzCascadeFlowNodes, description)
}

func TestAccApplication_updateDoesNotReplaceBuild(t *testing.T) {
	skipUnlessAcc(t)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{Config: zzCascadeConfig("cascade test one")},
			{
				Config: zzCascadeConfig("cascade test two"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("acxd_application.c", plancheck.ResourceActionUpdate),
						// Known, not "(known after apply)": an unknown id is what forced the replacement.
						plancheck.ExpectKnownValue("acxd_application.c", tfjsonpath.New("id"), knownvalue.NotNull()),
						plancheck.ExpectResourceAction("acxd_application_build.c", plancheck.ResourceActionNoop),
					},
				},
			},
		},
	})
}
