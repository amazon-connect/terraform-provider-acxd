# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# A deployment points one environment at one build — it is what makes an application answer traffic.
# The application, its flow and the build are inlined so the snippet is copy-pasteable.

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

  content_hash = sha256(jsonencode({
    flows    = [acxd_flow.welcome.nodes_json]
    settings = acxd_application.insurance.settings
  }))
}

resource "acxd_application_deployment" "development" {
  application_id = acxd_application.insurance.id

  # Re-pointing this at a newer build PATCHes the existing deployment record in place. That is
  # what keeps an Amazon Connect alias bound to it: delete-then-create would leave the alias
  # serving the old build, or nothing at all.
  build_id = acxd_application_build.v.build_id

  # ForceNew, because the service keeps exactly ONE deployment record per (application,
  # environment) — a different environment is a different record. Creating a second deployment
  # into an environment that already has one fails with "exceeded the limit of deployments items";
  # import the existing record instead (see import.sh).
  environment = "development" # development | qa | staging | production

  # Optional, and the provider defaults the request to ["en-US"] when it is omitted. Supply it
  # anyway: it is the list the deployment is built for, and stating it keeps the plan honest.
  language_codes = ["en-US"]
}
