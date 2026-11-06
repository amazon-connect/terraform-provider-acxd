# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# A knowledge base is created by NAME and the server hands back a UUID. Everything that points
# at a KB — flow `knowledge_base` nodes, application `settings.default_flows` — needs that UUID,
# so downstream configs reference `acxd_knowledge_base.support.id` and never the name.
resource "acxd_knowledge_base" "support" {
  name        = "supportKB"
  type        = "articles" # static|dynamic|articles|custom|integration|documents
  description = "Policy and claims Q&A."

  # Creation and deletion are asynchronous service-side: for a few seconds after a create,
  # DELETE answers 400 "Knowledge base creation or deletion is still in-progress." The provider
  # polls through that (default 3m); raise it if a destroy ever runs out of patience.
  timeouts = { delete = "5m" }
}
