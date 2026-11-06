# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# `type` is the AnalyticsTagType enum: positive, negative or neutral. Both it and the 64-character
# cap on `description` are enforced at plan time, so a typo fails before the apply rather than as
# a mid-apply 400.
resource "acxd_analytics_tag" "resolved_first_contact" {
  name        = "resolvedFirstContact"
  type        = "positive"
  description = "Caller's issue was resolved without a transfer"
}
