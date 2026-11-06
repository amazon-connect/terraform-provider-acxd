# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# The catalogue of permission ids acxd_role accepts. `type` defaults to "studio",
# which is the only value that returns a catalogue today.
data "acxd_role_permissions" "all" {}

# TWO NAMINGS, AS OF 2026-10. This catalogue still lists the service's older ids for
# flows, applications, data requests, slot types, modalities and live sync scripts. The
# role API reads roles back with newer ids, so acxd_role must use those:
#
# acxd_flow -> ds:*Flow (catalogue: ds:*Tree, ds:*Intent)
# acxd_application -> ds:*Application* (catalogue: ds:*Bot*)
# acxd_data_request -> ds:*DataRequest (catalogue: ds:*Variable)
# acxd_slot_type -> ds:*SlotType (catalogue: ds:*Slot)
#
# Knowledge bases, guardrails, secrets and analytics have the same ids in both.
resource "acxd_role" "content_author" {
  name        = "tf content author"
  type        = "studio"
  description = "Can author flows and the data requests they call."

  permissions = [
    { permission_id = "ds:CreateFlow", effect = "allow" },        # acxd_flow
    { permission_id = "ds:UpdateFlow", effect = "allow" },        # acxd_flow
    { permission_id = "ds:CreateDataRequest", effect = "allow" }, # acxd_data_request
    # Some permissions depend on others, and the service only checks that when the role
    # is used (403 "... missing permission dependency."). Test the role with a real call.
  ]
}

# What can be granted over knowledge bases?
# NOTE the casing: the category is `knowledgebases` (all lower), while its siblings are
# `knowledgebaseArticles` and `knowledgebaseDocuments`. The API is not consistent here, so
# check against `categories` rather than guessing — a wrong id yields an empty list, silently.
output "knowledge_base_permissions" {
  value = [
    for p in data.acxd_role_permissions.all.permissions :
    "${p.permission_id} (${p.subcategory_id}) — ${p.description}"
    if p.category_id == "knowledgebases"
  ]
}
