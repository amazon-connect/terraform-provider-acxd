# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# The import id is the server-assigned applicationId (a UUID), NOT the application name. Read it
# from the acxd_application data source or `GET /sdk/applications`.
terraform import acxd_application.insurance db4221ff-7176-48bc-881b-dd938884c25c

# How much an import brings back depends on the deployment. Where GET /sdk/applications/{id}
# answers 400 "name is not in the expected format." for EVERY application — its path validator
# checks the id against a name pattern and rejects the UUID that ListApplications itself returns
#. The provider falls back to LIST-and-filter, and that summary carries only
# `name` and `description`: `settings` and `flow_ids` cannot be read from it.
#
# So the first plan after import shows your `settings` and `flow_ids` as additions, and applying
# it PATCHes exactly what your configuration declares onto the live application. Make the configuration
# match what is deployed before that apply, or it will detach flows nobody asked it to.
