# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# COMPOSITE import id: "<applicationId>/<deploymentId>", both server UUIDs. A deployment only
# exists under an application and its GET path needs both halves, so a bare deployment id is
# rejected. Exactly two parts — neither id contains a slash.
terraform import acxd_application_deployment.development db4221ff-7176-48bc-881b-dd938884c25c/7b3e5d21-9f4c-4a80-b6d2-1c8e0f5a4b39

# `build_id`, `environment` and `language_codes` are all hydrated from the API on import, so an
# imported deployment is a faithful snapshot and the first plan is empty when the configuration
# agrees with what is deployed. That matters most for `environment`: it is ForceNew and Delete
# really deletes, so a null value would plan to replace a live deployment.
#
# Importing is also the way out of "exceeded the limit of deployments items" on a create — one
# record per (application, environment) means a second create into the same environment can never
# succeed. Import the record, then change `build_id` to roll it forward in place.
