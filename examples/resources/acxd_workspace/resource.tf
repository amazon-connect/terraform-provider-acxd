# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# A workspace is the tenancy boundary every other acxd_* resource lives inside. Creating one needs
# nothing but an API token and a region.
#
# `POST /sdk/workspaces` is team-scoped, so no existing workspace is required. It used to be: the SDK
# front door demanded `x-workspace-id` on every /sdk/* route including workspace creation, which made
# the first workspace impossible to create with an API key. That is fixed. The workspace-scoped
# collections — flows, applications, secrets and so on — still require the header, which is correct.
#
# Names are NOT unique, and `^[A-Za-z0-9 ,.'-]+$` excludes underscores. Both are checked at plan
# time, because the service's 400 quotes the regex without naming the offending character.
resource "acxd_workspace" "team_sandbox" {
  name = "Team Sandbox"
  tags = ["team-cx", "sandbox"]
}

# POPULATE IT IN THE SAME APPLY. Set `workspace_id` on the RESOURCES, not on the provider block:
# every acxd_* resource takes its own, so this is an ordinary dependency edge. Terraform creates the
# workspace first, populates it, and on destroy removes it last.
resource "acxd_application" "assistant" {
  workspace_id = acxd_workspace.team_sandbox.id
  name         = "assistant"

  settings = {
    language_codes = ["en-US"]
  }
}

resource "acxd_flow" "welcome" {
  workspace_id       = acxd_workspace.team_sandbox.id
  flow_id            = "welcome"
  description        = "Greets the caller."
  main_language_code = "en-US"
  nodes_json         = jsonencode([])
}

# WHAT DOES NOT WORK, and why the per-resource form above exists at all: a PROVIDER BLOCK cannot take
# its workspace_id from this resource. Terraform forbids provider configuration that depends on a
# managed resource's computed attribute, and referencing an acxd_* resource from the acxd provider
# block is a graph cycle:
#
#     Error: Invalid provider configuration
#     Provider "acxd" depends on resource attributes ... cannot be determined until apply.
#
#     Cycle: acxd_workspace.team_sandbox, provider["amazon-connect/acxd"]
#
# Do not try to work around that with `-target`: it makes the dependency invisible without removing
# it. Set workspace_id per resource instead, as above.
#
# Note this resource also accepts a `workspace_id` of its own. It is DEPRECATED and ignored — a
# leftover from when creating a workspace required an existing one. Leave it unset.

# Worth knowing if you split across root modules anyway (for blast radius, not because you must):
output "team_sandbox_workspace_id" {
  value       = acxd_workspace.team_sandbox.id
  description = "The new workspace's id, for consumers outside this module."
}
