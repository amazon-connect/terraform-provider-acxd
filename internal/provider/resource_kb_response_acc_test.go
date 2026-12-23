// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// TestAccKnowledgeBase_response checks the response settings against the service: sent on create,
// changed in place without the service resetting the fields left out, and a console edit kept.
func TestAccKnowledgeBase_response(t *testing.T) {
	skipUnlessAcc(t)
	const addr = "acxd_knowledge_base.t"
	cfg := func(response string) string {
		return fmt.Sprintf(`resource "acxd_knowledge_base" "t" {
  name               = "zzprobe acc kb response"
  type               = "articles"
  main_language_code = "en-US"
  language_codes     = ["en-US"]
  %s
}`, response)
	}
	var id string
	live := func(want map[string]any) resource.TestCheckFunc {
		return func(s *terraform.State) error {
			id = s.RootModule().Resources[addr].Primary.ID
			r, _ := liveGet(t, "/sdk/knowledge-bases/"+id)["response"].(map[string]any)
			for k, w := range want {
				if !reflect.DeepEqual(r[k], w) {
					return fmt.Errorf("response.%s = %#v, want %#v (response %#v)", k, r[k], w, r)
				}
			}
			return nil
		}
	}
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: cfg(`response = { k = 12, min_confidence_score = 40, summarize = true }`),
				Check:  live(map[string]any{"k": float64(12), "minConfidenceScore": float64(40), "summarize": true}),
			},
			{Config: cfg(`response = { k = 12, min_confidence_score = 40, summarize = true }`), PlanOnly: true},
			{
				// k alone changes. A PATCH of k alone makes the service reset minConfidenceScore to 10,
				// so the provider sends the fields it knows and 40 must survive.
				Config: cfg(`response = { k = 5, min_confidence_score = 40, summarize = true }`),
				Check:  live(map[string]any{"k": float64(5), "minConfidenceScore": float64(40), "summarize": true}),
			},
			{
				// Set in the console and omitted here: kept, with no diff.
				PreConfig: func() {
					livePatch(t, "/sdk/knowledge-bases/"+id, map[string]any{"response": map[string]any{
						"k": 5, "minConfidenceScore": 40, "summarize": true, "temperature": 0.3}})
				},
				Config: cfg(`response = { k = 5, min_confidence_score = 40, summarize = true }`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(addr, "response.temperature", "0.3"),
					live(map[string]any{"temperature": 0.3}),
				),
			},
			{Config: cfg(`response = { k = 5, min_confidence_score = 40, summarize = true }`), PlanOnly: true},
			{
				// Removed from the configuration: the settings are kept, as the API cannot clear them.
				Config: cfg(""),
				Check:  live(map[string]any{"k": float64(5), "minConfidenceScore": float64(40)}),
			},
			{ResourceName: addr, ImportState: true, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"timeouts"}},
		},
	})
}
