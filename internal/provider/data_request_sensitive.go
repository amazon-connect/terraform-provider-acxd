// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// acxd_data_request keeps the service's sensitivity flags through an update.
//
// The service stores whatever a PATCH leaves out as unset. A PATCH without the top-level
// `sensitive` stores false, and a webhook header sent without `sensitive` loses the flag (both
// measured live 2026-12-04, on 1.2.0, which sent neither). The top-level flag is now an attribute
// whose server value is adopted on read. Header flags are not refreshed into state, because Read
// never refreshes the typed `webhook` block, so Update copies each one the configuration leaves
// out from the service's current record instead.

// keepHeaderSensitivity copies `sensitive` from the current webhook's headers into the outgoing
// webhook's headers wherever the outgoing header leaves it out. Headers match by key, compared
// without regard to case as HTTP does, within the same scope: the webhook's own `headers`, or one
// environment's. Both arguments are the decoded webhook objects; anything else is left alone.
func keepHeaderSensitivity(out, current any) {
	o, ok := out.(map[string]any)
	if !ok {
		return
	}
	c, _ := current.(map[string]any)
	keepHeaderListSensitivity(o["headers"], c["headers"])
	oEnvs, _ := o["environments"].(map[string]any)
	cEnvs, _ := c["environments"].(map[string]any)
	for name, oe := range oEnvs {
		oEnv, _ := oe.(map[string]any)
		cEnv, _ := cEnvs[name].(map[string]any)
		if oEnv != nil {
			keepHeaderListSensitivity(oEnv["headers"], cEnv["headers"])
		}
	}
}

func keepHeaderListSensitivity(out, current any) {
	oHeaders, _ := out.([]any)
	cHeaders, _ := current.([]any)
	for _, oh := range oHeaders {
		h, ok := oh.(map[string]any)
		if !ok {
			continue
		}
		if _, set := h["sensitive"]; set {
			continue
		}
		key, _ := h["key"].(string)
		for _, ch := range cHeaders {
			cur, _ := ch.(map[string]any)
			if ck, _ := cur["key"].(string); ck != "" && strings.EqualFold(ck, key) {
				if v, ok := cur["sensitive"].(bool); ok {
					h["sensitive"] = v
				}
				break
			}
		}
	}
}

// planOmittedFlagAsFalse plans an omitted sensitivity flag as false on a create, including the
// create half of a replacement. The service stores a missing flag as false, so false is what the
// create produces. Planning it, instead of leaving it `(known after apply)`, makes a replacement
// that would drop the flag read `true -> false` in the plan. That matters most for a replacement
// Terraform forces by itself (`-replace`, `replace_triggered_by`, a taint): the provider is never
// told about those, so it cannot refuse them, only show them. acxd_flow does the same for its
// nested slot types (planFlowCreate).
func planOmittedFlagAsFalse(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse, attr string) {
	var cfg, planned types.Bool
	d := &resp.Diagnostics
	d.Append(req.Config.GetAttribute(ctx, path.Root(attr), &cfg)...)
	d.Append(resp.Plan.GetAttribute(ctx, path.Root(attr), &planned)...)
	if d.HasError() || !cfg.IsNull() || !planned.IsUnknown() {
		return
	}
	d.Append(resp.Plan.SetAttribute(ctx, path.Root(attr), types.BoolValue(false))...)
}

// keepSchemaSensitivity copies `isSensitive` from the current JSON Schema into the outgoing one
// wherever the outgoing node leaves it out. It walks both schemas together: object keys by name
// (`properties`, `items`, `$defs`, ...), array elements by position. The console writes
// `isSensitive` onto schema nodes, and the service stores a schema as sent, so without this an
// update that re-sends the configured schema would clear every mark set in the console. Read does
// not show such a mark either: it projects the service's schema onto the keys the configuration
// declares (refreshDeclaredJSON).
func keepSchemaSensitivity(out, current any) {
	switch o := out.(type) {
	case map[string]any:
		c, _ := current.(map[string]any)
		if c == nil {
			return
		}
		if _, set := o["isSensitive"]; !set {
			if v, ok := c["isSensitive"].(bool); ok {
				o["isSensitive"] = v
			}
		}
		for k, ov := range o {
			if k != "isSensitive" {
				keepSchemaSensitivity(ov, c[k])
			}
		}
	case []any:
		c, _ := current.([]any)
		for i := range o {
			if i < len(c) {
				keepSchemaSensitivity(o[i], c[i])
			}
		}
	}
}

// The replace guard: refuse a replacement that would silently turn the top-level flag off. A
// replacement creates the new data request from configuration alone, so with `sensitive` omitted
// the service stores false. Same reasoning, and the same limits, as acxd_slot_type's guard in
// slot_type_plan.go: only `workspace_id` forces a replacement here, and a replacement Terraform
// forces by itself never reaches this branch with a reason.

var _ resource.ResourceWithModifyPlan = &dataRequestResource{}

const dataRequestReplaceSensitiveSummary = "Replacing this data request would clear its sensitive flag"

func (r *dataRequestResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return // destroy
	}
	if req.State.Raw.IsNull() {
		planOmittedFlagAsFalse(ctx, req, resp, "sensitive") // a create, including the create half of a replacement
		return
	}
	for _, attr := range []string{"request_schema", "response_schema"} {
		refuseIgnoredClear(ctx, req, &resp.Diagnostics, attr, "data request",
			"To accept any object, set it to `jsonencode({ type = \"object\" })`.", "workspace_id")
	}
	var planWS, stateWS, id types.String
	var cfgSensitive, stateSensitive types.Bool
	d := &resp.Diagnostics
	d.Append(req.Plan.GetAttribute(ctx, path.Root("workspace_id"), &planWS)...)
	d.Append(req.State.GetAttribute(ctx, path.Root("workspace_id"), &stateWS)...)
	d.Append(req.State.GetAttribute(ctx, path.Root("data_request_id"), &id)...)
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
	d.AddAttributeError(path.Root("sensitive"), dataRequestReplaceSensitiveSummary, fmt.Sprintf(
		"This plan replaces data request %q, because a change to workspace_id cannot be made in place, "+
			"and a replacement creates the new data request from this configuration alone. The data "+
			"request is sensitive now, but the configuration does not set `sensitive`, so the new one "+
			"would not be. Set `sensitive = true` in this resource to keep it, or `sensitive = false` if "+
			"clearing it is intended. Header `sensitive` flags are also created from configuration "+
			"alone, so set them explicitly too.", id.ValueString()))
}
