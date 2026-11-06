# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

data "acxd_data_request" "get_policy" {
  data_request_id = "exampleGetPolicy"
}

# `webhook_json` is sensitive: `environments.*.headers[]` is where the shared secret lives
# (an x-nlx-shared-secret sitting in cleartext in terraform.tfstate was the
# leak). Terraform propagates that sensitivity through any expression, so anything derived
# from it also needs `sensitive = true` — and marking the output only suppresses CLI
# output; protect the state file itself with an encrypted remote backend.
output "get_policy_webhook" {
  value     = data.acxd_data_request.get_policy.webhook_json
  sensitive = true
}

# The schemas are returned exactly as stored, which means they may still contain the
# non-standard `isSensitive` keyword that the runtime AJV strict-mode validator throws on
# at conversation time. The provider strips it on write only, deliberately: a read that
# scrubbed it would hide a live misconfiguration. This is how you audit for it.
output "get_policy_schema_has_is_sensitive" {
  value = length(regexall("isSensitive", coalesce(data.acxd_data_request.get_policy.response_schema, "{}"))) > 0
}

output "get_policy_type" {
  value = data.acxd_data_request.get_policy.type
}
