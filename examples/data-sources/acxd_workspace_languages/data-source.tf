# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Read the workspace's languages without managing them, and check a flow's languages against them.
data "acxd_workspace_languages" "this" {}

check "flow_languages_are_enabled" {
  assert {
    condition     = length(setsubtract(["en-US", "es-US"], data.acxd_workspace_languages.this.language_codes)) == 0
    error_message = "The workspace does not enable every language the flows use."
  }
}
