# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# The import id is the dataRequestId, not a server uuid: acxd_data_request's `id` is a
# copy of `data_request_id`.
#
# Import fills the typed `webhook` block, except for webhook shapes it does not model
# (flow-module, MCP, `provider`): those import verbatim into `webhook_json`, so their
# configuration is never lost. The service does not return header values, so set them
# again in your config (preferably as `value_wo`).
#
# The imported `webhook_json` is the service's full webhook, including defaults you may not
# have written, such as `sendContext = true`; declare them too, or expect a one-time in-place
# update on the first apply. `terraform plan -generate-config-out` writes `webhook_json` as
# null because it is sensitive, so fill it in by hand before planning.
terraform import acxd_data_request.get_policy exampleGetPolicy
