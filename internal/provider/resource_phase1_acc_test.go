// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"

	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// Acceptance tests for the three resources added in Phase 1 that had never made a live API
// call: evaluation and kb_document. Their request bodies were derived from the
// Smithy model rather than from a live call; these tests remove the guess.
//
// All fixtures are named zzprobe* and are destroyed by the test.
//
// The evaluation test was removed rather than skipped: evaluations are not part of the SDK and the
// routes answer 403, so the resource is gone from the

func TestAccKBDocument(t *testing.T) {
	skipUnlessAcc(t)
	// The only test that creates a "documents" knowledge base, which the service keeps counting against
	// its workspace after it is deleted. In its own workspace that count goes away with the workspace.
	accThrowawayWorkspace(t, "kb-document")
	// Unlike the evaluation's application, a throwaway knowledge base is cheap and is not a
	// governed "application", so the test creates and destroys its own.
	cfg := `resource "acxd_knowledge_base" "kb" {
  name = "zzprobeAccKB"
  type = "documents"
}

resource "acxd_knowledge_base_document" "d" {
  knowledge_base_id      = acxd_knowledge_base.kb.id
  document_id            = "zzprobe-acc-doc.txt"
  content_type           = "text/plain"
  customer_metadata_json = jsonencode({ source = "acceptance-probe" })
}`
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		// The KB half of this check polls: knowledge-base deletion is asynchronous, and the
		// document's own record survives as an uploadStatus=DELETED tombstone. Both are
		// handled in acc_destroy_test.go rather than here.
		CheckDestroy: testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("acxd_knowledge_base_document.d", "document_id", "zzprobe-acc-doc.txt"),
					resource.TestCheckResourceAttrWith("acxd_knowledge_base_document.d", "upload_status", func(v string) error {
						// Any non-empty status proves the PUT response was parsed. The exact
						// vocabulary is asserted loosely on purpose: it is a service-side enum
						// we have not seen in full, and pinning a guess would make this test
						// fail on a value that is actually fine.
						if v == "" {
							return mustContain(v, "<non-empty>", "PUT should return an upload status")
						}
						return nil
					}),
					// Regression check: the LIST once named this `createdTimestamp` (raw storage
					// records), and reading only `createdAt` left created_at silently null. Since the
					// service fix of December 2026 it is `createdAt`. Non-empty proves a name the
					// provider reads is the one the service sends.
					resource.TestCheckResourceAttrSet("acxd_knowledge_base_document.d", "created_at"),
					// SDK v0.8.0 added updatedAt to the document summary. Non-empty proves the
					// service returns it under one of the names applyDocumentSummary reads.
					resource.TestCheckResourceAttrSet("acxd_knowledge_base_document.d", "updated_at"),
				),
			},
			{Config: cfg, PlanOnly: true},
			// IMPORT, both halves. Added when an audit found most resource types had no import
			// step, and every type that gained one revealed a bug.
			{
				ResourceName:      "acxd_knowledge_base.kb",
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				ResourceName: "acxd_knowledge_base_document.d",
				ImportState:  true,
				// The import id is composite, because a document is only addressable within its
				// knowledge base: there is no global document id.
				ImportStateIdFunc: func(s *terraform.State) (string, error) {
					r, ok := s.RootModule().Resources["acxd_knowledge_base_document.d"]
					if !ok {
						return "", fmt.Errorf("acxd_knowledge_base_document.d not in state")
					}
					return r.Primary.ID, nil
				},
				ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{
					// SINGLE-USE UPLOAD CREDENTIALS, not recoverable and not meant to be. Both are
					// minted by the PUT that registers a document: a presigned CloudFront URL and the
					// signed policy fields that go with it. They expire, so a value recovered on
					// import would be useless even if the API offered one — and re-issuing a fresh
					// upload grant during a READ would be a side effect a refresh has no business
					// having.
					"upload_url", "upload_fields_json",
					// NOTE what is deliberately NOT ignored: content_type and
					// customer_metadata_json. An earlier version of this list included them, on the
					// assumption that GetKnowledgeBaseDocument returning only a presigned URL made
					// them unrecoverable. It does not follow — this resource reads through the LIST,
					// whose summary carries both — and the test proved it by passing without them
					// ignored. Ignoring an attribute that does round-trip hides a future regression
					// in it, so the list is kept to what genuinely cannot come back.
				},
			},
		},
	})
}
