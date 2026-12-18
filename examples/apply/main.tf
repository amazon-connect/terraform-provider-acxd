# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Minimal throwaway application for exercising create -> build -> deploy against a real workspace.
#
# A greeting flow, one slot type and a knowledge base — enough to drive the whole pipeline with no
# external webhook. All ids are `tfprobe`-prefixed so it cannot collide with anything real, and
# `terraform destroy` removes all of it.
#
#   ACXD_REGION=… ACXD_SDK_API_TOKEN=… ACXD_WORKSPACE_ID=<a workspace you can safely write to> \
#     terraform apply

terraform {
  required_providers {
    acxd = { source = "amazon-connect/acxd" }
  }
}

provider "acxd" {
  # region = env ACXD_REGION (the region of YOUR Connect instance)
  # api_token = env ACXD_SDK_API_TOKEN
  # workspace_id = env ACXD_WORKSPACE_ID
}

resource "acxd_slot_type" "yesno" {
  slot_type_id = "tfProbeYesNo"
  sensitive    = false
  values = [
    { value = "yes", value_id = "tfprobe-yes", synonyms = ["yeah", "yep", "sure"] },
    { value = "no", value_id = "tfprobe-no", synonyms = ["nope", "nah"] },
  ]
}

resource "acxd_knowledge_base" "kb" {
  name        = "tfprobe-kb"
  type        = "articles"
  description = "Terraform provider PoC KB"
}

resource "acxd_knowledge_base_article" "hours" {
  knowledge_base_id = acxd_knowledge_base.kb.id
  question          = "What are your support hours?"
  responses         = ["Our support team is available 24/7 for policy and claims questions."]
  tags              = ["support"]
}

# Minimal greeting flow: start → message (dangling edge = end). Untrained so the
# build skips NLU. Provider normalizes messages/modalities/messageId on write.
resource "acxd_flow" "welcome" {
  flow_id            = "tfProbeWelcome"
  description        = "Terraform provider PoC greeting flow."
  untrained          = true
  main_language_code = "en-US"

  nodes_json = jsonencode({
    "start-node" = {
      nodeId     = "start-node"
      type       = "start"
      childNodes = [{ nodeId = "greet", conditions = [] }]
    }
    "greet" = {
      nodeId     = "greet"
      type       = "basic"
      childNodes = [{ nodeId = "4a5b6c7d-8e9f-4a0b-8c1d-2e3f4a5b6c7d", conditions = [] }]
      messages   = [{ type = "text", body = "Hi! This assistant was created by Terraform. How can I help?" }]
    }
    "4a5b6c7d-8e9f-4a0b-8c1d-2e3f4a5b6c7d" = {
      nodeId     = "4a5b6c7d-8e9f-4a0b-8c1d-2e3f4a5b6c7d"
      type       = "end"
      childNodes = []
    }
  })
}

resource "acxd_application" "probe" {
  name        = "example-insurance-tf"
  description = "Terraform provider PoC — throwaway application (safe to delete)."
  flow_ids    = [acxd_flow.welcome.flow_id]

  settings_json = jsonencode({
    languageCode  = "en-US"
    languageCodes = ["en-US"]
    defaultFlows = {
      "ACXD.Welcome" = { flowId = acxd_flow.welcome.flow_id }
      "ACXD.Unknown" = { flowId = acxd_flow.welcome.flow_id, knowledgeBaseId = acxd_knowledge_base.kb.id }
    }
  })
}

resource "acxd_application_build" "v" {
  application_id = acxd_application.probe.id
  version        = "v0.1.0"
  content_hash = sha256(jsonencode({
    flow = acxd_flow.welcome.nodes_json
    app  = acxd_application.probe.settings_json
  }))
}

resource "acxd_application_deployment" "dev" {
  application_id = acxd_application.probe.id
  build_id       = acxd_application_build.v.build_id
  environment    = "development"
  language_codes = ["en-US"]
}

output "application_id" { value = acxd_application.probe.id }
output "knowledge_base_id" { value = acxd_knowledge_base.kb.id }
output "build_id" { value = acxd_application_build.v.build_id }
output "deployment_status" { value = acxd_application_deployment.dev.status }
