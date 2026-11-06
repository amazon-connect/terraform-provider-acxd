# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Changing build_id PATCHes in place, so a promotion does not tear down what is serving.
# live_sync_script_id and environment are ForceNew, and destroy really deletes.
resource "acxd_live_sync_script_deployment" "production" {
  live_sync_script_id = acxd_live_sync_script.checkout_help.id
  build_id            = acxd_live_sync_script_build.v1.build_id
  environment         = "production" # not "prod"
  language_codes      = ["en-US"]
  analytics_tags      = ["checkout-experiment"]
}
