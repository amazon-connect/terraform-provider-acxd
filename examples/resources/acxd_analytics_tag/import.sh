# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# The import id is the tag's `name`, not a server-assigned UUID: /sdk/analytics-tags is keyed by
# name and the resource's `id` mirrors it.
terraform import acxd_analytics_tag.resolved_first_contact resolvedFirstContact

# Note: this domain has no GET-by-id route (it answers 403 "Missing Authentication Token",
# which is API Gateway's reply for an unmatched route), so the import
# reads the tag out of the LIST response. Nothing extra is required of you; it just means an import
# of a name that does not exist fails as "not found" only when LIST itself succeeds.
