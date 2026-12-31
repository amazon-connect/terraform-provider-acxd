# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# The import id is the dataRequestId, not a server uuid: acxd_data_request's `id` is a
# copy of `data_request_id`.
#
# Import fills the typed `webhook` block, except for flow-module and MCP webhooks and any
# webhook carrying a field the typed block does not model, such as `provider`. Those import
# verbatim into `webhook_json` so their configuration is never lost. The typed block does
# model flow-module through `flow_module` and `flow_module_environments`, so after importing
# one you can move its configuration there. Import does not bring header values into state, so set
# them again in your config (preferably as `value_wo`). A reference is imported when it has the form
# `{name:NLX.Secret}`, `{name:NLX.Context}`, `{System.name:NLX.System}` or
# `{request.path:NLX.Variable}`. The service does not return the short forms `{Context.name}` and
# `{System.name}`, so set those again too, or write them in the longer form.
#
# The imported `webhook_json` is the service's full webhook, including defaults you may not
# have written, such as `sendContext = true`; declare them too, or expect a one-time in-place
# update on the first apply. `terraform plan -generate-config-out` writes `webhook_json` as
# null because it is sensitive, so fill it in by hand before planning.
terraform import acxd_data_request.get_policy exampleGetPolicy
