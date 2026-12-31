// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// A rule keeps its id when another is inserted before it, and only the new one is planned unknown. By
// position instead of name, the new rule would be planned with the old one's id.
func TestGuardrailRuleID_FollowsTheRuleName(t *testing.T) {
	requireTerraformBinary(t)
	fake := &fakeGuardrailRecord{}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	const addr = "acxd_guardrail.t"
	rule := func(n string) string {
		return fmt.Sprintf(`{ name = %q, detection = { method = "regex", pattern = "x" }, enforcement = { action = "flag" } }`, n)
	}
	cfg := func(rules string) string {
		return woProviderBlock(srv.URL) + fmt.Sprintf("\nresource \"acxd_guardrail\" \"t\" {\n  name    = \"zzprobeRuleID\"\n  trigger = \"input\"\n  rules   = [%s]\n}", rules)
	}
	id := func(i int) tfjsonpath.Path { return tfjsonpath.New("rules").AtSliceIndex(i).AtMapKey("id") }
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: cfg(rule("old")), Check: resource.TestCheckResourceAttr(addr, "rules.0.id", "id-of-old")},
			{
				Config: cfg(rule("new") + ", " + rule("old")),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectUnknownValue(addr, id(0)),
					plancheck.ExpectKnownValue(addr, id(1), knownvalue.StringExact("id-of-old")),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(addr, "rules.0.id", "id-of-new"),
					resource.TestCheckResourceAttr(addr, "rules.1.id", "id-of-old"),
				),
			},
		},
	})
}
