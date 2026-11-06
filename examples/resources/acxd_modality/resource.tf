# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

resource "acxd_modality" "policy_card" {
  modality_id = "policyCard"
  type        = "object"
  description = "Card summarising a policy, rendered by the web client"

  # JSON rather than nested blocks because ModalitySchema.properties is a map of
  # ModalitySchema — recursive, which Terraform's type system cannot express. `jsonencode`
  # is preferred over a heredoc so the syntax is at least checked at plan time.
  #
  # Required whenever type = "object": the provider rejects an object modality with no
  # properties at plan time, because the service accepts it and then has nothing to render.
  properties_json = jsonencode({
    policyNumber = { type = "string" }
    premium      = { type = "number" }
    coverage = {
      type = "object"
      properties = {
        limit = { type = "number" }
      }
    }
  })
}
