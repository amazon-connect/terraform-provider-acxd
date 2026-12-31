// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// A guardrail's `fallbackBehavior`: what the application does when a check fails or times out, so there
// is no verdict. Measured live 2026-12-31:
//   - a PATCH without it keeps it; `{}` and null both clear it;
//   - a PATCH with it replaces it whole, so one that leaves out stateModifications erases them. The
//     attribute therefore sets every field once declared, and the plan shows what it removes;
//   - `routeToFlow` with no flowId is accepted and stored. The developer guide says flowId is required
//     then, so the provider refuses it at plan time.

// guardrailFallbackTypes is the FallbackBehaviorType enum.
var guardrailFallbackTypes = []string{"continue", "routeToFlow"}

var guardrailFallbackAttrTypes = map[string]attr.Type{
	"type":                     types.StringType,
	"flow_id":                  types.StringType,
	"state_modifications_json": types.StringType,
}

func guardrailFallbackSchema() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional:      true,
		Computed:      true,
		PlanModifiers: []planmodifier.Object{objectplanmodifier.UseStateForUnknown()},
		MarkdownDescription: "What the application does when a check fails or times out, so the guardrail cannot tell whether the " +
			"message breaks a rule. Without one, the message goes through as if no rule had matched. Changed in place, refreshed " +
			"on read and filled in by `terraform import`. Omit it to leave the current fallback alone, including one set in the " +
			"console. Once declared, it sets all three fields: one it leaves out is removed. To go back to the default, set " +
			"`type = \"continue\"`. A replacement (a `workspace_id` change) creates the guardrail from configuration alone. See " +
			"[Configuring fallback behavior](https://docs.aws.amazon.com/connect/latest/adminguide/acxd-guardrails.html).",
		Attributes: map[string]schema.Attribute{
			"type": schema.StringAttribute{
				Required:   true,
				Validators: []validator.String{stringOneOf(guardrailFallbackTypes...)},
				MarkdownDescription: "`continue` sends the message unchanged. `routeToFlow` does not send it and redirects the " +
					"conversation to `flow_id`.",
			},
			"flow_id": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "The flow to redirect to. Required with `routeToFlow`, for example `acxd_flow.check_failed.flow_id`. " +
					"An `output` guardrail also checks the messages of that flow, so while the check keeps failing it redirects again: " +
					"turn output guardrails off in `state_modifications_json` to prevent that.",
			},
			"state_modifications_json": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "What to change in the conversation state every time the check fails, with either `type`, as a JSON " +
					"array (`stateModifications` in the API), for example `jsonencode([{ type = \"context\", name = \"checkFailed\", " +
					"modification = \"set\", value = { type = \"constant\", value = true } }])`.",
				PlanModifiers: []planmodifier.String{jsonSemanticEquality{}},
				Validators:    []validator.String{jsonArrayString{}},
			},
		},
	}
}

// guardrailFallbackToWire is `fallbackBehavior` as the API takes it, or nil when not set.
func guardrailFallbackToWire(o types.Object) (map[string]any, error) {
	if !isKnown(o) {
		return nil, nil
	}
	str := func(name string) string {
		s, _ := o.Attributes()[name].(types.String)
		return s.ValueString() // "" when null or unknown
	}
	out := map[string]any{"type": str("type")}
	if f := str("flow_id"); f != "" {
		out["flowId"] = f
	}
	if raw := str("state_modifications_json"); raw != "" {
		var mods []any
		if err := json.Unmarshal([]byte(raw), &mods); err != nil {
			return nil, fmt.Errorf("fallback_behavior.state_modifications_json is not a JSON array: %w", err)
		}
		out["stateModifications"] = mods
	}
	return out, nil
}

// guardrailFallbackFromWire settles `fallback_behavior` from a guardrail record. None, or the `{}` a clear
// leaves behind, reads as null. A prior value that means the same is kept as written: "" for an absent
// flow, and any formatting of the same JSON.
func guardrailFallbackFromWire(prior types.Object, v any) types.Object {
	m, _ := v.(map[string]any)
	if len(m) == 0 {
		return types.ObjectNull(guardrailFallbackAttrTypes)
	}
	was := func(name string) types.String {
		if isKnown(prior) {
			if s, ok := prior.Attributes()[name].(types.String); ok {
				return s
			}
		}
		return types.StringNull()
	}
	return types.ObjectValueMust(guardrailFallbackAttrTypes, map[string]attr.Value{
		"type":                     dsString(m, "type"),
		"flow_id":                  refreshKeyedString(was("flow_id"), m["flowId"]),
		"state_modifications_json": jsonArrayFromWire(was("state_modifications_json"), m["stateModifications"]),
	})
}

// jsonArrayFromWire reads a list back into a JSON attribute. An absent list and [] mean the same, so a
// prior value that says either is kept, as is one that is the same JSON written differently.
func jsonArrayFromWire(prior types.String, v any) types.String {
	list, _ := v.([]any)
	if isKnown(prior) {
		var was []any
		if json.Unmarshal([]byte(prior.ValueString()), &was) == nil &&
			(len(was) == 0 && len(list) == 0 || reflect.DeepEqual(was, list)) {
			return prior
		}
	}
	if len(list) == 0 {
		return types.StringNull()
	}
	b, err := json.Marshal(list)
	if err != nil {
		return prior
	}
	return types.StringValue(string(b))
}

// validateGuardrailFallback refuses a redirect with nowhere to go, and warns about a flow that is never used.
func validateGuardrailFallback(o types.Object, d *diag.Diagnostics) {
	if !isKnown(o) {
		return
	}
	typ, _ := o.Attributes()["type"].(types.String)
	flow, _ := o.Attributes()["flow_id"].(types.String)
	if !isKnown(typ) || flow.IsUnknown() {
		return
	}
	p := path.Root("fallback_behavior").AtName("flow_id")
	switch {
	case typ.ValueString() == "routeToFlow" && flow.ValueString() == "":
		d.AddAttributeError(p, "flow_id is required for type = \"routeToFlow\"",
			"The service accepts a redirect that names no flow, but there is nowhere to send the conversation, so a failed "+
				"check would not redirect it. Set flow_id, or use type = \"continue\".")
	case typ.ValueString() == "continue" && flow.ValueString() != "":
		d.AddAttributeWarning(p, "flow_id is not used with type = \"continue\"",
			"`continue` sends the message on, so nothing goes to this flow. Remove flow_id, or use type = \"routeToFlow\".")
	}
}
