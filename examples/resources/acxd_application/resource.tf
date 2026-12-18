# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# The application is the top-level object: it attaches flows and binds the built-in conversation triggers.
# One flow is inlined so the snippet is copy-pasteable, since every trigger below names a flow id.
#
# Exactly one of `settings` or the deprecated `settings_json` must be set (the SDK requires
# settings on every application). Write `settings`: it is the typed form and the only one that
# turns the flow and knowledge-base references below into real dependency edges.

resource "acxd_flow" "welcome" {
  # Alphabetic only, 3-64 chars: a digit anywhere returns "flowId is not in the expected format"
  # and creates nothing.
  flow_id            = "insuranceWelcome"
  description        = "Greets the caller."
  main_language_code = "en-US"

  # Minimal working shape: start -> basic message, with the second node's dangling edge ending
  # the conversation. Node map keys, nodeIds and messageIds are all UUIDs.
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
  name = "insurance-assistant"

  # ASCII only: an em dash or an accent here fails with "description is not in the expected
  # format." and no indication of which character was at fault.
  description = "Insurance policy and claims assistant"

  flow_ids = [acxd_flow.welcome.flow_id]

  settings = {
    language_code  = "en-US"
    language_codes = ["en-US"]

    # The provider keys these on the wire with the prefix the target stage actually accepts
    # (live workspaces use `ACXD.`; only the legacy beta gateway used `NLX.`). That matters because the service accepts an
    # unrecognized key silently, so a wrong prefix yields an application that never greets anybody
    # rather than an error; `key_prefix` is the escape hatch if your workspace agrees with
    # neither convention.
    default_flows = {
      welcome = { flow_id = acxd_flow.welcome.flow_id }
    }
  }
}
