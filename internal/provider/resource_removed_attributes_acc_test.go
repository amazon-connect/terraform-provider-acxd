// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// TestAccRemovedAttributes is the live twin of TestRemovedAttributes_EndToEnd: the same configurations
// and checks, against the service whose clearing rules the fake copies. A failure here with a green twin
// means the service changed which fields it clears.
func TestAccRemovedAttributes(t *testing.T) {
	skipUnlessAcc(t)
	accThrowawayWorkspace(t, "removed")
	get := func(p string) map[string]any { return liveGet(t, p) }
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps:                    removedAttributesSteps(func(c string) string { return c }, get),
	})
}
