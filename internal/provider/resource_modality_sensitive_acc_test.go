// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// Live coverage for the acxd_modality `is_sensitive` fix: marked sensitive outside Terraform, the
// value must show on refresh and survive an unrelated edit, whose PATCH replaces the whole schema.
func TestAccModalitySensitive_unrelatedEditKeepsIt(t *testing.T) {
	skipUnlessAcc(t)
	const id = "zzprobeAccModSens"
	const addr = "acxd_modality.t"
	cfg := func(desc, extra string) string {
		return fmt.Sprintf(`resource "acxd_modality" "t" {
  modality_id = %q
  type        = "string"
  description = %q
  %s
}`, id, desc, extra)
	}
	want := func(v bool) resource.TestCheckFunc {
		return func(*terraform.State) error {
			c, err := accClient()
			if err != nil {
				return err
			}
			res, err := c.Do(t.Context(), "GET", "/sdk/modalities/"+id, nil)
			if err != nil {
				return err
			}
			sch, _ := res.Body["schema"].(map[string]any)
			if sch["isSensitive"] != v {
				return fmt.Errorf("service isSensitive = %v, want %v", sch["isSensitive"], v)
			}
			return nil
		}
	}
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{Config: cfg("first", ""), Check: resource.TestCheckResourceAttr(addr, "is_sensitive", "false")},
			{
				PreConfig: func() {
					c, err := accClient()
					if err != nil {
						t.Fatal(err)
					}
					if _, err := c.Do(t.Context(), "PATCH", "/sdk/modalities/"+id, map[string]any{
						"schema": map[string]any{"type": "string", "description": "first", "isSensitive": true},
					}); err != nil {
						t.Fatalf("out-of-band PATCH failed, so the scenario was never set up: %v", err)
					}
				},
				RefreshState: true,
				Check:        resource.TestCheckResourceAttr(addr, "is_sensitive", "true"),
			},
			{Config: cfg("second", ""), Check: resource.ComposeAggregateTestCheckFunc(
				want(true), resource.TestCheckResourceAttr(addr, "is_sensitive", "true"))},
			{Config: cfg("second", ""), PlanOnly: true},
			{ResourceName: addr, ImportState: true, ImportStateVerify: true},
			{Config: cfg("second", "is_sensitive = false"), Check: want(false)},
		},
	})
}
