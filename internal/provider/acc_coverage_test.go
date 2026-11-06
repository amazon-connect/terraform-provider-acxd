// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// Acceptance coverage for the three resource types that had none, closing part of a gap found by
// auditing against HashiCorp's provider checklist.
//
// WHY THESE THREE AND NOT ALL SIX. The audit found six uncovered types; these are the three that can be
// created standalone, cheaply, and destroyed cleanly. The other three are recorded here rather than
// silently skipped, because "no test" and "no test for a stated reason" are different things:
//
// - `acxd_workspace` — DELIBERATE. The collection holds colleagues' tenancies and the sweeper is
// barred from it entirely (accProbes, nameKeys: nil). A test that created and destroyed workspaces
// in a shared instance would be one bad name-match away from deleting somebody's work. Its CRUD is
// exercised by hand against a live workspace instead, and by a single-apply deployment of the full agent.
// - `acxd_knowledge_base_article` — needs a parent knowledge base, whose creation is asynchronous
// (`creation_status`) and whose delete is async-but-400. Worth having; it is a fixture problem, not
// a coverage decision.
// - `acxd_application_deployment` — needs an application AND a build, and the service caps
// deployments at two per application. A test that leaks one leaves the next run unable to deploy,
// which is a worse failure than no test.
//
// EACH TEST COVERS CREATE → UPDATE → IMPORT in one function, per the guidance that an update test is a
// superset of a basic one. The framework's own lifecycle does the rest: every step plans, applies,
// refreshes and re-plans, and a non-empty final plan fails the step — so "applies cleanly and does not
// drift" needs no assertion.
//
// `resource.Test`, NOT `ParallelTest`, AND THAT IS DELIBERATE. HashiCorp's default is ParallelTest; the
// exception it names is tests that share state or cannot run concurrently, and these do both:
//
// 1. Every test runs against ONE shared workspace, alongside colleagues' resources.
// 2. The service enforces a CREATE RATE LIMIT that this provider already has to serialise around
// (`serializedCreate` in create_rate_limit.go). Running the suite in parallel would multiply the
// retries it exists to avoid.
//
// That rationale was previously nowhere in the tree, so the choice looked like an oversight.

// accWorkspaceID is the workspace the suite runs against, for configs that must name it explicitly.
//
// Read from the environment rather than hardcoded: the suite already requires ACXD_WORKSPACE_ID (see
// testAccPreCheck), and a literal here would bind the tests to one account. Honours the pre-rename
// spelling for the same reason the provider does.
func accWorkspaceID() string {
	v, _ := lookupEnvWithLegacy("ACXD_WORKSPACE_ID")
	if v == "" {
		v = os.Getenv("ACXD_WORKSPACE_ID")
	}
	return v
}

// TestAccRole covers acxd_role: create, update, import.
//
// Roles are TEAM-level, so this reads and writes the same collection every workspace sees — which is
// exactly why the fixture name is `zzprobe`-prefixed and the sweeper recognises it.
func TestAccRole(t *testing.T) {
	skipUnlessAcc(t)
	const name = "zzprobe Acc Role"
	const addr = "acxd_role.t"

	// Underscores are rejected by the service's own pattern and the spaces above are legal — the
	// name is chosen to exercise that rather than to look tidy.
	basic := `resource "acxd_role" "t" {
 name = "` + name + `"
 type = "studio"
 description = "acceptance probe"
}`
	// One allow and one deny, so the update exercises both `effect` values.
	updated := `resource "acxd_role" "t" {
 name = "` + name + `"
 type = "studio"
 description = "acceptance probe, updated"
 permissions = [
 { permission_id = "ds:ViewAnalytics", effect = "allow" },
 { permission_id = "ds:DeleteFlow", effect = "deny" },
 ]
}`
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{{
			Config: basic,
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue(addr, tfjsonpath.New("name"), knownvalue.StringExact(name)),
				// Server-assigned: the whole reason data.acxd_role exists.
				statecheck.ExpectKnownValue(addr, tfjsonpath.New("id"), knownvalue.NotNull()),
			},
		}, {
			Config: updated,
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue(addr, tfjsonpath.New("description"),
					knownvalue.StringExact("acceptance probe, updated")),
				statecheck.ExpectKnownValue(addr, tfjsonpath.New("permissions"),
					knownvalue.ListSizeExact(2)),
			},
		}, {
			ResourceName:      addr,
			ImportState:       true,
			ImportStateVerify: true,
		}, {
			// Removing `permissions` revokes the grants at the service, not only in state. The update
			// used to omit the field, so both grants stayed in force while state reported none.
			Config: basic,
			Check: func(s *terraform.State) error {
				rs, ok := s.RootModule().Resources[addr]
				if !ok {
					return fmt.Errorf("%s not found in state", addr)
				}
				c, err := accClient()
				if err != nil {
					return err
				}
				res, err := c.Do(context.Background(), "GET", "/sdk/roles/"+rs.Primary.ID, nil)
				if err != nil {
					return fmt.Errorf("reading the role back: %w", err)
				}
				if held, _ := res.Body["permissions"].([]any); len(held) != 0 {
					return fmt.Errorf("the role still holds %d grant(s) after `permissions` was removed: %v",
						len(held), held)
				}
				return nil
			},
		}},
	})
}

