# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Grant a machine identity a role that already exists — including the built-ins,
# which Terraform can never own.
data "acxd_role" "content_manager" {
  name = "Content Manager"
}

resource "acxd_programmatic_user" "ci" {
  name = "tf-ci"
  workspace_roles = [{
    workspace_id = acxd_workspace.main.id
    role_id      = data.acxd_role.content_manager.id
  }]
}

# Least privilege is only meaningful if you check it. Fail the plan if the role
# a CI identity is about to receive can delete flows.
check "ci_role_cannot_delete_flows" {
  assert {
    condition     = !contains(data.acxd_role.content_manager.permission_ids, "ds:DeleteFlow")
    error_message = "Role grants ds:DeleteFlow (acxd_flow deletion); not acceptable for CI."
  }
}
