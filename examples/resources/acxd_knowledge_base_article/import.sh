# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# COMPOSITE import id: "<knowledgeBaseId>/<articleId>", both server UUIDs. An article cannot be
# located without its KB (its GET path is /sdk/knowledge-bases/<kb>/articles/<article>), so a bare
# article id is rejected. Exactly two parts — neither id contains a slash.
terraform import acxd_knowledge_base_article.deductible b1b54934-1b89-4230-85bb-4fe781494db9/8f2a1c74-5d3e-4f10-9c62-0b7d4ea51fc9
