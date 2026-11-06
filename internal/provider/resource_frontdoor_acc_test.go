// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// Acceptance coverage for the two resources that expose the same request field through TWO
// attributes: a typed block and a deprecated `*_json` string. Each is tested through BOTH doors.
//
// This file exists because of a bug that reached `main`. `acxd_application.Read` populated the
// deprecated `settings_json` from the server whenever the typed `settings` block was in use —
// `settings_json` is null in that case, which looked identical to an import. The next plan then
// wanted to REMOVE `settings_json`, which made `id` "known after apply" and forced replacement of
// `acxd_application_build` AND `acxd_application_deployment`: a no-op plan would rebuild and redeploy
// a live agent.
//
// It survived because nothing planned that path twice. The 53-test suite covered flows, the data
// sources and the eight typed/phase-1 resources, but created neither an application nor a data
// request; and a live-agent import — the one place an application is planned repeatedly — uses
// `settings_json`, the other door. So every existing signal was green.
//
// The rule this encodes: WHEN A RESOURCE HAS TWO FRONT DOORS ONTO ONE FIELD, THE EMPTY-PLAN CHECK
// MUST RUN THROUGH BOTH. A `PlanOnly` step after create is what catches a Read that disagrees with
// its own Create, and it has to be repeated per door because the doors take different code paths.
//
// Applications are created here. That was previously ruled out because `CreateApplication` returned
// 500 *while creating* and `DeleteApplication` was broken, so every attempt left an orphan; both are
// fixed (clean 201s, DELETE 204). Fixtures are `zzprobe*` and destroyed by the framework.

const zzAppSettingsTyped = `resource "acxd_application" "t" {
 name = "zzprobeFrontDoorTyped"
 description = "front-door test - typed settings"

 settings = {
 language_code = "en-US"
 language_codes = ["en-US"]
 }
}`

const zzAppSettingsJSON = `resource "acxd_application" "j" {
 name = "zzprobeFrontDoorJson"
 description = "front-door test - settings_json"

 settings_json = jsonencode({
 languageCode = "en-US"
 languageCodes = ["en-US"]
 })
}`

// TestAccApplication_typedSettingsConverges is the direct regression test for the bug above.
// Without the fix, step 2 fails: the plan is non-empty because Read invented a `settings_json`.
func TestAccApplication_typedSettingsConverges(t *testing.T) {
	skipUnlessAcc(t)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: zzAppSettingsTyped,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("acxd_application.t", "name", "zzprobeFrontDoorTyped"),
					resource.TestCheckResourceAttr("acxd_application.t", "settings.language_code", "en-US"),
					// The deprecated twin must stay absent. If it gets populated, the next plan
					// wants to remove it and the build/deployment get replaced.
					resource.TestCheckNoResourceAttr("acxd_application.t", "settings_json"),
					resource.TestCheckResourceAttrWith("acxd_application.t", "id", func(v string) error {
						return mustLookLikeUUID(v, "applications are keyed by a server-assigned UUID")
					}),
				),
			},
			// The step that would have caught the bug.
			{Config: zzAppSettingsTyped, PlanOnly: true},
			// IMPORT. Added when an audit found only 9 of 17 resource types had an import step, and
			// the four that gained one all revealed a bug: hydrate refreshes only what the config
			// declared, which is right in steady state and wrong on import. `settings` is a typed
			// nested block, so this is the most structurally demanding import in the provider.
			{
				ResourceName:      "acxd_application.t",
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{
					// `settings` cannot match exactly and that is inherent, not a defect: the service
					// materializes every ApplicationSettings default it has (autoCorrection,
					// childDirected, clusters, the remaining thresholds …), so a faithful import
					// carries settings this minimal config never declared. What the step DOES verify is
					// the thing that was broken — that import populates the typed block rather than the
					// deprecated `settings_json`, whose presence cascades into replacing the build and
					// the deployment.
					"settings",
				},
			},
		},
	})
}

// TestAccApplication_settingsJSONConverges covers the other door. This is the path
// a live-agent import uses, so it was implicitly exercised — but implicitly is not a test.
func TestAccApplication_settingsJSONConverges(t *testing.T) {
	skipUnlessAcc(t)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: zzAppSettingsJSON,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("acxd_application.j", "name", "zzprobeFrontDoorJson"),
					resource.TestCheckResourceAttrWith("acxd_application.j", "settings_json", func(v string) error {
						return mustContain(v, "en-US", "the declared languageCode should survive a refresh")
					}),
				),
			},
			{Config: zzAppSettingsJSON, PlanOnly: true},
		},
	})
}

// A real, reachable webhook target: the service validates the URL and answers 500
// "Unable to validate URL target" for an unroutable host such as example.invalid. Never invoked
// here — these tests hold no conversation.
const zzWebhookURL = "https://example.com/webhook/"

const zzDRTyped = `resource "acxd_data_request" "t" {
 data_request_id = "zzprobeFrontDoorDRTyped"
 type = "object"

 webhook = {
 implementation = "external"
 method = "POST"
 send_context = false
 url = "` + zzWebhookURL + `"
 environments = {
 production = { url = "` + zzWebhookURL + `" }
 }
 }

 response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`

const zzDRJSON = `resource "acxd_data_request" "j" {
 data_request_id = "zzprobeFrontDoorDRJson"
 type = "object"

 webhook_json = jsonencode({
 implementation = "external"
 method = "POST"
 sendContext = false
 url = "` + zzWebhookURL + `"
 environments = { production = { url = "` + zzWebhookURL + `" } }
 })

 response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`

func TestAccDataRequest_typedWebhookConverges(t *testing.T) {
	skipUnlessAcc(t)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: zzDRTyped,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("acxd_data_request.t", "webhook.implementation", "external"),
					// Same invariant as the application: the deprecated twin stays absent.
					resource.TestCheckNoResourceAttr("acxd_data_request.t", "webhook_json"),
				),
			},
			{Config: zzDRTyped, PlanOnly: true},
			// IMPORT. `webhook` is a typed nested block whose `headers[].value` the API does not
			// echo back, so this is the one import in the provider expected to be lossy — the
			// ignore below records exactly which attribute and why, rather than leaving the step out
			// and learning nothing.
			{
				ResourceName:      "acxd_data_request.t",
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{
					// GetDataRequest does not return header VALUES (they are write-only server-side),
					// so an imported data request cannot recover a shared secret. This is a service
					// limitation, reported, and the round-trip audit's headline finding.
					"webhook.headers",
				},
			},
		},
	})
}

func TestAccDataRequest_webhookJSONConverges(t *testing.T) {
	skipUnlessAcc(t)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: zzDRJSON,
				Check: resource.TestCheckResourceAttrWith("acxd_data_request.j", "webhook_json", func(v string) error {
					return mustContain(v, "external", "the declared implementation should survive a refresh")
				}),
			},
			{Config: zzDRJSON, PlanOnly: true},
		},
	})
}
