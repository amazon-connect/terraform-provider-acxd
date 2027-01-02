// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// TestAccParallelWrites is the live twin of TestParallelWrites_EndToEnd. Overlap is a matter of
// timing, so a pass does not prove the collisions happened; the client's debug log shows each retry.
func TestAccParallelWrites(t *testing.T) {
	skipUnlessAcc(t)
	accThrowawayWorkspace(t, "parallel")
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps:                    parallelWritesSteps(func(c string) string { return c }),
	})
}
