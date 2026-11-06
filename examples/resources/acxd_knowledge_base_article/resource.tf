# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# An article is a SUB-RESOURCE of a knowledge base, so the parent KB is included here to keep
# the snippet copy-pasteable. Only an `articles` KB holds articles.
resource "acxd_knowledge_base" "support" {
  name = "supportKB"
  type = "articles"
}

resource "acxd_knowledge_base_article" "deductible" {
  knowledge_base_id = acxd_knowledge_base.support.id
  question          = "What is a deductible?"

  # Each entry becomes one text response; the provider supplies the response type and the
  # message bookkeeping the service requires.
  responses = [
    "The amount you pay out of pocket before insurance covers the rest of a covered claim.",
  ]

  tags = ["billing"]
}
