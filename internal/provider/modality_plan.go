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

// acxd_modality's replace guard, the twin of acxd_slot_type's (slot_type_plan.go): a replacement
// creates the new modality from configuration alone, so with `is_sensitive` omitted a sensitive
// modality would come back not sensitive. `modality_id` and `workspace_id` force replacement. As
// there, a replacement Terraform forces by itself never reaches this branch with a reason.

var _ resource.ResourceWithModifyPlan = &modalityResource{}

const modalityReplaceSensitiveSummary = "Replacing this modality would turn is_sensitive off"

func (r *modalityResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return // destroy
	}
	if req.State.Raw.IsNull() {
		planOmittedFlagAsFalse(ctx, req, resp, "is_sensitive") // a create, including the create half of a replacement
		return
	}
	var planWS, stateWS, planID, stateID types.String
	var cfgSensitive, stateSensitive types.Bool
	d := &resp.Diagnostics
	d.Append(req.Plan.GetAttribute(ctx, path.Root("workspace_id"), &planWS)...)
	d.Append(req.State.GetAttribute(ctx, path.Root("workspace_id"), &stateWS)...)
	d.Append(req.Plan.GetAttribute(ctx, path.Root("modality_id"), &planID)...)
	d.Append(req.State.GetAttribute(ctx, path.Root("modality_id"), &stateID)...)
	d.Append(req.Config.GetAttribute(ctx, path.Root("is_sensitive"), &cfgSensitive)...)
	d.Append(req.State.GetAttribute(ctx, path.Root("is_sensitive"), &stateSensitive)...)
	if d.HasError() {
		return
	}
	var reasons []string
	if planID.IsUnknown() || !planID.Equal(stateID) {
		reasons = append(reasons, "modality_id")
	}
	if planWS.IsUnknown() || !planWS.Equal(stateWS) {
		reasons = append(reasons, "workspace_id")
	}
	if len(reasons) == 0 || !cfgSensitive.IsNull() || !isKnown(stateSensitive) || !stateSensitive.ValueBool() {
		return
	}
	d.AddAttributeError(path.Root("is_sensitive"), modalityReplaceSensitiveSummary, fmt.Sprintf(
		"This plan replaces modality %q, because a change to %s cannot be made in place, and a "+
			"replacement creates the new modality from this configuration alone. The modality is "+
			"sensitive now, but the configuration does not set `is_sensitive`, so the new one would not "+
			"be. Set `is_sensitive = true` in this resource to keep it, or `is_sensitive = false` if "+
			"turning it off is intended.", stateID.ValueString(), joinAttrNames(reasons)))
}
