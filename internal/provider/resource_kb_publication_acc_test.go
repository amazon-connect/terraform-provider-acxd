// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// Publishing is what makes a knowledge base's articles searchable, so both outcomes are worth pinning:
// the success path, and the failure that arrives with no explanation from the service.

const zzKBPubWithLanguage = `
resource "acxd_knowledge_base" "pub" {
  name               = "zzprobeAccPubKB"
  type               = "articles"
  main_language_code = "en-US"
  language_codes     = ["en-US"]
}

resource "acxd_knowledge_base_article" "a" {
  knowledge_base_id = acxd_knowledge_base.pub.id
  question          = "Does publishing work?"
  responses         = ["It does, when the knowledge base has a language."]
}

resource "acxd_knowledge_base_publication" "p" {
  knowledge_base_id = acxd_knowledge_base.pub.id
  version           = "v1"
  content_hash      = sha256(acxd_knowledge_base_article.a.question)
}
`

// The same knowledge base, published WITHOUT a version: the service assigns one (`v.1.0`).
//
// This used to be a no-language case that expected the publish to fail. As of 2026-10-27 the service
// publishes a knowledge base with no language, and that run exposed the bug this now guards: with
// `version` Optional-only, the assigned label made every later plan replace (republish) the
// publication. The failed-status guidance is covered offline by
// TestKBPublicationStatusAndServiceAssignedVersion.
const zzKBPubNoVersion = `
resource "acxd_knowledge_base" "nover" {
  name               = "zzprobeAccPubKBNoVer"
  type               = "articles"
  main_language_code = "en-US"
  language_codes     = ["en-US"]
}

resource "acxd_knowledge_base_article" "a" {
  knowledge_base_id = acxd_knowledge_base.nover.id
  question          = "Does publishing without a version converge?"
  responses         = ["It should: the service assigns the version."]
}

resource "acxd_knowledge_base_publication" "p" {
  knowledge_base_id = acxd_knowledge_base.nover.id
  content_hash      = sha256(acxd_knowledge_base_article.a.question)
}
`

func TestAccKBPublication(t *testing.T) {
	skipUnlessAcc(t)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{{
			Config: zzKBPubWithLanguage,
			ConfigStateChecks: []statecheck.StateCheck{
				// `published`, not `scheduled`: the resource polls, and returning while still scheduled
				// would let a dependent resource assume live content that is not indexed yet.
				statecheck.ExpectKnownValue("acxd_knowledge_base_publication.p",
					tfjsonpath.New("status"), knownvalue.StringExact("published")),
				statecheck.ExpectKnownValue("acxd_knowledge_base_publication.p",
					tfjsonpath.New("deployment_id"), knownvalue.NotNull()),
			},
		}, {Config: zzKBPubWithLanguage, PlanOnly: true}},
	})
}

func TestAccKBPublication_noVersionConverges(t *testing.T) {
	skipUnlessAcc(t)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: zzKBPubNoVersion,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue("acxd_knowledge_base_publication.p",
						tfjsonpath.New("status"), knownvalue.StringExact("published")),
					statecheck.ExpectKnownValue("acxd_knowledge_base_publication.p",
						tfjsonpath.New("version"), knownvalue.NotNull()),
				},
			},
			{Config: zzKBPubNoVersion, PlanOnly: true},
		},
	})
}
