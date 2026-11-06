# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Looks up workspace ids by name, so an id need not be pasted between root modules by hand.
#
# READ THE FILTER BELOW BEFORE COPYING THIS. This lists every workspace the API key can reach, not
# just the one the provider is configured against — 53 of them on the account this was written
# against, most created by other people on the same instance. An unfiltered `for_each` would target other
# people's tenancies.
data "acxd_workspaces" "all" {}

# Names are not unique, so match on the count rather than taking the first element. `one()` returns
# null for an empty list and ERRORS for more than one, which is the behaviour you want here: a silent
# wrong workspace is far worse than a failed plan.
locals {
  sandbox_workspace_id = one([
    for w in data.acxd_workspaces.all.workspaces : w.id if w.name == "Team Sandbox"
  ])
}

# This needs no workspace_id of its own — `GET /sdk/workspaces` is team-scoped and answers with a
# token alone, so it can be used to discover one. Terraform permits a provider block to depend on a
# data source (unlike a managed resource), so it can feed one; filter by name if you do, because the
# list spans other teams' workspaces.
output "workspace_names" {
  value = [for w in data.acxd_workspaces.all.workspaces : w.name]
}
