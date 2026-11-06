# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# The caller's team — which is an Amazon Connect **instance**. `team_id` is the instance ARN.
#
# The containment is team ⊃ workspace ⊃ application (agent). An API key is authorized at TEAM level,
# not per workspace, which is why one key reaches every workspace on the instance and `workspace_id`
# selects a working context rather than a boundary.
#
# There is nothing to look up by: GetTeam takes no arguments and there is one team per credential.
data "acxd_team" "current" {}

# Useful because the SDK exposes this nowhere else — GET /sdk/workspaces/{id} does NOT return teamId,
# so a workspace cannot otherwise be traced to the instance that owns it.
output "connect_instance_arn" {
  value = data.acxd_team.current.team_id
}

# `team_id` is typed as a plain string deliberately. The service's own API model declares it `UUIDv4` while the
# service returns an ARN; treating it as a string means that mismatch cannot break a plan.
output "connect_instance_id" {
  value = element(split("/", data.acxd_team.current.team_id), 1)
}
