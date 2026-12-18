# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Read a flow in its main language to get its own text with every node and message id: the ids an
# acxd_translation's translations_json uses.
data "acxd_translation" "welcome_source" {
  resource_type       = "flow"
  resource_identifier = "insuranceWelcome"
  language_code       = "en-US"
}

# Read a translation someone maintains in the console, without taking it over.
data "acxd_translation" "welcome_fr" {
  resource_type       = "flow"
  resource_identifier = "insuranceWelcome"
  language_code       = "fr-CA"
}

output "welcome_message_ids" {
  value = { for node, msgs in jsondecode(data.acxd_translation.welcome_source.translations_json) : node => keys(msgs) }
}
