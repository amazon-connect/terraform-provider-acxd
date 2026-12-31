// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// "Omitted keeps the current value" for an attribute of a list element, where the element is
// identified by a sibling attribute (a slot type value by `value`, a guardrail rule by `name`) rather
// than by its position. Position is not identity: inserting an element before another would otherwise
// plan the second element with the first one's value, and the provider would send it.
//
// The rule, for an Optional+Computed attribute:
//   - configured: the configuration wins;
//   - omitted on a new element, or on create: null, so the create sends nothing for it;
//   - omitted on an element the state holds: the state element with the same key supplies the value.
//
// It exists because the service replaces a nested list wholesale on update. A field the configuration
// does not mention has to be sent with its current value, or the update erases it.

// keyedStatePath returns the path of the state list element whose `key` attribute equals the planned
// element's, for an attribute at p (list[i].attr).
func keyedStatePath(ctx context.Context, state tfsdk.State, plan tfsdk.Plan, p path.Path, key string) (path.Path, bool, diag.Diagnostics) {
	var diags diag.Diagnostics
	if state.Raw.IsNull() {
		return path.Empty(), false, diags
	}
	elem := p.ParentPath()
	list := elem.ParentPath()
	var k types.String
	diags.Append(plan.GetAttribute(ctx, elem.AtName(key), &k)...)
	if diags.HasError() || !isKnown(k) {
		return path.Empty(), false, diags
	}
	var l types.List
	diags.Append(state.GetAttribute(ctx, list, &l)...)
	if diags.HasError() || l.IsNull() || l.IsUnknown() {
		return path.Empty(), false, diags
	}
	for j := range l.Elements() {
		var sk types.String
		diags.Append(state.GetAttribute(ctx, list.AtListIndex(j).AtName(key), &sk)...)
		if diags.HasError() {
			return path.Empty(), false, diags
		}
		if sk.Equal(k) {
			return list.AtListIndex(j), true, diags
		}
	}
	return path.Empty(), false, diags
}

// lastAttrName is the attribute name at the end of p.
func lastAttrName(p path.Path) string {
	last, _ := p.Steps().LastStep()
	if n, ok := last.(path.PathStepAttributeName); ok {
		return string(n)
	}
	return ""
}

type keepStringByKey struct{ key string }

func (m keepStringByKey) Description(context.Context) string {
	return "Omitted, keeps the value of the element with the same " + m.key + "."
}
func (m keepStringByKey) MarkdownDescription(ctx context.Context) string { return m.Description(ctx) }

func (m keepStringByKey) PlanModifyString(ctx context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if !req.ConfigValue.IsNull() {
		return
	}
	resp.PlanValue = types.StringNull()
	sp, ok, d := keyedStatePath(ctx, req.State, req.Plan, req.Path, m.key)
	resp.Diagnostics.Append(d...)
	if !ok {
		return
	}
	var v types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, sp.AtName(lastAttrName(req.Path)), &v)...)
	resp.PlanValue = v
}

// keepAssignedStringByKey is keepStringByKey for a value the service assigns, such as a rule's id: an
// element the state holds keeps its value. Any other is left as the framework planned it, which is
// unknown whenever something changes, so a new element gets its value from the service.
type keepAssignedStringByKey struct{ key string }

func (m keepAssignedStringByKey) Description(context.Context) string {
	return "Omitted, keeps the value of the element with the same " + m.key + "; a new element gets one from the service."
}
func (m keepAssignedStringByKey) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (m keepAssignedStringByKey) PlanModifyString(ctx context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if !req.ConfigValue.IsNull() {
		return
	}
	sp, ok, d := keyedStatePath(ctx, req.State, req.Plan, req.Path, m.key)
	resp.Diagnostics.Append(d...)
	if !ok {
		return
	}
	var v types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, sp.AtName(lastAttrName(req.Path)), &v)...)
	if isKnown(v) && v.ValueString() != "" {
		resp.PlanValue = v
	}
}

type keepBoolByKey struct{ key string }

func (m keepBoolByKey) Description(context.Context) string {
	return "Omitted, keeps the value of the element with the same " + m.key + "."
}
func (m keepBoolByKey) MarkdownDescription(ctx context.Context) string { return m.Description(ctx) }

func (m keepBoolByKey) PlanModifyBool(ctx context.Context, req planmodifier.BoolRequest, resp *planmodifier.BoolResponse) {
	if !req.ConfigValue.IsNull() {
		return
	}
	resp.PlanValue = types.BoolNull()
	sp, ok, d := keyedStatePath(ctx, req.State, req.Plan, req.Path, m.key)
	resp.Diagnostics.Append(d...)
	if !ok {
		return
	}
	var v types.Bool
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, sp.AtName(lastAttrName(req.Path)), &v)...)
	resp.PlanValue = v
}

type keepListByKey struct{ key string }

func (m keepListByKey) Description(context.Context) string {
	return "Omitted, keeps the value of the element with the same " + m.key + "."
}
func (m keepListByKey) MarkdownDescription(ctx context.Context) string { return m.Description(ctx) }

func (m keepListByKey) PlanModifyList(ctx context.Context, req planmodifier.ListRequest, resp *planmodifier.ListResponse) {
	if !req.ConfigValue.IsNull() {
		return
	}
	resp.PlanValue = types.ListNull(req.ConfigValue.ElementType(ctx))
	sp, ok, d := keyedStatePath(ctx, req.State, req.Plan, req.Path, m.key)
	resp.Diagnostics.Append(d...)
	if !ok {
		return
	}
	var v types.List
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, sp.AtName(lastAttrName(req.Path)), &v)...)
	resp.PlanValue = v
}

// keepUnmodeledKeys copies onto each outgoing list item the fields the service holds for the same item
// (matched by key) that the item does not carry. It is the safety net under the attributes this
// provider models: the service replaces a nested list wholesale, so a field the provider does not
// model, set in the console, would otherwise be erased by any update.
//
// Only fields of the item's INPUT shape in the public SDK model are copied (inputFields), so a field
// the service returns but does not accept on write can never break an update. The SDK member parity
// test pins each inputFields list to the model, so a field the SDK adds later fails the build until
// someone decides whether to model it.
//
// `clearable` names fields the provider leaves out on purpose to clear them; those are never copied,
// or a configuration could not remove them.
func keepUnmodeledKeys(out, current []any, key string, inputFields []string, clearable ...string) {
	byKey := make(map[string]map[string]any, len(current))
	for _, it := range current {
		if m, ok := it.(map[string]any); ok {
			if k, _ := m[key].(string); k != "" {
				byKey[k] = m
			}
		}
	}
	skip := make(map[string]bool, len(clearable))
	for _, c := range clearable {
		skip[c] = true
	}
	for _, it := range out {
		o, ok := it.(map[string]any)
		if !ok {
			continue
		}
		k, _ := o[key].(string)
		cur, found := byKey[k]
		if !found {
			continue
		}
		for _, f := range inputFields {
			v, held := cur[f]
			if _, has := o[f]; has || !held || skip[f] {
				continue
			}
			o[f] = v
		}
	}
}
