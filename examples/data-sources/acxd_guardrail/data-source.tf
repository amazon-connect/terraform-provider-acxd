# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Attach a guardrail someone else created — by name, without hardcoding a UUID.
# `settings.guardrails` takes guardrail IDs, which is the whole reason this exists.
data "acxd_guardrail" "pii" {
  name = "PII Masking"
}

resource "acxd_application" "assistant" {
  name = "tf-assistant"
  settings = {
    language_codes = ["en-US"]
    guardrails     = [data.acxd_guardrail.pii.id]
  }
}

# An inactive guardrail attaches but enforces nothing, which is easy to miss.
check "guardrail_is_live" {
  assert {
    condition     = data.acxd_guardrail.pii.active
    error_message = "Guardrail ${data.acxd_guardrail.pii.name} is attached but inactive, so it enforces nothing."
  }
}
