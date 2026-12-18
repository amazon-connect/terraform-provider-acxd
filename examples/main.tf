# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# An insurance claims and policy application: data request, flow, slot type, knowledge base plus an
# article, application, build and deployment. `terraform plan` from empty state reports 8 to add.
#
# Nothing here names an account, a region or a workspace — all three come from the environment:
#
#   ACXD_REGION          region of your Connect instance, e.g. ca-central-1
#   ACXD_SDK_API_TOKEN   an `acxd_live_…` API token, not a browser JWT
#   ACXD_WORKSPACE_ID    a workspace you can reach: list them with data.acxd_workspaces, or
#                        create one with acxd_workspace (see the README quick start)
#
# `terraform plan` needs only ACXD_REGION: a create-only plan makes no API call, so the token can
# be any non-empty value.

terraform {
  required_providers {
    acxd = {
      source = "amazon-connect/acxd"
    }
  }
}

provider "acxd" {
  # region = env ACXD_REGION (the region of YOUR Connect instance)
  # api_token = env ACXD_SDK_API_TOKEN
  # workspace_id = env ACXD_WORKSPACE_ID
}

variable "webhook_url" {
  type    = string
  default = "https://example.com/webhook/"
}

variable "webhook_secret" {
  type      = string
  sensitive = true
  default   = "REPLACE_ME"
}

# --- Data request: identity verification webhook ----------------------------
# Note: no `isSensitive` needed in the schema — even if present, the provider
# strips it on write so the runtime AJV validator won't reject the response.
resource "acxd_data_request" "get_policy" {
  data_request_id = "exampleGetPolicy"
  type            = "object"

  # The typed block rather than `webhook_json`: it validates
  # implementation/method at plan time and marks only `headers[].value` sensitive
  # rather than the whole blob.
  #
  # Set BOTH environments. The Test-widget Simulator calls `development`, so an
  # empty development environment makes every call a silent no-op.
  webhook = {
    implementation = "external"
    method         = "POST"
    send_context   = true
    environments = {
      production = {
        url     = var.webhook_url
        headers = [{ dynamic = false, required = true, key = "x-nlx-shared-secret", value_wo = var.webhook_secret, value_wo_version = 1 }]
      }
      development = {
        url     = var.webhook_url
        headers = [{ dynamic = false, required = true, key = "x-nlx-shared-secret", value_wo = var.webhook_secret, value_wo_version = 1 }]
      }
    }
  }

  response_schema = jsonencode({
    type = "object"
    properties = {
      verified = { type = "boolean" }
      profile  = { type = "object", properties = { name = { type = "string" }, customerId = { type = "string" } } }
    }
  })
}

# --- Flow: authenticate ------------------------------------------------------
# dob is NLX.AlphaNumeric (NOT NLX.Date): on an untrained flow the built-in Date
# slot does not capture. Use free text and normalize server-side.
resource "acxd_flow" "authenticate" {
  flow_id            = "exampleAuthenticateUser"
  description        = "Verify caller identity before account access."
  untrained          = true
  main_language_code = "en-US"

  slot_types = [
    { name = "customerId", type = "NLX.AlphaNumeric", sensitive = true },
    { name = "dob", type = "NLX.AlphaNumeric", sensitive = true },
  ]

  # In a real config this is a large UUID->node map (see the migrated flow JSON).
  # Kept minimal here; the provider normalizes messages/modalities/messageId on write.
  nodes_json = jsonencode({
    "start-node" = {
      nodeId     = "start-node"
      type       = "start"
      childNodes = [{ nodeId = "ask-id", conditions = [] }]
    }
    "ask-id" = {
      nodeId     = "ask-id"
      type       = "basic"
      childNodes = [{ nodeId = "4a5b6c7d-8e9f-4a0b-8c1d-2e3f4a5b6c7d", conditions = [] }]
      messages   = [{ type = "text", body = "What's your customer ID?" }]
    }
    "4a5b6c7d-8e9f-4a0b-8c1d-2e3f4a5b6c7d" = {
      nodeId     = "4a5b6c7d-8e9f-4a0b-8c1d-2e3f4a5b6c7d"
      type       = "end"
      childNodes = []
    }
  })
}

# --- Slot type ---------------------------------------------------------------
# value_id is pinned so flow slot_value_id routing survives recreate.
resource "acxd_slot_type" "policy_type" {
  slot_type_id = "examplePolicyType"
  sensitive    = false
  values = [
    { value = "Auto", value_id = "auto-fixed-id", synonyms = ["car", "vehicle"] },
    { value = "Home", value_id = "home-fixed-id", synonyms = ["house", "property"] },
  ]
}

# --- Knowledge base + article ------------------------------------------------
# `id` is the server UUID; default_flows references it (name→uuid).
resource "acxd_knowledge_base" "kb" {
  name        = "example-insurance-kb"
  type        = "articles"
  description = "Policy FAQ"
}

resource "acxd_knowledge_base_article" "comprehensive" {
  knowledge_base_id = acxd_knowledge_base.kb.id
  question          = "What does comprehensive coverage mean?"
  responses         = ["Comprehensive covers damage to your vehicle not caused by a collision — theft, weather, vandalism, and animal strikes."]
  tags              = ["coverage", "auto"]
}

# --- Application -------------------------------------------------------------
resource "acxd_application" "insurance" {
  name        = "example-insurance"
  description = "Insurance claims & policy assistant"
  flow_ids    = [acxd_flow.authenticate.flow_id]

  # The typed block, not the deprecated `settings_json`. The point of typing it is
  # visible here: `flow_id` and `knowledge_base_id` are real references, so
  # Terraform creates the flow and the knowledge base before the application. The
  # JSON form hid that inside an opaque string and applied in the wrong order.
  settings = {
    language_code  = "en-US"
    language_codes = ["en-US"]
    default_flows = {
      welcome = { flow_id = acxd_flow.authenticate.flow_id }
      unknown = {
        flow_id           = acxd_flow.authenticate.flow_id
        knowledge_base_id = acxd_knowledge_base.kb.id
      }
    }
  }
}

# --- Build + deploy (actions as state) ---------------------------------------
resource "acxd_application_build" "v" {
  application_id = acxd_application.insurance.id
  version        = "v0.2.0"
  # Forces a new build whenever the flows or the app config change. Both operands
  # must be things that actually vary: `settings` (the typed block), NOT the
  # deprecated `settings_json`, which is null once you use the typed form and would
  # silently freeze this hash.
  content_hash = sha256(jsonencode({
    flow = acxd_flow.authenticate.nodes_json
    app  = acxd_application.insurance.settings
  }))
}

resource "acxd_application_deployment" "production" {
  application_id = acxd_application.insurance.id
  build_id       = acxd_application_build.v.build_id
  environment    = "production"
  language_codes = ["en-US"]
  # A build_id change PATCHes this deployment in place (preserves the Connect
  # alias binding); it does not delete+recreate (which would orphan the alias).
}
