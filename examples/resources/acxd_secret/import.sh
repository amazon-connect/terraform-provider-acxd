# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# The import id is the secret NAME, not a server-assigned id.
terraform import acxd_secret.policy_api policyApiKey

# `value` is NOT imported: the provider does not read secretValue back, so the imported resource has a
# null value and the provider warns about it. `value` is Required, so the next plan cannot run
# until you supply one — and whatever you supply is what gets written over the live secret.
# Put the REAL value in config, not a placeholder.
