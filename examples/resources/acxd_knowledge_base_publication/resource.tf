# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# A knowledge base and its articles are NOT live until published: publishing triggers
# indexing. Without this resource the content answers nothing.
resource "acxd_knowledge_base" "faq" {
  name = "support-faq"
  type = "articles"

  # REQUIRED IN PRACTICE for publishing. A knowledge base with no language is accepted for
  # publication and then fails asynchronously, reporting only "failed" with no reason.
  main_language_code = "en-US"
  language_codes     = ["en-US"]
}

resource "acxd_knowledge_base_article" "refunds" {
  knowledge_base_id = acxd_knowledge_base.faq.id
  question          = "How do I request a refund?"
  responses         = ["Open the order and choose Request refund."]
}

resource "acxd_knowledge_base_publication" "v1" {
  knowledge_base_id = acxd_knowledge_base.faq.id
  version           = "v1"

  # Hash the ARTICLES. Hashing only the knowledge base's own attributes means adding an
  # article never republishes, and the index silently goes stale.
  content_hash = sha256(jsonencode([
    acxd_knowledge_base_article.refunds.question,
    acxd_knowledge_base_article.refunds.responses,
  ]))
}
