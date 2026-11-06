# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# The import id is the slotTypeId you declared, not a server uuid: acxd_slot_type's `id`
# is a copy of `slot_type_id`.
#
# Imported state leaves every `value_id` null, because the provider only refreshes ids
# you pinned yourself (adopting the server's would change what the next apply sends).
# Read the live ids with the `acxd_slot_type` DATA SOURCE and pin the ones your flows
# route on.
terraform import acxd_slot_type.policy_type examplePolicyType
