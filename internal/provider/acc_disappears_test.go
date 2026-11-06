// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// The DISAPPEARS scenario, which HashiCorp's provider checklist asks for and this suite did not have.
//
// WHAT IT PROVES, and why the behaviour alone was not enough. Every Read in this provider calls
// `resp.State.RemoveResource(ctx)` on a 404 — that was audited and holds for all 17 resources. But
// "the code contains the right call" and "Terraform recovers when someone deletes a resource in the
// console" are different claims, and only the second one matters to an operator. This closes the gap
// between them: delete the object out of band, then require Terraform to notice and plan a recreate.
//
// THE FAILURE IT GUARDS AGAINST IS SILENT. If a Read errored instead of removing state, or refreshed
// stale values over a deleted object, `terraform plan` would report **No changes** for a resource that
// no longer exists. Nothing else in this suite would catch that: CheckDestroy only runs at the end,
// and it asserts the opposite direction.
//
// WHY IT USES ConfigStateChecks RATHER THAN THE LEGACY `Check` FIELD. The rest of this suite predates
// the modern API and uses `resource.ComposeAggregateTestCheckFunc`; HashiCorp's guidance is to prefer
// `ConfigStateChecks` for new tests, so new tests here use it. The existing ones are deliberately left
// alone — migrating 39 working assertions would be churn with no behavioural gain, and a mixed suite is
// honest about which convention arrived when. `Check` and `ConfigStateChecks` are never mixed in one
// step, which the framework forbids.

// acxdDisappearsCheck deletes a resource through the SDK, behind Terraform's back, so the next refresh
// has to cope with an object that is gone.
//
// Parameterised by collection and id attribute because this provider has seventeen resource types and a
// per-type helper would be seventeen near-copies — the duplication that let `analytics_tag` import
// return only its name. `idAttr` is needed because the id in state is not always called `id`
// (`slot_type_id`, `flow_id`, `document_id` …), and `deletePath` because the collections are not
// uniformly `/<collection>/<id>`.
type acxdDisappearsCheck struct {
	resourceAddress string
	idAttr          string
	deletePath      func(id string) string
}

func (c acxdDisappearsCheck) CheckState(ctx context.Context, req statecheck.CheckStateRequest, resp *statecheck.CheckStateResponse) {
	r, err := stateResourceAtAddress(req.State, c.resourceAddress)
	if err != nil {
		resp.Error = err
		return
	}
	id, ok := r.AttributeValues[c.idAttr].(string)
	if !ok || id == "" {
		resp.Error = fmt.Errorf("%s has no %s in state, so there is nothing to delete out of band",
			c.resourceAddress, c.idAttr)
		return
	}
	cl, err := accClient()
	if err != nil {
		resp.Error = fmt.Errorf("could not build a client to delete %s out of band: %w", id, err)
		return
	}
	res, err := cl.Do(ctx, "DELETE", c.deletePath(id), nil)
	// A 404 means it was already gone, which serves the test's purpose just as well.
	if err != nil && (res == nil || res.Status != 404) {
		resp.Error = fmt.Errorf("out-of-band DELETE of %s failed, so the disappears scenario was never "+
			"actually set up and a passing test would be meaningless: %w", id, err)
		return
	}
}

// stateResourceAtAddress finds one resource in a plan-time state snapshot.
func stateResourceAtAddress(state *tfjson.State, address string) (*tfjson.StateResource, error) {
	if state == nil || state.Values == nil || state.Values.RootModule == nil {
		return nil, fmt.Errorf("no state available")
	}
	for _, r := range state.Values.RootModule.Resources {
		if r.Address == address {
			return r, nil
		}
	}
	return nil, fmt.Errorf("not found in state: %s", address)
}

// TestAccContextVariable_disappears is the canonical form of the scenario.
//
// `acxd_context_variable` is the subject on purpose: it is name-keyed, has no children, no build or
// deployment attached, and costs one API call to make — so the test proves the recovery path without
// dragging an application and a knowledge base along with it. The same check works for any resource by
// passing a different collection.
//
// `ExpectNonEmptyPlan: true` is the assertion. Without it the framework fails the step for the diff it
// is supposed to produce; with it, an EMPTY plan fails the test — which is exactly the bug being
// guarded against, because an empty plan means Terraform did not notice the deletion.
func TestAccContextVariable_disappears(t *testing.T) {
	skipUnlessAcc(t)

	const name = "zzprobeAccDisappears"
	// Same shape as TestAccTypedContextVariable: `type` is server-assigned, so the config
	// declares the schema and lets the service decide the type.
	cfg := `resource "acxd_context_variable" "gone" {
  name        = "` + name + `"
  schema_json = jsonencode({ type = "string" })
}`
	resource.Test(t, resource.TestCase{
		// testAccPreCheck already refuses to mutate an unrecognised (assumed-production)
		// target, so there is no separate guard call here.
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		// No CheckDestroy: the object is deleted mid-test by design, so asserting it is gone
		// afterwards would pass for the wrong reason.
		Steps: []resource.TestStep{{
			Config: cfg,
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue("acxd_context_variable.gone",
					tfjsonpath.New("name"), knownvalue.StringExact(name)),
				statecheck.ExpectKnownValue("acxd_context_variable.gone",
					tfjsonpath.New("id"), knownvalue.NotNull()),
				// Deleted LAST: the checks above must observe the created object, and this one
				// then removes it so the post-apply refresh finds nothing.
				acxdDisappearsCheck{
					resourceAddress: "acxd_context_variable.gone",
					idAttr:          "name",
					deletePath:      func(id string) string { return "/sdk/context-variables/" + id },
				},
			},
			// The whole point: after the object vanishes, the refresh must produce a plan to
			// recreate it. An empty plan here is the silent failure this test exists to catch.
			ExpectNonEmptyPlan: true,
		}},
	})
}
