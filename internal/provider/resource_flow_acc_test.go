// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// Acceptance test for acxd_flow — the resource with the most encoded gotchas.
//
// This is the test that mechanically catches the bug class we hit by hand on
// /15. Each step maps to a real defect that shipped:
//
//	Step 1 (create) — NormalizeNodes / UUID node-id remap / messages+metadata
//
// injection; a failed create leaving an empty shell.
//
//	Step 2 (ImportStateVerify) — import must produce state byte-identical to the created
//
// resource. Catches the "Read hydrates nothing" bug that made
// the first post-import plan want to REPLACE all 10 live flows.
//
//	Step 3 (empty plan) — the resource must converge. Catches the bare-Computed-`id`
//
// phantom diff that never settled until UseStateForUnknown.
//
//	Step 4 (semantic no-op) — reordering keys inside nodes_json must NOT force a replace.
//
// This is jsonSemanticEquality; without it, formatting alone
// destroyed and recreated live flows.
//
//	Step 5 (description update)— a metadata-only change must be in-place, not a replace, and
//
// must not error. Catches flow.Update's unconditional
// "Unexpected in-place flow update" hard failure.
//
//	CheckDestroy — the flow is gone from the SERVICE after the destroy, not
//
// merely from state (acc_destroy_test.go).
//
// Run with:
//
//	TF_ACC=1 ACXD_SDK_API_TOKEN=… ACXD_WORKSPACE_ID=… go test ./internal/provider/ -run TestAccFlow -v
func TestAccFlow_lifecycle(t *testing.T) {
	skipUnlessAcc(t)
	testAccPreCheck(t)

	const flowID = "zzprobeAccFlow" // alpha-only: flowId must be 3–64 alpha chars
	resourceName := "acxd_flow.test"

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			// 1. create
			{
				Config: testAccFlowConfig(flowID, "acc probe", nodesJSONA),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(resourceName, "flow_id", flowID),
					resource.TestCheckResourceAttr(resourceName, "id", flowID),
					resource.TestCheckResourceAttr(resourceName, "description", "acc probe"),
					resource.TestCheckResourceAttr(resourceName, "untrained", "true"),
					resource.TestCheckResourceAttr(resourceName, "main_language_code", "en-US"),
					resource.TestCheckResourceAttrSet(resourceName, "nodes_json"),
				),
			},
			// 2. import must round-trip into equivalent state.
			//
			// `nodes_json` is excluded from the byte-comparison because the SDK
			// legitimately returns a different SERIALIZATION of the same graph, and
			// ImportStateVerify compares raw attribute strings:
			// - key order differs (the SDK re-serializes alphabetically), and
			// - the SDK STRIPS NULLS: `metadata.name: null` and
			// `childNodes[].name: null` are sent but never stored, so they cannot
			// come back. (`skipTranslation: false` IS preserved — verified against
			// the live API, so this is null-stripping, not general data loss.)
			// Equivalence is instead enforced where it actually matters: step 3 asserts
			// the very next plan is EMPTY, which is only true if jsonSemanticEquality
			// considers the imported graph equal to the configured one. That is the
			// real contract; byte-identity is not.
			{
				ResourceName:            resourceName,
				ImportState:             true,
				ImportStateId:           flowID,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"nodes_json"},
			},
			// 3. re-applying the same config must be a no-op (convergence)
			{
				Config:   testAccFlowConfig(flowID, "acc probe", nodesJSONA),
				PlanOnly: true, // fails the test if a non-empty plan is produced
			},
			// 4. semantically identical nodes_json with different key ORDER must not replace
			{
				Config:   testAccFlowConfig(flowID, "acc probe", nodesJSONAReordered),
				PlanOnly: true,
			},
			// 5. a description change is in-place, never a replace
			{
				Config: testAccFlowConfig(flowID, "acc probe edited", nodesJSONA),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(resourceName, "description", "acc probe edited"),
					resource.TestCheckResourceAttr(resourceName, "flow_id", flowID), // same resource, not recreated
				),
			},
		},
	})
}

func testAccFlowConfig(flowID, desc, nodes string) string {
	return fmt.Sprintf(`
# No provider block: the suite configures the provider from the environment
# (ACXD_REGION / ACXD_SDK_URL, ACXD_SDK_API_TOKEN, ACXD_WORKSPACE_ID), so a block
# here would pin the target and diverge from every other fixture. A hardcoded one
# is how this file survived the stage->region change with a dead attribute in it.

resource "acxd_flow" "test" {
  flow_id            = %q
  description        = %q
  untrained          = true
  main_language_code = "en-US"
  nodes_json         = <<-EOT
%s
EOT
}
`, flowID, desc, nodes)
}

// Two byte-different but semantically identical node maps (key order differs), used to
// prove jsonSemanticEquality suppresses the diff instead of forcing a replace.
const nodesJSONA = `{"11111111-1111-4111-8111-111111111111":{"nodeId":"11111111-1111-4111-8111-111111111111","type":"start","messages":[],"modalities":{},"metadata":{"stateModifications":[],"name":null},"canvasMetadata":{"x":0,"y":0,"width":240,"height":100,"isMinimized":false},"childNodes":[{"name":null,"conditions":[],"nodeId":"22222222-2222-4222-8222-222222222222"}]},"22222222-2222-4222-8222-222222222222":{"nodeId":"22222222-2222-4222-8222-222222222222","type":"basic","messages":[{"messageId":"33333333-3333-4333-8333-333333333333","type":"text","body":"Acceptance probe.","skipTranslation":false,"metadata":{"alternatePhrasings":[]}}],"modalities":{},"metadata":{"stateModifications":[],"name":null},"canvasMetadata":{"x":300,"y":0,"width":240,"height":100,"isMinimized":false},"childNodes":[]}}`

