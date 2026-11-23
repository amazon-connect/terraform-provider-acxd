// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// Every other acceptance test creates an application with `language_codes = ["en-US"]`, which is
// exactly the value CreateApplication stores regardless of the request (measured 2026-11-23). So
// the whole suite passed while a multi-language application was silently created English-only.
// This test declares several languages, one of them from the November 2026 additions, and asks
// the SERVICE what it kept: the provider's own state would agree with the config either way.
const zzAppMultiLanguage = `resource "acxd_application" "ml" {
 name = "zzprobeMultiLanguage"
 description = "multi-language create test"

 settings = {
 language_code = "en-US"
 language_codes = ["en-US", "es-US", "af-ZA"]
 }
}`

func TestAccApplication_multiLanguageCreateTakes(t *testing.T) {
	skipUnlessAcc(t)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: zzAppMultiLanguage,
				Check:  testAccCheckServerLanguages("acxd_application.ml", "en-US", "es-US", "af-ZA"),
			},
			{Config: zzAppMultiLanguage, PlanOnly: true},
		},
	})
}

// testAccCheckServerLanguages reads the application back from the service, not from state.
func testAccCheckServerLanguages(addr string, want ...string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[addr]
		if !ok {
			return fmt.Errorf("%s is not in state", addr)
		}
		c, err := accClient()
		if err != nil {
			return err
		}
		server, err := applicationSettings(context.Background(), c, rs.Primary.ID)
		if err != nil {
			return fmt.Errorf("reading %s back from the service: %w", rs.Primary.ID, err)
		}
		declared := make([]any, len(want))
		for i, w := range want {
			declared[i] = w
		}
		if missing := missingLanguageCodes(map[string]any{"languageCodes": declared}, server); len(missing) > 0 {
			return fmt.Errorf("the service did not keep %v; it reports %v", missing, server["languageCodes"])
		}
		return nil
	}
}
