// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/float64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// A knowledge base's `response`: how it answers. The number of passages retrieved (`k`), the confidence
// floor, whether to summarize, and the sampling settings.
//
// Measured live 2026-12-23:
//   - a PATCH that carries only some fields keeps summarize, temperature and topP, but resets
//     minConfidenceScore to the service default (10). So every field the plan knows is sent, and an
//     omitted one keeps its current value rather than being reset;
//   - a PATCH without `response`, or with `{}` or null, keeps it: it cannot be cleared in place;
//   - minConfidenceScore over 100 is refused with 400; `k` is not range-checked.

var kbResponseAttrTypes = map[string]attr.Type{
	"k":                    types.Int64Type,
	"min_confidence_score": types.Float64Type,
	"summarize":            types.BoolType,
	"temperature":          types.Float64Type,
	"top_p":                types.Float64Type,
}

// kbResponseWire maps each attribute to the API's name.
var kbResponseWire = map[string]string{
	"k": "k", "min_confidence_score": "minConfidenceScore", "summarize": "summarize", "temperature": "temperature", "top_p": "topP",
}

func kbResponseSchema() schema.SingleNestedAttribute {
	keep := "Omitted, it keeps the knowledge base's current value."
	return schema.SingleNestedAttribute{
		Optional:      true,
		Computed:      true,
		PlanModifiers: []planmodifier.Object{objectplanmodifier.UseStateForUnknown()},
		MarkdownDescription: "How the knowledge base answers (`response` in the API). Changed in place, refreshed on read and filled " +
			"in by `terraform import`. Omit it, or any field in it, to keep the current value; a field set in the console " +
			"is kept too. The API cannot clear these settings in place, so removing `response` from the configuration " +
			"leaves them as they are. A replacement (a `type` or `workspace_id` change) creates the knowledge base from " +
			"configuration alone, so declare the fields you rely on.",
		Attributes: map[string]schema.Attribute{
			"k": schema.Int64Attribute{Optional: true, Computed: true,
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
				MarkdownDescription: "How many passages are retrieved for an answer (top-k). " + keep},
			"min_confidence_score": schema.Float64Attribute{Optional: true, Computed: true,
				Validators:          []validator.Float64{float64Between(0, 100)},
				PlanModifiers:       []planmodifier.Float64{float64planmodifier.UseStateForUnknown()},
				MarkdownDescription: "The confidence a passage needs to be used, 0 to 100. The service default is 10. " + keep},
			"summarize": schema.BoolAttribute{Optional: true, Computed: true,
				PlanModifiers:       []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
				MarkdownDescription: "Whether the answer is a summary of the passages. " + keep},
			"temperature": schema.Float64Attribute{Optional: true, Computed: true,
				PlanModifiers:       []planmodifier.Float64{float64planmodifier.UseStateForUnknown()},
				MarkdownDescription: "Sampling temperature for the answer. " + keep},
			"top_p": schema.Float64Attribute{Optional: true, Computed: true,
				PlanModifiers:       []planmodifier.Float64{float64planmodifier.UseStateForUnknown()},
				MarkdownDescription: "Nucleus sampling (top-p) for the answer. " + keep},
		},
	}
}

// kbResponseToWire is `response` as the API takes it: every field the plan knows, or nil.
func kbResponseToWire(o types.Object) map[string]any {
	if !isKnown(o) {
		return nil
	}
	out := map[string]any{}
	for name, v := range o.Attributes() {
		wire := kbResponseWire[name]
		switch x := v.(type) {
		case types.Int64:
			if isKnown(x) {
				out[wire] = x.ValueInt64()
			}
		case types.Float64:
			if isKnown(x) {
				out[wire] = x.ValueFloat64()
			}
		case types.Bool:
			if isKnown(x) {
				out[wire] = x.ValueBool()
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// kbResponseFromWire builds the attribute from a record's `response`, or null when it has none.
func kbResponseFromWire(v any) types.Object {
	m, _ := v.(map[string]any)
	if len(m) == 0 {
		return types.ObjectNull(kbResponseAttrTypes)
	}
	vals := map[string]attr.Value{}
	for name, wire := range kbResponseWire {
		raw, ok := m[wire]
		switch kbResponseAttrTypes[name] {
		case types.Int64Type:
			if f, isNum := raw.(float64); ok && isNum {
				vals[name] = types.Int64Value(int64(f))
			} else {
				vals[name] = types.Int64Null()
			}
		case types.Float64Type:
			if f, isNum := raw.(float64); ok && isNum {
				vals[name] = types.Float64Value(f)
			} else {
				vals[name] = types.Float64Null()
			}
		case types.BoolType:
			if b, isBool := raw.(bool); ok && isBool {
				vals[name] = types.BoolValue(b)
			} else {
				vals[name] = types.BoolNull()
			}
		}
	}
	return types.ObjectValueMust(kbResponseAttrTypes, vals)
}

// kbResponseResolve settles a planned `response` after a write: known planned values are kept as
// planned, and what the plan left unknown comes from the service's answer, or null.
func kbResponseResolve(planned types.Object, wire any) types.Object {
	served := kbResponseFromWire(wire)
	if planned.IsUnknown() {
		return served
	}
	if planned.IsNull() {
		return planned
	}
	vals := map[string]attr.Value{}
	for name, v := range planned.Attributes() {
		if v.IsUnknown() {
			if isKnown(served) {
				vals[name] = served.Attributes()[name]
			} else {
				vals[name] = nullOf(kbResponseAttrTypes[name])
			}
			continue
		}
		vals[name] = v
	}
	return types.ObjectValueMust(kbResponseAttrTypes, vals)
}

func nullOf(t attr.Type) attr.Value {
	switch t {
	case types.Int64Type:
		return types.Int64Null()
	case types.Float64Type:
		return types.Float64Null()
	case types.BoolType:
		return types.BoolNull()
	}
	return types.StringNull()
}

// float64Between refuses a value outside [lo, hi] at plan time. Null and unknown pass.
func float64Between(lo, hi float64) validator.Float64 { return float64BetweenValidator{lo, hi} }

type float64BetweenValidator struct{ lo, hi float64 }

func (v float64BetweenValidator) Description(context.Context) string {
	return fmt.Sprintf("value must be between %g and %g", v.lo, v.hi)
}

func (v float64BetweenValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v float64BetweenValidator) ValidateFloat64(ctx context.Context, req validator.Float64Request, resp *validator.Float64Response) {
	if !isKnown(req.ConfigValue) {
		return
	}
	if f := req.ConfigValue.ValueFloat64(); f < v.lo || f > v.hi {
		resp.Diagnostics.AddAttributeError(req.Path, "Value out of range", fmt.Sprintf("Got %g; %s.", f, v.Description(ctx)))
	}
}
