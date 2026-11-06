# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# A custom slot type. slot_type_id is alpha-only, 3-100 chars.
#
# A flow elicits this by declaring `{ name = "examplePolicyType", type =
# "examplePolicyType" }` in its slot_types (name == type for a custom slot type).
resource "acxd_slot_type" "policy_type" {
  slot_type_id = "examplePolicyType"
  description  = "Kind of policy the caller is asking about."
  sensitive    = false

  # value_id is pinned on purpose: recreating a slot type makes the backend mint fresh
  # valueIds, and a flow's `slot_value_id` conditions reference the OLD id as a
  # constant_id, so an unpinned recreate silently breaks routing (the picker loops).
  # Declare the ids once here and they survive a replace.
  values = [
    { value = "Auto", value_id = "examplePolicyTypeAuto", synonyms = ["car", "vehicle"] },
    { value = "Home", value_id = "examplePolicyTypeHome", synonyms = ["house", "property"] },
    { value = "Renters", value_id = "examplePolicyTypeRenters", synonyms = ["rental", "tenant"] },
  ]
}
