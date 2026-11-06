// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import "fmt"

// writeOnlyPairError enforces the rule shared by every `x` / `x_wo` pair: exactly one of the two is
// set, and `x_wo_version` only means something next to `x_wo`. Pass "" for a top-level pair, or a
// prefix such as "webhook.headers[0]." so the message names the attribute the user has to fix.
//
// The flags mean "set in config", with unknown counted as set: an unknown value is computed
// elsewhere in the same apply, not absent.
func writeOnlyPairError(prefix string, valueSet, valueWOSet, versionSet bool) error {
	switch {
	case valueSet && valueWOSet:
		return fmt.Errorf("set exactly one of `%svalue` and `%svalue_wo`, not both (prefer `%svalue_wo`: Terraform never stores it in state)", prefix, prefix, prefix)
	case !valueSet && !valueWOSet:
		return fmt.Errorf("one of `%svalue` or `%svalue_wo` must be set (prefer `%svalue_wo`, which needs Terraform 1.11 or later)", prefix, prefix, prefix)
	case versionSet && !valueWOSet:
		return fmt.Errorf("`%svalue_wo_version` only applies to `%svalue_wo`: it is how a new write-only value reaches the service", prefix, prefix)
	}
	return nil
}
