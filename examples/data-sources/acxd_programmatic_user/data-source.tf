# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# An audit read, not a reference lookup — nothing in a configuration takes a user id.
# Its value is catching privilege drift on a machine identity.
data "acxd_programmatic_user" "ci" {
  name = "ci-deployer"
}

# roleConfig is a union: account_role is null when the identity is scoped by
# workspace_roles_json instead. So this asserts "has NOT been widened to admin".
check "ci_identity_is_still_scoped" {
  assert {
    condition     = data.acxd_programmatic_user.ci.account_role == null
    error_message = "ci-deployer has been given account-wide administrator access out of band."
  }
}

# API tokens are deliberately not exposed; reading them would put a credential in state.
