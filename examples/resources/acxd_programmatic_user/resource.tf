# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# A machine identity for calling the ACXD SDK — the IAM-user equivalent.
#
# API tokens are SEPARATE objects that hang off this one, and this provider deliberately does not
# manage them: CreateApiToken returns its secret exactly once, so a Terraform resource would persist a
# live long-lived credential into state — and state usually lives in a shared bucket. Mint tokens out
# of band:
#
# POST /sdk/programmatic-users/{userId}/api-tokens (max 2 per user)
# GET /sdk/programmatic-users/{userId}/api-tokens (metadata only, never the secret)
# DELETE /sdk/programmatic-users/{userId}/api-tokens/{keyPrefix}

# LEAST PRIVILEGE — a custom role in one workspace. `role_id` takes an acxd_role id, so this is a real
# dependency edge: Terraform creates the role first and destroys it last.
resource "acxd_role" "ci_deployer" {
  name        = "CI Deployer"
  type        = "studio"
  description = "What the pipeline identity is allowed to do."
}

resource "acxd_programmatic_user" "ci" {
  name = "ci-pipeline"

  workspace_roles = [
    {
      # NB: this is the workspace the grant APPLIES to. It is not the resource's own top-level
      # `workspace_id`, which only says which workspace context the API request is made in.
      workspace_id = acxd_workspace.insurance.id
      role_id      = acxd_role.ci_deployer.id
    },
  ]
}

# A predefined role instead of a custom one — same shape, `role` rather than `role_id`.
resource "acxd_programmatic_user" "read_only_reporter" {
  name = "nightly-report"

  workspace_roles = [
    { workspace_id = acxd_workspace.insurance.id, role = "read-only" },
  ]
}

# ACCOUNT-WIDE — the blunt option. `administrator` is full access to EVERY workspace plus the
# account administration operations (users, roles, programmatic users, API tokens and
# workspaces), so prefer workspace_roles unless the identity genuinely needs that reach. Thirteen of
# the fifteen identities on the account we tested use this, which is worth knowing before you add a
# fourteenth.
resource "acxd_programmatic_user" "break_glass" {
  name         = "break-glass-admin"
  account_role = "administrator"
}

# `role_config` is a union, so exactly one of `account_role` / `workspace_roles` may be set. Both, or
# neither, fails at PLAN time rather than mid-apply — a half-made machine account with the wrong reach
# is a security problem, not an inconvenience.
