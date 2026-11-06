# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Builds are immutable: change content_hash to cut a new one.
resource "acxd_live_sync_script_build" "v1" {
  live_sync_script_id = acxd_live_sync_script.checkout_help.id
  description         = "first build"

  # SET THIS. It is Optional at the API and a build without it is created happily — then
  # the deployment fails with "This build has no language settings, so no language can be
  # deployed from it". The error names the deployment; the fix belongs here.
  language_codes = ["en-US"]

  # Hash the STEPS, not just the name. Hashing metadata alone means editing a step cuts no
  # new build and the deployment keeps serving the old one.
  content_hash = sha256(jsonencode(acxd_live_sync_script.checkout_help.steps))
}
