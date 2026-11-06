# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# The import id is the `userId`. List them with:
#
#   curl -s "$ACXD_SDK_URL/sdk/programmatic-users" \
#     -H "x-api-key: $ACXD_SDK_API_TOKEN" -H "x-workspace-id: $ACXD_WORKSPACE_ID"
#
# After importing, check which union variant came back: an identity created in the console is very
# likely `account_role = "administrator"`, and adopting it under a config that declares
# `workspace_roles` would plan a privilege CHANGE rather than a no-op. Read the state first.
terraform import acxd_programmatic_user.ci db475024-94d5-4da9-9678-985f1cbedaf9
