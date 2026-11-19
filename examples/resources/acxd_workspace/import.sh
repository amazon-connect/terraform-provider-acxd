# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# The import id is the workspace UUID — the same value the provider's `workspace_id` argument and the
# `x-workspace-id` header take.
#
# Where to find it: the console's workspaces view reports it as `applicationId` on the workspace
# record. That field name is a collision, not a mistake on your part — at the console's API layer
# `applications` IS the workspace collection, while the SDK has a separate `applications` collection
# for conversational applications. If you have any workspace id already, `data.acxd_workspaces` lists the rest.
terraform import acxd_workspace.team_sandbox d4c3b2a1-b32d-4eb9-b4c7-fabad148899a
