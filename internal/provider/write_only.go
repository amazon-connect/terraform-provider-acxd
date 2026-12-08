// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/attr"
)

// writeOnlyPairError enforces the rule shared by every `x` / `x_wo` pair: exactly one of the two is
// set, and `x_wo_version` only means something next to `x_wo`. Pass "" for a top-level pair, or a
// prefix such as "webhook.headers[0]." so the message names the attribute the user has to fix.
//
// The flags mean "set in config". Callers skip the check while any of the three is unknown
// (anyUnknown), since an unknown value can still turn out null.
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

// anyUnknown reports whether any of the values is unknown. An exactly-one or mutually-exclusive check
// between attributes runs only when none of them is: an unknown value can still turn out null, so
// counting it as set rejects a configuration that resolves to exactly one, and counting it as unset
// rejects one that resolves to both being fine. `x = cond ? null : {...}` from a module input is
// unknown during `terraform validate` whichever way `cond` goes. Apply enforces the same rules again
// with the values known.
func anyUnknown(vals ...attr.Value) bool {
	for _, v := range vals {
		if v != nil && v.IsUnknown() {
			return true
		}
	}
	return false
}
