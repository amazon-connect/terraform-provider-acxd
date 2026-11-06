# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# COMPOSITE import id: "<applicationId>/<buildId>", both server UUIDs. A build only exists under an
# application and GetApplicationBuild needs both halves, so a bare build id is rejected. Exactly
# two parts — neither id contains a slash.
terraform import acxd_application_build.v db4221ff-7176-48bc-881b-dd938884c25c/2f1c9a03-6d5e-4b7a-8c91-3e4d5f6a7b8c

# `version` is hydrated from the API on import, because it is ForceNew and a null version against a
# config that declares one would plan to REPLACE a live build.
#
# `content_hash` cannot be: it is a Terraform-side trigger the service never stores, so it imports
# as null and the first plan wants to set it — which, being ForceNew, creates a new build. There is
# no DeleteApplicationBuild operation, so the imported record simply stays. If all you need is a
# deployment that keeps pointing at an existing build, pass that build id to the deployment
# directly rather than importing the build.
