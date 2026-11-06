# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# The import id is the `roleId`. Find it with the roles listing — there is no name-based lookup:
#
#   curl -s "$ACXD_SDK_URL/sdk/roles" \
#     -H "x-api-key: $ACXD_SDK_API_TOKEN" -H "x-workspace-id: $ACXD_WORKSPACE_ID"
#
# Importing a BUILT-IN role is the practical way to discover valid `permission_id` values, since the
# permission catalogue has no data source yet: import it, then read `permissions` out of state.
terraform import acxd_role.analytics_reader 3b6ab705-01fd-4d87-a3c8-281963aa6063
