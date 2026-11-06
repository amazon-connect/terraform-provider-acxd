# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Documents live in a `documents` KB, not an `articles` one. The parent is inline so the snippet
# is copy-pasteable.
resource "acxd_knowledge_base" "manuals" {
  name = "manualsKB"
  type = "documents"
}

# Terraform manages the document REGISTRATION only. The write returns a short-lived pre-signed S3
# POST (`upload_url` + `upload_fields_json`); until something POSTs the bytes with it the document
# reports `upload_status = "PENDING"`.
resource "acxd_knowledge_base_document" "policy_pdf" {
  knowledge_base_id = acxd_knowledge_base.manuals.id

  # document_id is the S3 object key, so slashes are legal in it (max 255 chars). Changing it —
  # or the KB — replaces the registration.
  document_id  = "manuals/2026/auto-policy.pdf"
  content_type = "application/pdf"

  customer_metadata_json = jsonencode({
    product = "auto"
    version = "2026.1"
  })
}

# Surfacing the pre-signed POST is how the operator (or a null_resource/local-exec) pushes the
# bytes. It authorizes a write into the KB bucket, hence sensitive.
output "policy_pdf_upload_url" {
  value     = acxd_knowledge_base_document.policy_pdf.upload_url
  sensitive = true
}
