# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Reference a flow somebody else built in the ACXD console instead of adopting it as a
# managed `acxd_flow`: adoption puts that flow under this config's lifecycle, so a
# `terraform destroy` would take it with it (, Tier-3 — you read these, you do
# not declare them).
data "acxd_flow" "authenticate" {
  # Alphabetic only, 3-64 chars. A digit anywhere is rejected with
  # "flowId is not in the expected format".
  flow_id = "exampleAuthenticateUser"
}

# Attach the console-built flow to an application this config does own.
resource "acxd_application" "insurance" {
  name        = "example-insurance"
  description = "Insurance claims and policy assistant"
  flow_ids    = [data.acxd_flow.authenticate.flow_id]

  settings = {
    language_code  = "en-US"
    language_codes = ["en-US"]

    default_flows = {
      welcome = { flow_id = data.acxd_flow.authenticate.flow_id }
    }
  }
}

# --- Promoting the same flow into another workspace -------------------------
# One provider instance targets one workspace, so a cross-workspace copy is a second
# provider config plus a read of the source flow.
variable "staging_workspace_id" {
  type = string
}

provider "acxd" {
  alias        = "staging"
  region       = "ca-central-1"
  workspace_id = var.staging_workspace_id
}

resource "acxd_flow" "authenticate_staging" {
  provider = acxd.staging

  flow_id            = data.acxd_flow.authenticate.flow_id
  description        = data.acxd_flow.authenticate.description
  untrained          = data.acxd_flow.authenticate.untrained
  main_language_code = data.acxd_flow.authenticate.main_language_code

  # `nodes_json` is byte-for-byte what the SDK stores, its own key ordering included.
  # Copying it verbatim is safe because `acxd_flow.nodes_json` compares JSON semantically,
  # so the ordering does not churn the plan or force a replace.
  nodes_json = data.acxd_flow.authenticate.nodes_json

  # The data source emits {name, type, sensitive} objects, which is exactly the managed
  # resource's element shape.
  slot_types = data.acxd_flow.authenticate.slot_types
}
