# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Look an application up by `name`. That path resolves entirely through
# ListApplications, which works. The `id` path calls GET /sdk/applications/{applicationId},
# which on the pre-GA stage answered a valid UUID with 400 ValidationException "name is not in the
# expected format."; the provider then falls back to the list summary and warns, and
# because ApplicationSummary omits them, `settings_json` and `flow_ids` come back null.
data "acxd_application" "insurance" {
  name = "example-insurance"
}

# Exactly one of `id` or `name` — both, or neither, is a config-time error. Use the `id`
# form when two applications share a name; `data.acxd_applications` is how you find the
# right UUID.
#
# data "acxd_application" "by_id" {
# id = "e2f1a9c4-1d3b-4a55-9f0e-6b7c8d9e0a12"
# }

output "insurance_application_id" {
  value = data.acxd_application.insurance.id
}

# `settings_json` is a JSON string and is null whenever only the summary was readable, so
# decode defensively. The `defaultFlows` keys are "ACXD.*" on live workspaces; the published API
# model's "NLX.*" keys are accepted and then silently ignored there.
output "insurance_welcome_flow_id" {
  value = try(jsondecode(data.acxd_application.insurance.settings_json).defaultFlows["ACXD.Welcome"].flowId, null)
}

# The provider sorts `flow_ids`, so hashing it to trigger a rebuild does not churn on an
# order-only change from the API.
output "insurance_flow_ids" {
  value = data.acxd_application.insurance.flow_ids
}
