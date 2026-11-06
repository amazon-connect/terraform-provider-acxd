# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Discovery. Summary fields only — the service's list response omits steps and api_key, so
# this cannot reconstruct a script. Pass an id to data.acxd_live_sync_script for that.
data "acxd_live_sync_scripts" "all" {}

# Grouping form (...) because names are not unique; a plain map comprehension would fail
# with "duplicate object key", the same way it does for applications.
locals {
  script_ids_by_name = { for s in data.acxd_live_sync_scripts.all.scripts : s.name => s.id... }
}

output "script_count" {
  value = length(data.acxd_live_sync_scripts.all.scripts)
}
