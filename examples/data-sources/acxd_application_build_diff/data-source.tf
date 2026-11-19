# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# The change set between two builds — an approval gate for a promotion pipeline.
#
# It gates on WHAT CHANGED, not on validity. The SDK has no validity check: the flow
# validator was removed from the service and nothing replaced it, so `BUILT` does not
# mean the application can serve traffic. Only the console's Publish action performs
# cross-resource validation.
data "acxd_application_build_diff" "candidate" {
  application_id = acxd_application.assistant.id

  # The candidate, and whatever is deployed today. Order matters: swapping these reports
  # the inverse change set (an attached flow becomes a detached one).
  build_id          = acxd_application_build.candidate.build_id
  previous_build_id = var.deployed_build_id
}

# Refuse a no-op promotion. `has_changes` is the service's own answer, not an inference:
# comparing a build against itself returns every change list empty.
resource "acxd_application_deployment" "production" {
  application_id = acxd_application.assistant.id
  build_id       = acxd_application_build.candidate.build_id
  environment    = "production"
  language_codes = ["en-US"]

  lifecycle {
    precondition {
      condition     = data.acxd_application_build_diff.candidate.has_changes
      error_message = "The candidate build is identical to the deployed one; there is nothing to promote."
    }
  }
}

# The changed flows, ready to paste into a change record. `changed_flow_ids` is the
# `intentId` values sorted and de-duplicated — the response speaks the service's internal
# vocabulary, where an "intent" is a flow and a "bot" is the application.
output "changed_flows" {
  value = data.acxd_application_build_diff.candidate.changed_flow_ids
}

# The full change set, for a reviewer or a pipeline log. Kept as JSON because the shape is
# not in the published model.
output "build_diff" {
  value = jsondecode(data.acxd_application_build_diff.candidate.diff_json)
}
