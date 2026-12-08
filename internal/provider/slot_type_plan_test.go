// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// Terraform-free guard for the slot type replace guard, so CI runs it.
func slotTypeRaw(t *testing.T, ws string, sensitive any) (tfsdk.Plan, tfsdk.State, tfsdk.Config) {
	t.Helper()
	ctx := context.Background()
	var sresp resource.SchemaResponse
	(&slotTypeResource{}).Schema(ctx, resource.SchemaRequest{}, &sresp)
	objT := sresp.Schema.Type().TerraformType(ctx).(tftypes.Object)
	mk := func(ws string, sens any) tftypes.Value {
		vals := map[string]tftypes.Value{}
		for name, at := range objT.AttributeTypes {
			vals[name] = tftypes.NewValue(at, nil)
		}
		vals["slot_type_id"] = tftypes.NewValue(tftypes.String, "zzunit")
		vals["workspace_id"] = tftypes.NewValue(tftypes.String, ws)
		vals["sensitive"] = tftypes.NewValue(tftypes.Bool, sens)
		return tftypes.NewValue(objT, vals)
	}
	return tfsdk.Plan{Schema: sresp.Schema, Raw: mk(ws, true)},
		tfsdk.State{Schema: sresp.Schema, Raw: mk("w1", true)},
		tfsdk.Config{Schema: sresp.Schema, Raw: mk(ws, sensitive)}
}

func runSlotTypeModifyPlan(t *testing.T, ws string, cfgSensitive any) string {
	t.Helper()
	plan, state, cfg := slotTypeRaw(t, ws, cfgSensitive)
	resp := resource.ModifyPlanResponse{Plan: plan}
	(&slotTypeResource{}).ModifyPlan(context.Background(), resource.ModifyPlanRequest{Plan: plan, State: state, Config: cfg}, &resp)
	var b strings.Builder
	for _, d := range resp.Diagnostics {
		b.WriteString(d.Summary() + "\n")
	}
	return b.String()
}

func TestSlotTypeModifyPlan_ReplaceGuard(t *testing.T) {
	if got := runSlotTypeModifyPlan(t, "w2", nil); !strings.Contains(got, slotTypeReplaceRedactionSummary) {
		t.Fatalf("a workspace change with sensitive omitted on a sensitive slot type must be refused, got %q", got)
	}
	if got := runSlotTypeModifyPlan(t, "w2", true); got != "" {
		t.Fatalf("an explicit sensitive must let the replacement through, got %q", got)
	}
	if got := runSlotTypeModifyPlan(t, "w1", nil); got != "" {
		t.Fatalf("an in-place update must not trip the replace guard, got %q", got)
	}
}
