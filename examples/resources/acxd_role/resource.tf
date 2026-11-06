# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# A role is a named set of permissions. Roles are TEAM-level — `/sdk/roles` is not nested under a
# workspace, and the same roles are visible from every workspace on the Connect instance. That makes
# them the one thing in this provider where `workspace_id` does not scope anything.
#
# Names are 3-36 characters matching ^[A-Za-z0-9 -]+$ — checked at plan time, because the service's
# 400 quotes the regex without saying which character offended. Note underscores are rejected:
# "read_only" fails, "read-only" and "read only" do not.
resource "acxd_role" "analytics_reader" {
  name        = "Analytics Reader"
  type        = "studio"
  description = "Read-only access to conversation analytics. Managed by Terraform."

  # A flat list, so you get a readable diff and plan-time validation of `effect`.
  # `data.acxd_role_permissions` lists every valid id — use it, because the ids are not
  # guessable and a wrong one is accepted silently. Two traps it saves you from:
  #
  # 1. Use the ids the role API returns: acxd_flow -> ds:*Flow, acxd_application ->
  # ds:*Application*, acxd_data_request -> ds:*DataRequest, acxd_slot_type -> ds:*SlotType.
  # The older ids (ds:CreateTree, ds:CreateBot, ds:CreateVariable, ...) are read back under
  # the new names, and Terraform fails the apply with "inconsistent result".
  # 2. Permission dependencies are checked when the role is USED, not when it is created:
  # the service accepts a role that lacks a permission another one depends on, and the
  # call that needs it fails later with 403 "... missing permission dependency." Test a
  # new role with a real call before handing it out.
  permissions = [
    { permission_id = "ds:ViewAnalytics", effect = "allow" },
    { permission_id = "ds:DeleteFlow", effect = "deny" }, # acxd_flow
  ]
}

# Roles with no permissions are legitimate, not a read failure — the built-in `ReadOnlyAnalyst`
# returns an empty list. Omit the attribute entirely rather than writing `permissions = []`.
resource "acxd_role" "placeholder" {
  name        = "Onboarding Placeholder"
  description = "Deliberately grants nothing until the permission set is agreed."
}
