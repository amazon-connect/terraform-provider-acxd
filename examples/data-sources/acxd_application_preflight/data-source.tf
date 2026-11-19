# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Checks that every reference in an application's flows resolves — on EVERY plan.
#
# acxd_application_build runs the same checks, but only when a build is cut. Delete or
# rename a context variable without touching a flow and no build follows, so nothing is
# checked while the deployed build quietly stops being valid. This closes that gap.
data "acxd_application_preflight" "assistant" {
  application_id = acxd_application.assistant.id
}

# A check block warns without blocking, which is the right severity for something that
# reports on the live world rather than on the configuration. It surfaces on `plan`.
check "agent_references_resolve" {
  assert {
    condition     = data.acxd_application_preflight.assistant.ok
    error_message = data.acxd_application_preflight.assistant.summary
  }
}

# For a pipeline that should refuse to promote a broken application, make it fatal instead by
# hanging a precondition off the deployment.
resource "acxd_application_deployment" "production" {
  application_id = acxd_application.assistant.id
  build_id       = acxd_application_build.v1.build_id
  environment    = "production"
  language_codes = ["en-US"]

  lifecycle {
    precondition {
      condition     = data.acxd_application_preflight.assistant.ok
      error_message = "Refusing to deploy: ${data.acxd_application_preflight.assistant.summary}"
    }
  }
}

# The full list, for a pipeline log or a review comment.
output "preflight_findings" {
  value = data.acxd_application_preflight.assistant.findings
}
