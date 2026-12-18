# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# The languages the workspace offers. Keep the main language of its resources in the list, and set
# each flow's, Live Sync script's and knowledge base's own language_codes in Terraform: this resource
# does not push the list out to them the way the console's "Apply languages" does.
resource "acxd_workspace_languages" "this" {
  language_codes = ["en-US", "es-US", "fr-CA"]
}
