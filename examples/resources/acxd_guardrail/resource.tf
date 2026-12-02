# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

resource "acxd_guardrail" "outbound_pii" {
  name        = "outboundPii"
  trigger     = "output"
  description = "Redact contact details the model echoes back"
  active      = true

  rules = [
    {
      name = "mask-emails"

      # Each detection method has one companion field the provider requires at plan time
      # (pattern / keywords / prompt). The service would otherwise accept a rule that can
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
  ]
}

# Attach it to an application with
# `settings = { guardrails = [acxd_guardrail.outbound_pii.id] }`. Referencing `.id` rather than
# `.name` also gives Terraform the dependency edge, so the guardrail is created first.
