# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Flows read and write these as `{Context.<name>}`, and an application build validates every
# such reference, so the variable has to exist before the build that mentions it.
resource "acxd_context_variable" "customer_id" {
  name = "customerId"

  # Free-form: the SDK models the schema as an open document, so any JSON Schema fragment works.
  schema_json = jsonencode({ type = "string" })

  # `type` is left unset on purpose. The service reports `text` whatever the create body asked
  # for, and the attribute is Computed, so letting the server assign it avoids a permanent diff.
}

# A flag the application owns: with this set, an external caller cannot overwrite the value mid-session.
resource "acxd_context_variable" "greeted" {
  name                           = "greeted"
  schema_json                    = jsonencode({ type = "boolean" })
  disallow_external_modification = true
}
