# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Guardrail rules and flow nodes attach analytics tags BY NAME, and a typo attaches
# a tag that does not exist rather than failing — the symptom is an empty dashboard
# weeks later. This turns that into a plan-time error.
data "acxd_analytics_tag" "escalated" {
  name = "escalated"
}

# System tags cannot be managed by acxd_analytics_tag, so check before writing one.
check "tag_is_ours_to_manage" {
  assert {
    condition     = !data.acxd_analytics_tag.escalated.is_system_tag
    error_message = "This is a built-in tag; acxd_analytics_tag cannot manage it."
  }
}
