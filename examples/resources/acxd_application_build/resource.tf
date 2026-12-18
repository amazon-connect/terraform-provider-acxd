# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# A build freezes the application's flows and settings into a versioned artifact that a deployment
# can point at. The application and its flow are inlined so the snippet is copy-pasteable.

# Referenced by the hash below so that changing either cuts a new build.
resource "acxd_context_variable" "customer_id" {
  name        = "insuranceCustomerId"
  schema_json = jsonencode({ type = "string" })
}

resource "acxd_data_request" "get_policy" {
  data_request_id = "insuranceGetPolicy"
  type            = "object"

  webhook = {
    implementation = "external"
    method         = "POST"
    environments   = { production = { url = "https://example.com/policy" } }
  }
}

resource "acxd_flow" "welcome" {
  flow_id            = "insuranceWelcome" # alphabetic only, 3-64 chars
  main_language_code = "en-US"

  nodes_json = jsonencode({
    "9f1c2d3e-4a5b-4c6d-8e9f-0a1b2c3d4e5f" = {
      nodeId     = "9f1c2d3e-4a5b-4c6d-8e9f-0a1b2c3d4e5f"
      type       = "start"
      childNodes = [{ nodeId = "7a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d", conditions = [] }]
    }
    "7a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d" = {
      nodeId     = "7a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
      type       = "basic"
      childNodes = [{ nodeId = "4a5b6c7d-8e9f-4a0b-8c1d-2e3f4a5b6c7d", conditions = [] }]
      messages = [{
        messageId = "5c3d4e5f-6a7b-4c8d-9e0f-1a2b3c4d5e6f"
        type      = "text"
        body      = "Hello. How can I help with your policy today?"
      }]
    }
    "4a5b6c7d-8e9f-4a0b-8c1d-2e3f4a5b6c7d" = {
      nodeId     = "4a5b6c7d-8e9f-4a0b-8c1d-2e3f4a5b6c7d"
      type       = "end"
      childNodes = []
    }
  })
}

resource "acxd_application" "insurance" {
  name        = "insurance-assistant"
  description = "Insurance policy and claims assistant" # ASCII only
  flow_ids    = [acxd_flow.welcome.flow_id]

  settings = {
    language_code  = "en-US"
    language_codes = ["en-US"]
    default_flows = {
      welcome = { flow_id = acxd_flow.welcome.flow_id }
    }
  }
}

resource "acxd_application_build" "v" {
  application_id = acxd_application.insurance.id
  version        = "v0.1.0"

  # the SDK defines no UpdateApplicationBuild, so a build is immutable and every
  # settable attribute here is ForceNew: changing this hash creates a NEW build instead of
  # patching this one.
  #
  # HASH WHAT THE FLOWS REFERENCE, not just the flows. The build runs a pre-flight that refuses
  # to build on a reference resolving to nothing — but it only runs when a build is CUT. Delete or
  # rename a context variable without touching a flow and this hash does not change: no build, no
  # check, and the build already deployed is quietly invalid. Including the referenced resources
  # turns that into a caught error.
  content_hash = sha256(jsonencode({
    flows    = [acxd_flow.welcome.nodes_json]
    settings = acxd_application.insurance.settings
    # The referenced resources, so breaking a reference cuts a build and trips the pre-flight.
    context_variables = [acxd_context_variable.customer_id.name]
    data_requests     = [acxd_data_request.get_policy.data_request_id]
  }))

  # Create polls GetApplicationBuild until BUILT or FAILED. Build time scales with the number of
  # flows, and exceeding the deadline fails the apply, so a large application wants more than the 5m
  # default.
  timeouts = { create = "20m" }
}
