# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# A Spanish translation of a flow's greeting. The order matters, as in the console: enable the
# language on the workspace, translate, then build, because translations ship in the build.
#
# A conversation is in Spanish when the Amazon Connect contact's language is es-US: set it in the
# contact flow (the Set voice block's language) before the agentic CX designer block. Without a
# translation for that language, the flow's main-language text is used.

resource "acxd_workspace_languages" "this" {
  language_codes = ["en-US", "es-US"]
}

resource "acxd_flow" "welcome" {
  flow_id            = "insuranceWelcome"
  main_language_code = "en-US"
  language_codes     = ["en-US", "es-US"]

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

resource "acxd_translation" "welcome_es" {
  resource_type       = "flow"
  resource_identifier = acxd_flow.welcome.flow_id
  language_code       = "es-US"

  # Node id -> message id -> translated text: the ids in the flow's nodes_json.
  translations_json = jsonencode({
    "7a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d" = {
      "5c3d4e5f-6a7b-4c8d-9e0f-1a2b3c4d5e6f" = { text = "Hola. ¿Cómo puedo ayudarle con su póliza hoy?" }
    }
  })

  # Replacing the flow discards its translations, so replace this with it.
  lifecycle {
    replace_triggered_by = [acxd_flow.welcome]
  }

  depends_on = [acxd_workspace_languages.this]
}

resource "acxd_application" "insurance" {
  name        = "insurance-assistant"
  description = "Insurance policy and claims assistant"
  flow_ids    = [acxd_flow.welcome.flow_id]

  settings = {
    language_code  = "en-US"
    language_codes = ["en-US", "es-US"]
    default_flows = {
      welcome = { flow_id = acxd_flow.welcome.flow_id }
    }
  }
}

resource "acxd_application_build" "v" {
  application_id = acxd_application.insurance.id
  version        = "v0.2.0"

  # Translations ship in the build: include them, or a new translation never reaches customers.
  content_hash = sha256(jsonencode({
    flows        = [acxd_flow.welcome.nodes_json]
    settings     = acxd_application.insurance.settings
    translations = [acxd_translation.welcome_es.translations_json]
  }))
}