// TestAccProgrammaticUser covers acxd_programmatic_user, including the union that makes it interesting.
//
// `role_config` is a Smithy union — exactly one of `account_role` or `workspace_roles`. The update step
// switches VARIANT, from account-wide to workspace-scoped, which is the transition most likely to leave
// stale state behind: the abandoned variant must end up null, not retain its old value.
func TestAccProgrammaticUser(t *testing.T) {
	skipUnlessAcc(t)
	const name = "zzprobeAccMachineIdentity"
	const addr = "acxd_programmatic_user.t"

	accountWide := `resource "acxd_programmatic_user" "t" {
 name = "` + name + `"
 account_role = "administrator"
}`
	// The least-privilege form, and the reason data.acxd_role and this resource were built together:
	// role_id takes a real dependency edge, so Terraform must create the role first.
	scoped := `resource "acxd_role" "for_user" {
 name = "zzprobe Acc User Role"
 type = "studio"
}

resource "acxd_programmatic_user" "t" {
 name = "` + name + `"
 workspace_roles = [{
 workspace_id = "` + accWorkspaceID() + `"
 role_id = acxd_role.for_user.id
 }]
}`
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{{
			Config: accountWide,
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue(addr, tfjsonpath.New("account_role"),
					knownvalue.StringExact("administrator")),
				// The other variant must be null, not empty — a union with both set is invalid.
				statecheck.ExpectKnownValue(addr, tfjsonpath.New("workspace_roles"), knownvalue.Null()),
				statecheck.ExpectKnownValue(addr, tfjsonpath.New("team_id"), knownvalue.NotNull()),
			},
		}, {
			Config: scoped,
			ConfigStateChecks: []statecheck.StateCheck{
				// Switching variant must CLEAR the old one. If account_role survived here, the
				// identity would appear to hold account-wide access it no longer has.
				statecheck.ExpectKnownValue(addr, tfjsonpath.New("account_role"), knownvalue.Null()),
				statecheck.ExpectKnownValue(addr, tfjsonpath.New("workspace_roles"),
					knownvalue.ListSizeExact(1)),
			},
		}, {
			ResourceName:      addr,
			ImportState:       true,
			ImportStateVerify: true,
		}},
	})
}

// TestAccSlotType covers acxd_slot_type, whose `values` list is the part worth testing.
//
// `values` carries `listRequiresReplace`, so adding one REPLACES the slot type rather than updating it.
// The second step exercises that path deliberately: a replace that failed to destroy the old record
// would leave two slot types with the same id, and CheckDestroy would not notice because one of them is
// legitimately present.
func TestAccSlotType(t *testing.T) {
	skipUnlessAcc(t)
	const id = "zzprobeAccSlotType"
	const addr = "acxd_slot_type.t"

	one := `resource "acxd_slot_type" "t" {
 slot_type_id = "` + id + `"
 description = "acceptance probe"
 values = [
 { value = "alpha" },
 ]
}`
	two := `resource "acxd_slot_type" "t" {
 slot_type_id = "` + id + `"
 description = "acceptance probe"
 values = [
 { value = "alpha" },
 { value = "beta", synonyms = ["b"] },
 ]
}`
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{{
			Config: one,
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue(addr, tfjsonpath.New("slot_type_id"), knownvalue.StringExact(id)),
				statecheck.ExpectKnownValue(addr, tfjsonpath.New("values"), knownvalue.ListSizeExact(1)),
			},
		}, {
			// Forces replacement via listRequiresReplace on `values`.
			Config: two,
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue(addr, tfjsonpath.New("values"), knownvalue.ListSizeExact(2)),
			},
		}, {
			ResourceName:      addr,
			ImportState:       true,
			ImportStateVerify: true,
		}},
	})
}
