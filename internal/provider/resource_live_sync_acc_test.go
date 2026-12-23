// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// Live coverage for the live sync script family — the first resources in this provider written
// against a domain that was model-only when everything else was built.
//
// The whole lifecycle in one test on purpose: a build is meaningless without its script, and a
// deployment is refused unless its build carried language settings. Three separate tests would each
// have to stand the others up.

const zzLiveSyncStepA = "9f1c2d3e-4a5b-4c6d-8e9f-0a1b2c3d4e5f"
const zzLiveSyncStepB = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"

func zzLiveSyncConfig(desc, stepBody string) string {
	return fmt.Sprintf(`
resource "acxd_live_sync_script" "t" {
  name               = "zzprobe acc livesync"
  description        = %[1]q
  main_language_code = "en-US"
  language_codes     = ["en-US"]

  metadata = {
    path = "zzprobe/acc"
    tags = ["acceptance"]
  }

  steps = [
    {
      step_id = %[3]q
      name    = "greet"
      body    = %[2]q
      action  = "continue"
      # NO trigger block, deliberately (2026-09-13): any script step carrying a trigger builds
      # fine and then reaches deploymentStatus "failed" at deploy time, silently, from every
      # client — a service defect seen live in September 2026 (bisected across all event types and field
      # combinations; trigger-less scripts always deploy). With deployments now polling to a
      # terminal state, a trigger here would fail this test on the service's bug rather than on
      # ours. Re-add a trigger-bearing step when the service defect is fixed; until then the
      # trigger shape is covered by TestAccLiveSyncScript_triggerRoundTrip (script only, no deploy).
      variations = [
        { body = "variant body", percentage = 25 },
      ]
    },
    {
      step_id = %[4]q
      name    = "wrap up"
      body    = "Goodbye from the acceptance probe."
      action  = "end"
    },
  ]
}

resource "acxd_live_sync_script_build" "t" {
  live_sync_script_id = acxd_live_sync_script.t.id
  description         = "acceptance build"
  # Required in practice: without it the deployment below is refused.
  language_codes = ["en-US"]
  content_hash   = sha256(jsonencode(acxd_live_sync_script.t.steps))
}

resource "acxd_live_sync_script_deployment" "t" {
  live_sync_script_id = acxd_live_sync_script.t.id
  build_id            = acxd_live_sync_script_build.t.build_id
  # development, never production: this fixture is disposable.
  environment    = "development"
  language_codes = ["en-US"]
  # Sent as AnalyticsTagReference objects ({ label }) since 1.6.0; plain strings are what step tags
  # were refused for.
  analytics_tags = ["zzprobe"]
}
`, desc, stepBody, zzLiveSyncStepA, zzLiveSyncStepB)
}

// TestAccLiveSyncScript drives script → build → deployment, then an in-place update of each layer
// that supports one.
func TestAccLiveSyncScript(t *testing.T) {
	skipUnlessAcc(t)

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: zzLiveSyncConfig("acceptance probe", "Hello from the acceptance probe."),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue("acxd_live_sync_script.t",
						tfjsonpath.New("id"), knownvalue.NotNull()),
					// The credential must come back populated: a null api_key would mean the service
					// stopped issuing one, which changes what this resource is for.
					statecheck.ExpectKnownValue("acxd_live_sync_script.t",
						tfjsonpath.New("api_key"), knownvalue.NotNull()),
					// And it must be redacted in output rather than merely documented as sensitive.
					statecheck.ExpectSensitiveValue("acxd_live_sync_script.t", tfjsonpath.New("api_key")),
					// Builds poll to a terminal state; PENDING here would mean the poll returned early
					// and a deployment could reference an artifact that does not exist yet.
					statecheck.ExpectKnownValue("acxd_live_sync_script_build.t",
						tfjsonpath.New("status"), knownvalue.StringExact("BUILT")),
					statecheck.ExpectKnownValue("acxd_live_sync_script_deployment.t",
						tfjsonpath.New("id"), knownvalue.NotNull()),
					// Deployments now poll to terminal exactly like builds. Asserting only that an
					// id existed is how the trigger-deploy service defect went unnoticed here: the
					// apply returned at `scheduled` and the deployment failed after the test passed.
					statecheck.ExpectKnownValue("acxd_live_sync_script_deployment.t",
						tfjsonpath.New("status"), knownvalue.StringExact("deployed")),
				},
			},
			// An in-place update of the script: description and a step body. `steps` is not ForceNew
			// here — unlike acxd_flow.nodes_json, a live sync script accepts a full-body PATCH, which
			// is what the resource sends.
			{
				Config: zzLiveSyncConfig("acceptance probe, updated", "Updated body from the probe."),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue("acxd_live_sync_script.t",
						tfjsonpath.New("description"), knownvalue.StringExact("acceptance probe, updated")),
					// The key must survive an update. If it rotated, every browser embedding it would
					// break on a description change — worth an explicit assertion rather than trust.
					statecheck.ExpectKnownValue("acxd_live_sync_script.t",
						tfjsonpath.New("api_key"), knownvalue.NotNull()),
				},
			},
			// Import: id is the script uuid, and steps are hydrated from the server so the first plan
			// after an import is clean.
			{
				ResourceName:      "acxd_live_sync_script.t",
				ImportState:       true,
				ImportStateVerify: true,
				// api_key is returned by Get, so it imports fine, and the language attributes are
				// Optional+Computed so they hydrate too.
				//
				// `updated_at` is ignored because it is a server clock that moves for reasons outside
				// this resource: creating the build and the deployment below touches the parent script,
				// so the value captured when the script was applied is already stale by the time the
				// import step runs. Verifying it would fail on a timestamp nobody asked to change.
				//
				// `metadata` is ignored because the service does not return it on Get, so an imported
				// script cannot recover the path and tags a configuration set.
				ImportStateVerifyIgnore: []string{"metadata", "updated_at"},
			},
		},
	})
}

