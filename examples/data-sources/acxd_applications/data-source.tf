# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Discovery, and the escape hatch for two pre-GA failure modes: GET-by-id 400s on
# a valid UUID, and several applications can carry the same name. Summary fields only —
# ListApplications returns ApplicationSummary, which omits `settings` and `flows`; use
# `data.acxd_application` for one application's full shape.
data "acxd_applications" "all" {}

# Grouping form (`...`) on purpose: names are not unique, and a plain map comprehension
# would fail with "duplicate object key". Duplicate identically named shells are a known
# artifact of CreateApplication returning 500 after it had already succeeded.
locals {
  application_ids_by_name = { for a in data.acxd_applications.all.applications : a.name => a.id... }
}

# `data.acxd_application` errors on an ambiguous name instead of guessing, so inspect the
# candidates here and pass the live UUID back in as `id`.
output "ambiguous_application_names" {
  value = { for name, ids in local.application_ids_by_name : name => ids if length(ids) > 1 }
}

# The list is empty rather than null on an empty workspace, so `length` and `for_each` work
# without a null guard. Entries are sorted by name then id, so the ordering is stable
# across runs even with duplicate names.
output "application_count" {
  value = length(data.acxd_applications.all.applications)
}
