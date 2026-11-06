// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// Regression locks for the two bugs that let a flow's `slot_types` be silently dropped.
//
// Both were found by USING the provider, not by reading it, and the symptom was the worst kind:
// `terraform apply` printed "Modifications complete", state recorded the new declarations, the
// service received nothing, and every subsequent `plan` said "No changes". Downstream, the
// `user_choice` elicitation that needed those slots could not capture, could not await input, and
// escalated every conversation — a bug three layers away from its cause.
//
//	live evidence,:
// state: slot_types = [{ name = "tfpExampleMainIntent", ... }]
// server: GET /sdk/flows/tfpExampleMainMenu -> "slotTypes": null
// plan: No changes

// BUG 1 — listRequiresReplace treated a null ATTRIBUTE as "this is a create".
//
// It is not. An existing resource whose optional list was never set also has a null StateValue, and
// flowResource.Update deliberately never sends slot_types (sending nodes corrupts the build tree).
// So null → non-null planned in place and was dropped on the floor.
func TestListRequiresReplace_NullToValueOnExistingResource(t *testing.T) {
	listType := tftypes.List{ElementType: tftypes.String}
	objType := tftypes.Object{AttributeTypes: map[string]tftypes.Type{"slot_types": listType}}

	nonNullObj := tftypes.NewValue(objType, map[string]tftypes.Value{
		"slot_types": tftypes.NewValue(listType, nil), // the ATTRIBUTE is null…
	}) // …but the OBJECT is not: this is an existing resource.

	planned, diags := types.ListValue(types.StringType, []attr.Value{types.StringValue("a")})
	if diags.HasError() {
		t.Fatal(diags)
	}

	tests := []struct {
		name        string
		state       tftypes.Value
		plan        tftypes.Value
		stateValue  types.List
		planValue   types.List
		wantReplace bool
	}{
		{
			// THE BUG. Adding slot_types to a flow that had none.
			name:        "existing resource, attribute null -> value: MUST replace",
			state:       nonNullObj,
			plan:        nonNullObj,
			stateValue:  types.ListNull(types.StringType),
			planValue:   planned,
			wantReplace: true,
		},
		{
			name:        "create: whole state object null, must NOT replace",
			state:       tftypes.NewValue(objType, nil),
			plan:        nonNullObj,
			stateValue:  types.ListNull(types.StringType),
			planValue:   planned,
			wantReplace: false,
		},
		{
			name:        "destroy: whole plan object null, must NOT replace",
			state:       nonNullObj,
			plan:        tftypes.NewValue(objType, nil),
			stateValue:  planned,
			planValue:   types.ListNull(types.StringType),
			wantReplace: false,
		},
		{
			name:        "value -> same value: no replace",
			state:       nonNullObj,
			plan:        nonNullObj,
			stateValue:  planned,
			planValue:   planned,
			wantReplace: false,
		},
		{
			name:        "value -> unknown: no replace (nothing decided yet)",
			state:       nonNullObj,
			plan:        nonNullObj,
			stateValue:  planned,
			planValue:   types.ListUnknown(types.StringType),
			wantReplace: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := planmodifier.ListRequest{
				State:      tfsdk.State{Raw: tt.state},
				Plan:       tfsdk.Plan{Raw: tt.plan},
				StateValue: tt.stateValue,
				PlanValue:  tt.planValue,
			}
			var resp planmodifier.ListResponse
			listRequiresReplace{}.PlanModifyList(t.Context(), req, &resp)
			if resp.RequiresReplace != tt.wantReplace {
				t.Errorf("RequiresReplace = %v, want %v", resp.RequiresReplace, tt.wantReplace)
			}
		})
	}
}

// BUG 2 — Read could not contradict a wrong slot_types already in state.
//
// The old code hydrated only when the model had none (`len(m.SlotTypes) == 0`) and only on the
// import path, and it type-asserted the response to []any — which fails on an explicit null. So a
// server reporting "this flow has no slot declarations" could never clear a stale state value.
func TestRefreshSlotTypes(t *testing.T) {
	populated := []slotTypeModel{{
		Name:      types.StringValue("tfpExampleMainIntent"),
		Type:      types.StringValue("tfpExampleMainIntent"),
		Sensitive: types.BoolValue(false),
	}}

	t.Run("explicit null CLEARS a stale state value", func(t *testing.T) {
		m := flowModel{SlotTypes: populated}
		m.refreshSlotTypes(map[string]any{"slotTypes": nil})
		if m.SlotTypes != nil {
			t.Errorf("SlotTypes = %v, want nil. This is the live case: state claimed a declaration "+
				"the service never received, and plan stayed clean forever", m.SlotTypes)
		}
	})

	t.Run("empty list also clears", func(t *testing.T) {
		m := flowModel{SlotTypes: populated}
		m.refreshSlotTypes(map[string]any{"slotTypes": []any{}})
		if m.SlotTypes != nil {
			t.Errorf("SlotTypes = %v, want nil (null, not [], so it matches an absent config block)", m.SlotTypes)
		}
	})

	t.Run("absent key leaves state alone", func(t *testing.T) {
		m := flowModel{SlotTypes: populated}
		m.refreshSlotTypes(map[string]any{"description": "x"})
		if len(m.SlotTypes) != 1 {
			t.Errorf("SlotTypes = %v; a response that does not mention slotTypes must not be read "+
				"as \"there are none\"", m.SlotTypes)
		}
	})

	t.Run("server value REPLACES rather than appends", func(t *testing.T) {
		m := flowModel{SlotTypes: populated}
		m.refreshSlotTypes(map[string]any{"slotTypes": []any{
			map[string]any{"name": "a", "type": "NLX.AlphaNumeric", "sensitive": true},
		}})
		if len(m.SlotTypes) != 1 {
			t.Fatalf("got %d slot types, want 1 — the old code appended, which duplicated on every read", len(m.SlotTypes))
		}
		got := m.SlotTypes[0]
		if got.Name.ValueString() != "a" || got.Type.ValueString() != "NLX.AlphaNumeric" || !got.Sensitive.ValueBool() {
			t.Errorf("hydrated %+v", got)
		}
	})

	t.Run("malformed members are skipped, not fatal", func(t *testing.T) {
		m := flowModel{}
		m.refreshSlotTypes(map[string]any{"slotTypes": []any{
			"not-an-object",
			map[string]any{"name": "ok", "type": "NLX.Text"},
		}})
		if len(m.SlotTypes) != 1 || m.SlotTypes[0].Name.ValueString() != "ok" {
			t.Errorf("SlotTypes = %v", m.SlotTypes)
		}
	})
}
