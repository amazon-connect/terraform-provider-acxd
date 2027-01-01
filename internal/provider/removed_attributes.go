// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// What happens when an optional attribute is removed from the configuration.
//
// A PATCH that leaves a field out keeps it, so an Optional attribute whose body builder skips a null
// planned `"hello" -> null`, reported success, and changed nothing: the next refresh read the old value
// back and planned the same removal again, forever. Measured live 2026-12-31, two families:
//
//   - The service clears the field when told to: description on an application, guardrail, knowledge
//     base and slot type (""), article and workspace tags ([]), live sync script metadata
//     ({path:"",tags:[]}) and document metadata ({}). Update sends that value when the configuration
//     stops setting the attribute.
//   - The service answers 200 and keeps the value whatever is sent: description on a flow, role, secret
//     and deployment, and a data request's schemas. Those attributes are Optional+Computed, so omitting
//     one leaves the current value alone and plans nothing, and an explicit "" fails the plan
//     (refuseIgnoredClear) rather than repeat a change that cannot happen.

// clearRemovedString puts an explicit "" in a PATCH body when the resource had a value and the plan has
// none. Only for a field measured to clear that way.
func clearRemovedString(body map[string]any, key string, plan, prior types.String) {
	if plan.ValueString() == "" && !plan.IsUnknown() && prior.ValueString() != "" {
		body[key] = ""
	}
}

// refuseIgnoredClear fails a plan that sets attr to "" on an object that has a value, because the
// service acknowledges that clear and ignores it. A plan that replaces the object is left alone, since
// the new one is created without a value; replaceAttrs names the attributes that force that. Terraform
// does not tell a provider about a replacement it forces by itself (`-replace`), so that one is refused
// too, but a tainted object is planned as a create and passes.
func refuseIgnoredClear(ctx context.Context, req resource.ModifyPlanRequest, d *diag.Diagnostics, attr, noun, instead string, replaceAttrs ...string) {
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	get := func(r interface {
		GetAttribute(context.Context, path.Path, any) diag.Diagnostics
	}, name string) (v types.String) {
		d.Append(r.GetAttribute(ctx, path.Root(name), &v)...)
		return v
	}
	cfg, held := get(req.Config, attr), get(req.State, attr)
	if d.HasError() || !isKnown(cfg) || cfg.ValueString() != "" || held.ValueString() == "" {
		return
	}
	if slices.ContainsFunc(replaceAttrs, func(name string) bool {
		p := get(req.Plan, name)
		return p.IsUnknown() || !p.Equal(get(req.State, name))
	}) {
		return
	}
	d.AddAttributeError(path.Root(attr), ignoredClearSummary(attr), ignoredClearDetail(attr, noun, instead))
}

func ignoredClearSummary(attr string) string { return attr + " cannot be removed in place" }

func ignoredClearDetail(attr, noun, instead string) string {
	detail := fmt.Sprintf("This %s has a `%s`, and the ACXD API cannot clear one: it answers a request to "+
		"clear it with success and keeps the value (verified live). Applying this would report success and "+
		"change nothing.\n\nRemove `%s` from the configuration to leave the current value alone, or set a "+
		"new value, which does replace it.", noun, attr, attr)
	if instead != "" {
		detail += " " + instead
	}
	return detail
}

// nullOnCreate plans an omitted Optional+Computed string as null on a create, for a field the service
// never assigns, so a new object does not show it as "(known after apply)". Pair it with
// UseStateForUnknown, which keeps an existing object's value.
func nullOnCreate() planmodifier.String { return nullOnCreateModifier{} }

type nullOnCreateModifier struct{}

func (nullOnCreateModifier) Description(context.Context) string {
	return "unset when omitted on create"
}
func (m nullOnCreateModifier) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (nullOnCreateModifier) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.State.Raw.IsNull() && req.ConfigValue.IsNull() {
		resp.PlanValue = types.StringNull()
	}
}
