# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Test fixture for the full lifecycle: apply -> destroy -> apply -> destroy.
#
# Nine throwaway resources, every name `zzprobe*` so the sweeper recognizes them and they cannot
# collide with anything real. Deliberately separate from examples/main.tf, which uses fixed ids.
#
# No `-parallelism` flag is needed: the provider serializes the creates that trip the service's
# create-rate limit. Note this fixture does not reproduce that limit — it takes many same-type
# creates at once to trigger it.
#
#   TF_ACC=1 ACXD_REGION=… ACXD_SDK_API_TOKEN=… ACXD_WORKSPACE_ID=… terraform apply -auto-approve

terraform {
  required_providers {
    acxd = {
      source = "amazon-connect/acxd"
    }
  }
}

provider "acxd" {
  # region = env ACXD_REGION (the region of YOUR Connect instance)
}

# The resource this test exists to prove. The collection was
# renamed to context-variables to match the console.
resource "acxd_context_variable" "greeted" {
  name        = "zzprobeLifecycleVar"
  schema_json = jsonencode({ type = "string" })
}

# value_id is pinned so that a destroy/recreate keeps flow `slot_value_id` routing valid — the
# whole point of pinning, and exactly what this test exercises.
resource "acxd_slot_type" "choice" {
  slot_type_id = "zzprobeLifecycleSlot"
  sensitive    = false
  values = [
    { value = "Yes", value_id = "zzLifecycleYesValueId", synonyms = ["yeah", "yep"] },
    { value = "No", value_id = "zzLifecycleNoValueId", synonyms = ["nope"] },
  ]
}

resource "acxd_knowledge_base" "kb" {
  name        = "zzprobeLifecycleKB"
  type        = "articles"
  description = "lifecycle probe"
}

resource "acxd_knowledge_base_article" "article" {
  knowledge_base_id = acxd_knowledge_base.kb.id
  question          = "Is this a lifecycle probe?"
  responses         = ["Yes — created and destroyed by the provider's lifecycle test."]
  tags              = ["zzprobe"]
}

# A real external webhook target (our own endpoint). It is never invoked here, since the test
# never holds a conversation; it just has to be a URL the service's target validation accepts —
# an unroutable host such as example.invalid is rejected with a 500.
resource "acxd_data_request" "probe" {
  data_request_id = "zzprobeLifecycleDR"
  type            = "object"

  webhook = {
    implementation = "external"
    method         = "POST"
    send_context   = false
    url            = "https://example.com/webhook/"
    environments = {
      production = { url = "https://example.com/webhook/" }
    }
  }

  response_schema = jsonencode({
    type       = "object"
    properties = { ok = { type = "boolean" } }
  })
}

# flow_id must be alphabetic only, 3-64 chars: a digit anywhere returns
# `flowId is not in the expected format` and creates nothing.
resource "acxd_flow" "main" {
  flow_id            = "zzprobeLifecycleFlow"
  description        = "lifecycle probe flow"
  untrained          = true
  main_language_code = "en-US"

  slot_types = [
    { name = "zzprobeLifecycleSlot", type = "zzprobeLifecycleSlot", sensitive = false },
  ]

  # Node map keys and nodeIds must be UUIDv4; the provider remaps non-UUID keys on write, but
  # authoring them correctly keeps the plan readable.
  nodes_json = jsonencode({
    "1b9d1f2e-3a4b-4c5d-8e9f-0a1b2c3d4e5f" = {
      nodeId     = "1b9d1f2e-3a4b-4c5d-8e9f-0a1b2c3d4e5f"
      type       = "start"
      childNodes = [{ nodeId = "2c8e2f3a-4b5c-4d6e-9f0a-1b2c3d4e5f6a", conditions = [] }]
    }
    "2c8e2f3a-4b5c-4d6e-9f0a-1b2c3d4e5f6a" = {
      nodeId     = "2c8e2f3a-4b5c-4d6e-9f0a-1b2c3d4e5f6a"
      type       = "basic"
      childNodes = [{ nodeId = "4a5b6c7d-8e9f-4a0b-8c1d-2e3f4a5b6c7d", conditions = [] }]
      messages = [{
        messageId = "3d7f3a4b-5c6d-4e7f-a0b1-2c3d4e5f6a7b"
        type      = "text"
        body      = "Lifecycle probe. Context value: {Context.zzprobeLifecycleVar}"
      }]
    }
    "4a5b6c7d-8e9f-4a0b-8c1d-2e3f4a5b6c7d" = {
      nodeId     = "4a5b6c7d-8e9f-4a0b-8c1d-2e3f4a5b6c7d"
      type       = "end"
      childNodes = []
    }
  })

  # The flow's message references the context variable, so the variable must exist before the
  # build validates. That ordering is the reason this test was blocked.
  depends_on = [acxd_context_variable.greeted]
}

resource "acxd_application" "app" {
  name = "zzprobeLifecycleApp"
  # ASCII only: `description` rejects non-ASCII with `description is not in the expected
  # format.` and no hint as to why. An em dash here cost one failed apply.
  description = "provider lifecycle test - created and destroyed by the test"
  flow_ids    = [acxd_flow.main.flow_id]

  settings = {
    language_code  = "en-US"
    language_codes = ["en-US"]
    # TRIGGER NAMES, NOT WIRE KEYS. This block used to say `"ACXD.Welcome" = {...}`, and
    # Terraform silently discarded it as an unrecognized object attribute — no error, clean
    # validate, and an application created with NO default flows. The provider adds the
    # stage-correct prefix itself; `ACXD.*` is only right inside raw `settings_json`.
    default_flows = {
      welcome = { flow_id = acxd_flow.main.flow_id }
      unknown = { flow_id = acxd_flow.main.flow_id, knowledge_base_id = acxd_knowledge_base.kb.id }
    }
  }
}

resource "acxd_application_build" "v" {
  application_id = acxd_application.app.id

  # Exercises the new block. A build scales with flow count; the 5-minute default is fine here
  # but a large application needs headroom, and before this existed there was no way to ask for it.
  timeouts = { create = "20m" }
  version  = "v0.1.0"
  content_hash = sha256(jsonencode({
    flow = acxd_flow.main.nodes_json
    app  = acxd_application.app.name
  }))
}

# development, not production: this fixture must never be a candidate for a Connect alias
# binding, and `environment` is now honored (it used to be coerced to production).
resource "acxd_application_deployment" "dev" {
  application_id = acxd_application.app.id
  build_id       = acxd_application_build.v.build_id
  environment    = "development"
  language_codes = ["en-US"]
}
