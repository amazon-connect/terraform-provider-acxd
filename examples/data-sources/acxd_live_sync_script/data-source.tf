# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# One script's full shape, including its steps. Use this rather than the plural form when
# you need the body: the service's list response omits steps entirely.
data "acxd_live_sync_script" "existing" {
  id = "3f1c2d3e-4a5b-4c6d-8e9f-0a1b2c3d4e5f"
}

# steps_json is a document here, though it is typed on the resource — a data source is
# read-only, so there is no plan-time validation to buy by typing it.
output "step_count" {
  value = length(jsondecode(data.acxd_live_sync_script.existing.steps_json))
}

# api_key is deliberately NOT exposed by the data source: reading someone else's script
# should not hand over the key to it.
