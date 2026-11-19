# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Flows reference context variables as {Context.<name>}, and an application BUILD
# validates those references — so a missing one makes the whole application structurally
# invalid, not just the flow that named it. Assert first.
data "acxd_context_variable" "customer_id" {
  name = "CustomerId"
}

check "context_variable_is_locked_down" {
  assert {
    condition     = data.acxd_context_variable.customer_id.disallow_external_modification
    error_message = "CustomerId can be set from outside the conversation; that is not intended for an identifier."
  }
}
