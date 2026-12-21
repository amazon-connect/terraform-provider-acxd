# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# The value comes from a variable, never a literal. `value_wo` is a write-only argument
# (Terraform 1.11 or later): Terraform never stores it in plan or state, and the provider never
# reads secretValue back, so to rotate the secret, change the variable AND bump value_wo_version.
# On Terraform before 1.11, use `value` instead; it works the same but is stored in state.
variable "policy_api_key" {
  type      = string
  sensitive = true
}

resource "acxd_secret" "policy_api" {
  name             = "policyApiKey"
  value_wo         = var.policy_api_key
  value_wo_version = 1

  description = "Shared secret for the policy lookup webhook"
}

# Flows and data-requests reference the secret by name as `{policyApiKey:NLX.Secret}`, which
# is the point of the resource: the credential never appears in a flow definition.
