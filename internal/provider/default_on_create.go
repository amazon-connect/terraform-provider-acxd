// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// defaultOnCreate plans a value for an Optional+Computed string the configuration omits, but only on
// create. A framework Default is re-applied on every plan where the config is silent, so it would
// overwrite a value the console or an import set; this one leaves an existing object's value alone
// (pair it with UseStateForUnknown for that), and the default shows in the plan of a new object.
func defaultOnCreate(value string) planmodifier.String { return defaultOnCreateModifier{value: value} }

type defaultOnCreateModifier struct{ value string }

func (d defaultOnCreateModifier) Description(_ context.Context) string {
	return "defaults to " + d.value + " when the resource is created"
}

func (d defaultOnCreateModifier) MarkdownDescription(ctx context.Context) string {
	return d.Description(ctx)
}

func (d defaultOnCreateModifier) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if !req.State.Raw.IsNull() || !req.ConfigValue.IsNull() {
		return
	}
	resp.PlanValue = types.StringValue(d.value)
}
