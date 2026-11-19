# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Reads ONE workspace. Prefer this over filtering data.acxd_workspaces: the plural
# lists every workspace the key can reach — 53 on the instance tested, most created
# by other people — and names are not unique. Here a duplicate name is an ERROR, because
# silently picking one could deploy an application into a colleague's workspace.
data "acxd_workspace" "insurance" {
  name = "example-insurance"
}

# Note `workspace_id` is the request CONTEXT and `id` is the workspace looked up.
# They need not be the same, which is what makes cross-workspace reads possible.
output "insurance_workspace_id" {
  value = data.acxd_workspace.insurance.id
}
