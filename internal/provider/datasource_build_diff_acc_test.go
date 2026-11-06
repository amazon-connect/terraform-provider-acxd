// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// Live coverage for data.acxd_application_build_diff.
//
// Read-only: it compares builds that already exist and creates, modifies and deletes nothing.
//
// Run with: TF_ACC=1 ACXD_SDK_API_TOKEN=… ACXD_WORKSPACE_ID=… go test ./internal/provider/ -run TestAccDataSourceBuildDiff

// accFixtureTwoBuilds finds an application in the workspace with at least two builds, and returns
// the application id plus its two most recent build ids (newest first).
//
// SKIPS when no application has two builds, because a diff needs two and a workspace that cannot
// supply them is not a provider defect. A LIST that errors still fails, on the same reasoning as
// accFixture: that is a real read failure and skipping it would hide what the test is for.
func accFixtureTwoBuilds(t *testing.T) (appID, newer, older string) {
	t.Helper()
	if a, n, o := os.Getenv("ACXD_ACC_APP_ID"), os.Getenv("ACXD_ACC_BUILD_ID"),
		os.Getenv("ACXD_ACC_PREV_BUILD_ID"); a != "" && n != "" && o != "" {
		return a, n, o
	}
	c, err := accClient()
	if err != nil {
		t.Fatalf("could not build a client to discover a build fixture: %v", err)
	}
	ctx := context.Background()
	apps, err := dsListAll(ctx, c, "/sdk/applications")
	if err != nil {
		t.Fatalf("listing applications to discover a fixture failed, which is itself a read defect: %v", err)
	}
	for _, a := range apps {
		id := firstString(a, "applicationId", "id")
		if id == "" {
			continue
		}
		builds, err := dsListAll(ctx, c, "/sdk/applications/"+id+"/builds")
		if err != nil {
			t.Fatalf("listing builds for application %s failed, which is itself a read defect: %v", id, err)
		}
		if len(builds) < 2 {
			continue
		}
		// The listing is newest-first, verified live. Order only decides which way the diff reads,
		// and the assertions below hold either way.
		return id, firstString(builds[0], "buildId", "id"), firstString(builds[1], "buildId", "id")
	}
	t.Skip("no application in this workspace has two builds, so there is nothing to diff; set " +
		"ACXD_ACC_APP_ID, ACXD_ACC_BUILD_ID and ACXD_ACC_PREV_BUILD_ID to pin a comparison")
	return "", "", ""
}

func TestAccDataSourceBuildDiff(t *testing.T) {
	skipUnlessAcc(t)
	appID, newer, older := accFixtureTwoBuilds(t)
	const addr = "data.acxd_application_build_diff.t"

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				// TWO DIFFERENT BUILDS. Deliberately does NOT assert has_changes = true: two
				// consecutive builds of an untouched application are identical, so that assertion
				// would fail for a reason that has nothing to do with the provider. What must hold
				// regardless of the fixture is that the read is POPULATED and self-consistent — an
				// empty diff_json reads as success otherwise.
				Config: fmt.Sprintf(`
data "acxd_application_build_diff" "t" {
  application_id    = %[1]q
  build_id          = %[2]q
  previous_build_id = %[3]q
}
`, appID, newer, older),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(addr, "id", older+".."+newer),
					resource.TestCheckResourceAttrWith(addr, "diff_json", func(v string) error {
						return mustContain(v, `"application"`,
							"a build diff must return the application change set; an empty diff_json reads as success")
					}),
					// The convenience attributes must agree with each other. Flow ids present while
					// has_changes is false would be a gate that reports "nothing to review" over a
					// list of changed flows — the one inconsistency that matters here.
					checkDiffSelfConsistent(addr),
				),
			},
			{
				// A BUILD AGAINST ITSELF. The one case with a knowable answer, and the one the gate
				// depends on: no change means no promotion. Verified live to return every change
				// list empty, so has_changes = false comes from the service rather than from us.
				Config: fmt.Sprintf(`
data "acxd_application_build_diff" "t" {
  application_id    = %[1]q
  build_id          = %[2]q
  previous_build_id = %[2]q
}
`, appID, newer),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(addr, "has_changes", "false"),
					resource.TestCheckResourceAttr(addr, "changed_flow_ids.#", "0"),
					// Still a real response, not a failure swallowed into emptiness.
					resource.TestCheckResourceAttrWith(addr, "diff_json", func(v string) error {
						return mustContain(v, `"application"`,
							"an unchanged comparison must still return a change set envelope")
					}),
				),
			},
		},
	})
}

// checkDiffSelfConsistent asserts that changed_flow_ids and has_changes cannot contradict each other.
func checkDiffSelfConsistent(addr string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[addr]
		if !ok {
			return fmt.Errorf("%s not found in state", addr)
		}
		n, err := strconv.Atoi(rs.Primary.Attributes["changed_flow_ids.#"])
		if err != nil {
			return fmt.Errorf("changed_flow_ids is not a list in state: %v", err)
		}
		changed := rs.Primary.Attributes["has_changes"] == "true"
		if n > 0 && !changed {
			return fmt.Errorf("has_changes is false while changed_flow_ids reports %d changed flow(s) — "+
				"a promotion gate would say \"nothing to review\" over a list of changes", n)
		}
		return nil
	}
}
