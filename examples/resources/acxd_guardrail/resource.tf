# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

resource "acxd_guardrail" "outbound_pii" {
  name        = "outboundPii"
  trigger     = "output"
  description = "Redact contact details the model echoes back"
  active      = true

  # What happens when a check fails or times out. `continue`, the default, lets the message through;
  # `routeToFlow` with a `flow_id` sends the conversation to that flow instead. Either way, the state
  # changes run, so a later node can see that the check failed.
  fallback_behavior = {
    type = "continue"
    state_modifications_json = jsonencode([{
      type         = "context"
      name         = "guardrailCheckFailed"
      modification = "set"
      value        = { type = "constant", value = true }
    }])
  }

  rules = [
    {
      name = "mask-emails"

      # Each detection method has one companion field the provider requires at plan time
      # (pattern / keywords / prompt / conditions_json). The service would otherwise accept a rule that can
      # never match, which is the worst outcome: a guardrail that looks configured and
      # silently protects nothing.
      detection = {
        method  = "regex"
        pattern = "[a-z]+@[a-z]+\\.com"
      }

      enforcement = {
        action = "mask"
      }
    },
    {
      name = "no-legal-advice"

      detection = {
        method   = "keyword"
        keywords = ["sue", "lawsuit", "liable"]
      }

      enforcement = {
        action = "modify"

        # The behavior fields for the action, as JSON: `modify` takes `message` or `prompt`
        # (optionally `flowId`), `route` takes `flowId`, `mask` and `flag` take `maskChar`/`maskText`.
        behavior_json = jsonencode({
          message = "I cannot give legal advice, but I can connect you with an agent."
        })
      }
    },
    {
      name = "flag-voice-transfers"

      # A conditional rule matches on conversation data instead of text: an OR of up to 10
      # groups, each an AND of up to 10 conditions, in the same condition shape flows use.
      detection = {
        method = "conditional"
        conditions_json = jsonencode({
          operator = "or"
          items = [{
            operator = "and"
            conditions = [{
              left     = { type = "system", name = "channel" }
              operator = "eq"
              right    = { type = "constant", value = "voice" }
            }]
          }]
        })
      }

      enforcement = {
        action = "flag"
      }
    },
  ]
}

# Attach it to an application with
# `settings = { guardrails = [acxd_guardrail.outbound_pii.id] }`. Referencing `.id` rather than
# `.name` also gives Terraform the dependency edge, so the guardrail is created first.
