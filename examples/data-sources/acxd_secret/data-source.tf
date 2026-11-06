# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Assert a secret exists BEFORE a webhook depends on it. Without this the failure
# happens at runtime, mid-conversation, rather than at plan.
#
# The secret VALUE is never exposed: anything a data source returns is written to
# state in cleartext, so reading it would copy the secret into every state file.
data "acxd_secret" "webhook_auth" {
  name = "claims-api-token"
}

output "secret_is_masked_in_logs" {
  value = data.acxd_secret.webhook_auth.is_sensitive
}

# Secrets are keyed by name — the shape has no id — so `id` mirrors `name` and
# there is no name-to-UUID resolution to do here.
