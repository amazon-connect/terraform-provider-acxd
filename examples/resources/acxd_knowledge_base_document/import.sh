# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# COMPOSITE import id: "<knowledgeBaseId>/<documentId>", split on the FIRST slash only. The KB id is
# a UUID (never contains a slash) while the documentId is an S3 key that legitimately does, so
# everything after the first slash is the document id.
terraform import acxd_knowledge_base_document.policy_pdf b1b54934-1b89-4230-85bb-4fe781494db9/manuals/2026/auto-policy.pdf