// TestAccLiveSyncScript_triggerRoundTrip pins the trigger shape on the SCRIPT alone — no build, no
// deployment — because deploying a trigger-bearing script currently fails server-side (see the
// comment in zzLiveSyncConfig). Creating and reading one works, and losing this coverage is how a
// wire-shape regression in triggers would otherwise go unnoticed until a customer authors one.
func TestAccLiveSyncScript_triggerRoundTrip(t *testing.T) {
	skipUnlessAcc(t)

	const addr = "acxd_live_sync_script.trig"
	cfg := fmt.Sprintf(`
resource "acxd_live_sync_script" "trig" {
  name = "zzprobe acc trigger roundtrip"
  steps = [{
    step_id = %[1]q
    name    = "triggered"
    body    = "fires on page load"
    action  = "continue"
    trigger = {
      event      = "pageLoad"
      once       = true
      query_json = jsonencode({ selector = "#zzprobe" })
      url_condition = {
        operator = "contains"
        value    = "/zzprobe"
      }
    }
  }]
}
`, zzLiveSyncStepA)

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: cfg,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(addr,
						tfjsonpath.New("steps").AtSliceIndex(0).AtMapKey("trigger").AtMapKey("event"),
						knownvalue.StringExact("pageLoad")),
					statecheck.ExpectKnownValue(addr,
						tfjsonpath.New("steps").AtSliceIndex(0).AtMapKey("trigger").AtMapKey("once"),
						knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(addr,
						tfjsonpath.New("steps").AtSliceIndex(0).AtMapKey("trigger").AtMapKey("url_condition").AtMapKey("operator"),
						knownvalue.StringExact("contains")),
				},
			},
		},
	})
}

// The api_key is the reason this resource needs care, so it gets its own check: created once, stable
// across a read and an update, and never absent.
//
// A rotating credential would have forced a different design — Computed attributes that change on
// refresh rewrite state every plan — so this pins the property the design rests on.
func TestAccLiveSyncScript_apiKeyIsStable(t *testing.T) {
	skipUnlessAcc(t)

	const addr = "acxd_live_sync_script.stable"
	cfg := func(desc string) string {
		return fmt.Sprintf(`
resource "acxd_live_sync_script" "stable" {
  name        = "zzprobe acc key stability"
  description = %[1]q
  steps = [{
    step_id = %[2]q
    body    = "step body"
  }]
}
`, desc, zzLiveSyncStepA)
	}

	var first string
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: cfg("before"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrWith(addr, "api_key", func(v string) error {
						if v == "" {
							return fmt.Errorf("api_key came back empty; the service should issue one on create")
						}
						first = v
						return nil
					}),
				),
			},
			{
				Config: cfg("after"),
				Check: resource.TestCheckResourceAttrWith(addr, "api_key", func(v string) error {
					if v != first {
						// Deliberately does not print either value.
						return fmt.Errorf("api_key CHANGED across an update. It is Computed on the " +
							"assumption of stability, so a rotating key would rewrite state on every " +
							"refresh and break every browser embedding it — the resource needs redesigning " +
							"if this fails")
					}
					return nil
				}),
			},
		},
	})
}
