# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# A live sync script is what the console calls a Journey: steps that fire on events in a
# customer's browser rather than on a conversation turn. It is a sibling of
# acxd_application, with its own builds, deployments and api key.
resource "acxd_live_sync_script" "checkout_help" {
  name               = "checkout help"
  description        = "Nudge shoppers who stall on the payment step"
  main_language_code = "en-US"
  language_codes     = ["en-US"]

  metadata = {
    path = "commerce/checkout"
    tags = ["experiment", "q3"]
  }

  steps = [
    {
      # step_id must be a UUID, and it is caller-supplied — so pin it. Letting it change
      # re-keys the step, the same trap as acxd_slot_type.values[].value_id.
      step_id = "9f1c2d3e-4a5b-4c6d-8e9f-0a1b2c3d4e5f"
      name    = "offer help"
      body    = "Need a hand with payment? We can help."
      action  = "continue"

      trigger = {
        event     = "appear"
        once      = true
        highlight = true
        # Open-ended in the API, so it is passed through as JSON.
        query_json = jsonencode({ selector = "#payment-form" })

        url_condition = {
          operator = "contains"
          value    = "/checkout"
        }
      }

      # A/B variants. The service does not check that percentages sum to 100.
      variations = [
        { body = "Stuck on payment? Chat with us.", percentage = 50 },
      ]
    },
    {
      step_id = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
      name    = "hand off"
      body    = "Connecting you to someone who can help."
      action  = "escalate"
    },
  ]
}

# The key the browser SDK uses. Sensitive, and cleartext in state — so an encrypted
# remote backend is not optional. It is server-issued and stable: updating the script
# does not rotate it.
output "browser_key" {
  value     = acxd_live_sync_script.checkout_help.api_key
  sensitive = true
}
