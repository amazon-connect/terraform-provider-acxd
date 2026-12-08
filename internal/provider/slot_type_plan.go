// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// acxd_slot_type's replace guard: refuse a replacement that would silently turn redaction off.
//
// A replacement creates the new slot type from configuration alone. With `sensitive` omitted, the
// create sends no value, the service stores false, and a slot type that was sensitive, because the
// console or an import set it, comes back unredacted. The plan shows only `(known after apply)`.
// acxd_flow refuses the same case for its nested slot_types (flowReplaceGuard), and this is that
// guard for the standalone resource.
//
// Only `workspace_id` forces replacement here. Terraform plans a replacement as two calls, the first
// with the prior state and the create half with none, so the first is the only place the current
// value is visible. A replacement Terraform forces with no change to the resource (`-replace`,
// `replace_triggered_by`, or a tainted resource) never reaches this branch with a reason, and the
// provider cannot refuse it; the attribute description tells such configurations to set
// `sensitive` explicitly.

var _ resource.ResourceWithModifyPlan = &slotTypeResource{}

const slotTypeReplaceRedactionSummary = "Replacing this slot type would turn its redaction off"

func (r *slotTypeResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return // destroy
	}
	if req.State.Raw.IsNull() {
		planOmittedFlagAsFalse(ctx, req, resp, "sensitive") // a create, including the create half of a replacement
		return
	}
	var planWS, stateWS, id types.String
	var cfgSensitive, stateSensitive types.Bool
	d := &resp.Diagnostics
	d.Append(req.Plan.GetAttribute(ctx, path.Root("workspace_id"), &planWS)...)
	d.Append(req.State.GetAttribute(ctx, path.Root("workspace_id"), &stateWS)...)
	d.Append(req.State.GetAttribute(ctx, path.Root("slot_type_id"), &id)...)
	d.Append(req.Config.GetAttribute(ctx, path.Root("sensitive"), &cfgSensitive)...)
	d.Append(req.State.GetAttribute(ctx, path.Root("sensitive"), &stateSensitive)...)
	if d.HasError() {
		return
	}
	// Mirrors RequiresReplace plus core's filter: an unknown workspace cannot be shown equal.
	replacing := planWS.IsUnknown() || !planWS.Equal(stateWS)
	if !replacing || !cfgSensitive.IsNull() || !isKnown(stateSensitive) || !stateSensitive.ValueBool() {
		return
	}
	d.AddAttributeError(path.Root("sensitive"), slotTypeReplaceRedactionSummary, fmt.Sprintf(
		"This plan replaces slot type %q, because a change to workspace_id cannot be made in place, "+
			"and a replacement creates the new slot type from this configuration alone. The slot type "+
			"is sensitive now, so values captured into it are redacted, but the configuration does "+
			"not set `sensitive`, so the new one would not be. Set `sensitive = true` in this resource "+
			"to keep redaction, or `sensitive = false` if turning it off is intended.", id.ValueString()))
}
