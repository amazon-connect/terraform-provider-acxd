# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# The import id is the SERVER-ASSIGNED guardrail id, not the name — the provider falls back
# to the name only when a create response carries no id, so read the id off the console or a
# LIST call rather than assuming it equals `name`.
terraform import acxd_guardrail.outbound_pii 8f1c2b0e-5d3a-4a7e-9c11-6b2f4d8e0a35

# `rules` is deliberately not hydrated on import: the service enriches each rule with its own
# defaults and ordering, so mirroring it would fight the config forever. Expect the first plan
# after import to write your declared rules back.
