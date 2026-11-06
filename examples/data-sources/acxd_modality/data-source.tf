# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# ID-ONLY: modalities have no name field, so there is no `name` argument.
# Ids are caller-supplied, so this is for reading the SCHEMA of a modality built in
# the console rather than resolving a reference.
data "acxd_modality" "card" {
  id = "PaymentCard"
}

# schema_json is recursive (properties -> more schemas), which Terraform's type
# system cannot express — hence JSON.
output "card_fields" {
  value = keys(try(jsondecode(data.acxd_modality.card.schema_json).properties, {}))
}

check "card_is_marked_sensitive" {
  assert {
    condition     = data.acxd_modality.card.is_sensitive
    error_message = "A payment-card modality must be marked sensitive so captured values are masked."
  }
}
