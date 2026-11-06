# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# The import id is the natural flowId, not a server uuid: acxd_flow's `id` is a copy of
# `flow_id`.
#
# Import fills `nodes_json`, `slot_types`, `untrained`, `main_language_code`,
# `language_codes` and `ai_description` from the API, so the first plan after an import is
# empty instead of a replace of a live flow.
#
# Before the first replacing change (any `nodes_json` or `slot_types` edit), declare
# `ai_description` and `language_codes`, plus `untrained` and `main_language_code` when they
# differ from the defaults. A replacement re-creates the flow from configuration alone, and
# a plan that would drop them fails and prints the lines to add. Declare them before adding
# `replace_triggered_by` as well: a replacement it triggers is not checked, and drops them.
# With an `import` block, `terraform plan -generate-config-out` writes them for you.
terraform import acxd_flow.authenticate exampleAuthenticateUser
