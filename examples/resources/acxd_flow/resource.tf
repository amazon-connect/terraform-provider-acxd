# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# A three-node flow: greet, elicit one slot, confirm.
#
# flow_id must be ALPHABETIC only, 3-64 chars: a digit anywhere is rejected with
# `flowId is not in the expected format` and nothing is created.
resource "acxd_flow" "authenticate" {
  flow_id            = "exampleAuthenticateUser"
  description        = "Verify the caller before granting account access."
  untrained          = true
  main_language_code = "en-US"
  # The console's Routing panel says a flow is matched to a caller's utterance by its AI
  # description. Declare it, and every language the flow serves, so a replacement (any
  # nodes_json or slot_types edit) re-creates them: the new flow is created from this
  # configuration alone. French message text lives in the workspace translation table,
  # which this resource does not manage.
  ai_description = "Verifies the caller before granting account access."
  language_codes = ["en-US"]

  # A user_choice node can only elicit a slot that is declared HERE, at flow level
  # (design 5.3); without this block the node asks its question and re-asks forever.
  # NLX.AlphaNumeric rather than NLX.Date or NLX.Number: on an untrained flow the
  # built-in typed slots never capture, so free text plus server-side normalization
  # is the shape that works.
  slot_types = [
    { name = "customerId", type = "NLX.AlphaNumeric", sensitive = true, ai_description = "The caller's customer ID." },
  ]

  # The SERVICE requires every node id to be a UUIDv4 and rejects anything else with the
  # opaque `nodes is not in the expected format`. The provider does not make you produce
  # them: a friendly key like "start-node" is remapped to a UUID on write, consistently
  # across the map keys, each nodeId and every childNodes[].nodeId, and a missing
  # messageId is generated. It also injects the metadata, canvasMetadata and modalities
  # objects the validator demands, which is why they are absent below.
  #
  # Real UUIDs are pinned here anyway, because the remap mints FRESH ids on every write:
  # with friendly keys, replacing the flow renumbers every node. Pin them once and the
  # ids are yours.
  #
  # nodes_json and slot_types are ForceNew — a PATCH corrupts the build-time
  # conversation tree, so editing either replaces the flow.
  nodes_json = jsonencode({
    "1b9d1f2e-3a4b-4c5d-8e9f-0a1b2c3d4e5f" = {
      nodeId     = "1b9d1f2e-3a4b-4c5d-8e9f-0a1b2c3d4e5f"
      type       = "start"
      childNodes = [{ nodeId = "2c8e2f3a-4b5c-4d6e-9f0a-1b2c3d4e5f6a", conditions = [] }]
    }
    "2c8e2f3a-4b5c-4d6e-9f0a-1b2c3d4e5f6a" = {
      nodeId = "2c8e2f3a-4b5c-4d6e-9f0a-1b2c3d4e5f6a"
      type   = "user_choice"
      # choice.slotTypeId names the flow-level slot declared in slot_types above.
      metadata = {
        stateModifications = []
        choice = {
          source              = "slotType"
          slotTypeId          = "customerId"
          selectedChoiceLabel = "customerId"
          choiceDisplayFormat = "dropdown"
          showChoices         = false
          associatedSlotIds   = []
        }
      }
      childNodes = [
        { nodeId = "3d7f3a4b-5c6d-4e7f-a0b1-2c3d4e5f6a7b", conditions = [{ left = { type = "slot", name = "customerId" }, operator = "exists" }] },
        # the not_exists edge points back at this node, which is how a re-ask is expressed
        { nodeId = "2c8e2f3a-4b5c-4d6e-9f0a-1b2c3d4e5f6a", conditions = [{ left = { type = "slot", name = "customerId" }, operator = "not_exists" }] },
      ]
      messages = [{
        messageId = "4e8a4b5c-6d7e-4f8a-b1c2-3d4e5f6a7b8c"
        type      = "text"
        body      = "What is your customer ID?"
      }]
    }
    "3d7f3a4b-5c6d-4e7f-a0b1-2c3d4e5f6a7b" = {
      nodeId = "3d7f3a4b-5c6d-4e7f-a0b1-2c3d4e5f6a7b"
      type   = "basic"
      # End the flow on an `end` node. A child with no nodeId (a dangling edge) makes the conversation fall back to "technical difficulties" at runtime.
      childNodes = [{ nodeId = "4a5b6c7d-8e9f-4a0b-8c1d-2e3f4a5b6c7d", conditions = [] }]
      messages = [{
        messageId = "5f9b5c6d-7e8f-4a9b-b2d3-4e5f6a7b8c9d"
        type      = "text"
        body      = "Thanks! Looking up the account for {customerId:NLX.AlphaNumeric}."
      }]
    }
    "4a5b6c7d-8e9f-4a0b-8c1d-2e3f4a5b6c7d" = {
      nodeId     = "4a5b6c7d-8e9f-4a0b-8c1d-2e3f4a5b6c7d"
      type       = "end"
      childNodes = []
    }
  })
}
