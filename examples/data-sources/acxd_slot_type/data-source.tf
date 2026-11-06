# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Read the live valueIds BEFORE touching a slot type that deployed flows already route on.
# A flow `user_choice` condition embeds the server-assigned valueId as a constant, and
# recreating the slot type regenerates those ids — the picker then matches nothing and the
# conversation loops forever (, "slot-type valueId regeneration").
data "acxd_slot_type" "policy_type" {
  # Alpha-only id, 3-100 chars.
  slot_type_id = "examplePolicyType"
}

# value → valueId, the mapping a flow's `slot_value_id` conditions are written against.
# Values arrive in the SDK's own order, so a positional index is not a stable key; the id is.
output "policy_type_value_ids" {
  value = { for v in data.acxd_slot_type.policy_type.values : v.value => v.value_id }
}

# Copy-pasteable `values` list for the `acxd_slot_type` resource you adopt this slot type
# into: `terraform import acxd_slot_type.policy_type examplePolicyType` (the import id is the
# alpha slot_type_id, not a UUID). Pinning `value_id` is what keeps a later synonym edit
# from renumbering the values live flows point at.
output "policy_type_values_pinned" {
  value = [for v in data.acxd_slot_type.policy_type.values : {
    value    = v.value
    value_id = v.value_id
    synonyms = v.synonyms
  }]
}
