// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// The case the build gate cannot see, reproduced deliberately.
//
// A build is only cut when `content_hash` changes. Breaking a reference WITHOUT touching a flow — here
// by never declaring the context variable the flow writes — leaves the hash unchanged, so the gate
// never runs. That is the gap this data source exists for, so the test builds exactly that shape:
// `skip_preflight` lets the build through, and the data source must still report the problem.

const zzPreflightDSFlow = `{
  "11111111-1111-4111-8111-111111111111": {
    "nodeId":"11111111-1111-4111-8111-111111111111","type":"start","messages":[],"modalities":{},
    "metadata":{"stateModifications":[],"name":null},
    "canvasMetadata":{"x":0,"y":0,"width":240,"height":100,"isMinimized":false},
    "childNodes":[{"name":null,"conditions":[],"nodeId":"22222222-2222-4222-8222-222222222222"}]
  },
  "22222222-2222-4222-8222-222222222222": {
    "nodeId":"22222222-2222-4222-8222-222222222222","type":"basic",
    "messages":[{"messageId":"33333333-3333-4333-8333-333333333333","type":"text",
                 "body":"hello","skipTranslation":false}],
    "modalities":{},
    "metadata":{"name":null,"stateModifications":[
      {"name":"zzprobeDSNeverDeclared","type":"context","modification":"set",
       "value":{"type":"constant","value":"true"}}]},
    "canvasMetadata":{"x":300,"y":0,"width":240,"height":100,"isMinimized":false},"childNodes":[]
  }
}`

const zzPreflightDSConfig = `
resource "acxd_flow" "ds" {
  flow_id            = "zzprobePreflightDSFlow"
  untrained          = true
  main_language_code = "en-US"
  nodes_json         = <<-EOT
` + zzPreflightDSFlow + `
EOT
}

resource "acxd_application" "ds" {
  name     = "zzprobePreflightDSApp"
  flow_ids = [acxd_flow.ds.flow_id]
  settings = {
    language_code  = "en-US"
    language_codes = ["en-US"]
    default_flows  = { welcome = { flow_id = acxd_flow.ds.flow_id } }
  }
}

data "acxd_application_preflight" "ds" {
  application_id = acxd_application.ds.id
}
`

func TestAccApplicationPreflightDataSource(t *testing.T) {
	skipUnlessAcc(t)
	const addr = "data.acxd_application_preflight.ds"
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{{
			Config: zzPreflightDSConfig,
			ConfigStateChecks: []statecheck.StateCheck{
				// The whole point: not ok, because a flow writes a context variable nobody declared —
				// and no build was cut, so the gate never looked.
				statecheck.ExpectKnownValue(addr, tfjsonpath.New("ok"), knownvalue.Bool(false)),
				statecheck.ExpectKnownValue(addr, tfjsonpath.New("error_count"), knownvalue.Int64Exact(1)),
				// The summary is what a `check` block shows, so it has to name the thing rather than
				// only count it.
				statecheck.ExpectKnownValue(addr, tfjsonpath.New("summary"),
					knownvalue.StringRegexp(regexpMustCompile(`context variable that does not exist`))),
				statecheck.ExpectKnownValue(addr, tfjsonpath.New("findings").AtSliceIndex(0).AtMapKey("severity"),
					knownvalue.StringExact("error")),
				statecheck.ExpectKnownValue(addr, tfjsonpath.New("findings").AtSliceIndex(0).AtMapKey("detail"),
					knownvalue.StringRegexp(regexpMustCompile(`zzprobeDSNeverDeclared`))),
			},
		}},
	})
}

// And the direction that decides whether anyone leaves the check in place: a healthy application must
// report ok, with an empty findings list.
func TestAccApplicationPreflightDataSource_healthyApplicationIsOK(t *testing.T) {
	skipUnlessAcc(t)
	const addr = "data.acxd_application_preflight.ok"
	cfg := `
resource "acxd_context_variable" "ok" {
  name        = "zzprobeDSDeclared"
  schema_json = jsonencode({ type = "string" })
}

resource "acxd_flow" "ok" {
  flow_id            = "zzprobePreflightOKFlow"
  untrained          = true
  main_language_code = "en-US"
  nodes_json         = <<-EOT
` + zzPreflightDSFlow_declared + `
EOT
  depends_on = [acxd_context_variable.ok]
}

resource "acxd_application" "ok" {
  name     = "zzprobePreflightOKApp"
  flow_ids = [acxd_flow.ok.flow_id]
  settings = {
    language_code  = "en-US"
    language_codes = ["en-US"]
    default_flows  = { welcome = { flow_id = acxd_flow.ok.flow_id } }
  }
}

data "acxd_application_preflight" "ok" {
  application_id = acxd_application.ok.id
  depends_on     = [acxd_context_variable.ok]
}
`
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{{
			Config: cfg,
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue(addr, tfjsonpath.New("ok"), knownvalue.Bool(true)),
				statecheck.ExpectKnownValue(addr, tfjsonpath.New("error_count"), knownvalue.Int64Exact(0)),
				statecheck.ExpectKnownValue(addr, tfjsonpath.New("findings"), knownvalue.ListSizeExact(0)),
			},
		}},
	})
}

// The same flow, writing a context variable that IS declared above.
var zzPreflightDSFlow_declared = func() string {
	return replaceAll(zzPreflightDSFlow, "zzprobeDSNeverDeclared", "zzprobeDSDeclared")
}()

func replaceAll(s, old, new string) string { return strings.ReplaceAll(s, old, new) }

func regexpMustCompile(p string) *regexp.Regexp { return regexp.MustCompile(p) }
