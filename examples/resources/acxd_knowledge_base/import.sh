# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# The import id is the server-assigned knowledgeBaseId (a UUID), NOT the KB name. Look it up
# with the acxd_knowledge_base data source or `GET /sdk/knowledge-bases`; `name` is refreshed
# from the service after import, so you do not need it here.
terraform import acxd_knowledge_base.support b1b54934-1b89-4230-85bb-4fe781494db9
