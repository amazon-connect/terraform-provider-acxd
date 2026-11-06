# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# The import id is the variable's `name`, not a server-assigned UUID: the SDK keys
# /sdk/context-variables by name and the resource's `id` simply mirrors `name`.
terraform import acxd_context_variable.customer_id customerId

# Note: GetContextVariable-by-name returns 403 (API Gateway's reply for an unmatched
# route), so the import hydrates from the LIST response instead. That is transparent here, but it
# is why an imported variable's `schema_json` comes back exactly as the service stores it rather
# than as you would have written it.