const nodesJSONAReordered = `{"22222222-2222-4222-8222-222222222222":{"type":"basic","nodeId":"22222222-2222-4222-8222-222222222222","childNodes":[],"modalities":{},"canvasMetadata":{"height":100,"width":240,"x":300,"y":0,"isMinimized":false},"metadata":{"name":null,"stateModifications":[]},"messages":[{"body":"Acceptance probe.","messageId":"33333333-3333-4333-8333-333333333333","metadata":{"alternatePhrasings":[]},"skipTranslation":false,"type":"text"}]},"11111111-1111-4111-8111-111111111111":{"childNodes":[{"nodeId":"22222222-2222-4222-8222-222222222222","conditions":[],"name":null}],"type":"start","nodeId":"11111111-1111-4111-8111-111111111111","canvasMetadata":{"isMinimized":false,"height":100,"width":240,"y":0,"x":0},"metadata":{"name":null,"stateModifications":[]},"modalities":{},"messages":[]}}`

// TestAccFlow_retrainThenBuild is the test that settles whether `untrained` may be PATCHed.
//
// A live probe showed `PATCH /sdk/flows/{id}` with only scalars returns 200, the values read
// back, and the node tree survives — which is why Update now sends `untrained`. What the probe
// did NOT show is whether an application containing that flow still BUILDS afterwards, and
// `untrained` is precisely the flag that drives the Lex NLU training step. This repo has also
// watched a flow PATCH break a build before (with nodes in the body). So the risk was that the
// fix replaced a silent no-op with a broken agent, which is strictly worse.
//
// Step 1 builds a trained-skipped flow. Step 2 flips `untrained` to false, which is an in-place
// PATCH, and rebuilds via a new content_hash. acxd_application_build.Create polls to a terminal
// status and errors on anything but BUILT, so a corrupted conversation tree fails the apply
// rather than passing quietly.
//
// This is also the only acceptance coverage of build anywhere in the suite.
func TestAccFlow_retrainThenBuild(t *testing.T) {
	skipUnlessAcc(t)
	cfg := func(untrained bool) string {
		return fmt.Sprintf(`
resource "acxd_flow" "r" {
  flow_id     = "zzprobeRetrainFlow"
  description = "retrain-then-build probe"
  untrained   = %t

  nodes_json = jsonencode({
    "%s" = {
      nodeId     = "%s"
      type       = "start"
      childNodes = [{ nodeId = "%s", conditions = [] }]
    }
    "%s" = {
      nodeId     = "%s"
      type       = "basic"
      childNodes = [{ conditions = [] }]
      messages = [{
        messageId = "%s"
        type      = "text"
        body      = "Hello from the retrain probe."
      }]
    }
  })
}

resource "acxd_application" "r" {
  name        = "zzprobeRetrainApp"
  description = "retrain-then-build probe"
  flow_ids    = [acxd_flow.r.flow_id]

  settings = {
    language_code  = "en-US"
    language_codes = ["en-US"]
    default_flows = {
      welcome = { flow_id = acxd_flow.r.flow_id }
    }
  }
}

resource "acxd_application_build" "r" {
  application_id = acxd_application.r.id
  version        = "v0.0.1"
  # Includes untrained, so flipping it forces a NEW build rather than reusing the old one.
  content_hash = sha256(jsonencode({
    nodes     = acxd_flow.r.nodes_json
    untrained = acxd_flow.r.untrained
  }))
  timeouts = { create = "20m" }
}
`, untrained, "9192d810-38a7-49a8-8c56-b8588b5a6337", "9192d810-38a7-49a8-8c56-b8588b5a6337", "1d96ab0c-1210-473a-bf15-a40dff650996", "1d96ab0c-1210-473a-bf15-a40dff650996", "1d96ab0c-1210-473a-bf15-a40dff650996", "6cb409cc-8135-433d-9161-ca690162236d")
	}
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: cfg(true),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("acxd_flow.r", "untrained", "true"),
					resource.TestCheckResourceAttr("acxd_application_build.r", "status", "BUILT"),
				),
			},
			// The question. `untrained` changes in place (PATCH), and the build must still succeed.
			{
				Config: cfg(false),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("acxd_flow.r", "untrained", "false"),
					resource.TestCheckResourceAttr("acxd_application_build.r", "status", "BUILT"),
				),
			},
			{Config: cfg(false), PlanOnly: true},
			// IMPORT the build, completing import coverage for every resource type that can be
			// exercised standalone. A build is unusual: it is immutable, has no Delete operation,
			// and its only meaningful input is a Terraform-side hash.
			{
				ResourceName: "acxd_application_build.r",
				ImportState:  true,
				// COMPOSITE IMPORT ID. A buildId is only addressable within its application, so the
				// resource requires "applicationId/buildId" — and says so in a clear error rather than
				// failing obscurely, which is how this step was written correctly on the second try.
				ImportStateIdFunc: func(st *terraform.State) (string, error) {
					r, ok := st.RootModule().Resources["acxd_application_build.r"]
					if !ok {
						return "", fmt.Errorf("acxd_application_build.r not in state")
					}
					return r.Primary.Attributes["application_id"] + "/" + r.Primary.Attributes["build_id"], nil
				},
				ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{
					// content_hash is a TERRAFORM-SIDE trigger the service never stores, so there is
					// nothing to recover — it imports as null by design. Ignoring it here is not
					// papering over a gap: recovering it is impossible, and inventing a value would
					// make the next plan replace a build that is perfectly current.
					"content_hash",
					// Optional per-operation timeouts are configuration, not server state.
					"timeouts",
				},
			},
		},
	})
}
