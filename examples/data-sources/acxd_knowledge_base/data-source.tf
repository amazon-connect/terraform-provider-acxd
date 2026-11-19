# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# A knowledge base is created by NAME, but every reference to it needs the server-assigned
# UUID: flow knowledge nodes and `application.settings.default_flows` both take a
# knowledgeBaseId. This lookup is that name→UUID mapping, and it is what lets
# you point at a KB full of articles you did not create without adopting it — adoption would
# put those articles inside this config's destroy path.
data "acxd_knowledge_base" "faq" {
  name = "example-insurance-kb"
}

# Exactly one of `id` or `name`. The SDK does not enforce unique KB names, and rather than
# bind flows to an arbitrary KB the data source errors on an ambiguous name — switch to the
# `id` form if that happens.
#
# data "acxd_knowledge_base" "faq" {
# id = "7c1c8a52-0f2a-4a13-b2c1-91b5f7d0e6aa"
# }

resource "acxd_application" "insurance" {
  name        = "example-insurance"
  description = "Insurance claims and policy assistant"

  settings = {
    language_code  = "en-US"
    language_codes = ["en-US"]

    # `unknown` is the one default-flow slot the model lets carry a knowledge base.
    default_flows = {
      unknown = {
        knowledge_base_id = data.acxd_knowledge_base.faq.id
      }
    }
  }
}

# A KB is not necessarily queryable the moment it exists; the server reports progress here.
# Check it before routing live traffic at the KB.
output "faq_creation_status" {
  value = data.acxd_knowledge_base.faq.creation_status
}

# static | dynamic | articles | custom | integration | documents.
output "faq_type" {
  value = data.acxd_knowledge_base.faq.type
}
