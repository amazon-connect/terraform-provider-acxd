// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

// acxd_flow's plan: the create defaults, made visible, and the guard that refuses a replacement which
// would silently reset what this configuration does not set.
//
// THE DEFECT THIS CLOSES. Every replacement of a flow (a change to nodes_json, slot_types, flow_id or
// workspace_id) creates the new flow from this configuration alone. Before `ai_description` and
// `language_codes` existed the create body could carry neither, so a replacement re-created a flow
// en-US only and without its AI description, and the plan named neither loss. Verified live: a
// console-built flow serving en-US and fr-CA, with an AI description, imported and applied with no
// changes, and its first nodes_json edit stripped both. The console's Routing panel says a flow is
// matched to a user's utterance by its AI description, so the loss likely stops routing
// (unverified). The attributes give a configuration the words to keep both; this guard makes sure a
// configuration that does not use them is told so before anything is deleted.
//
// HOW TERRAFORM PLANS A REPLACEMENT, because the guard depends on it. Core calls PlanResourceChange
// with the prior state, sees a RequiresReplace path, and then plans the create half as a SECOND call
// with a null prior state. That second call sees only configuration, so the first call is the only
// place the old values are visible, and the only place a lossy replacement can be refused. The
// framework hands this method an empty RequiresReplace (path.Paths{}), so it cannot see which
// attribute modifiers asked for replacement; flowReplaceReasons recomputes that from plan and state,
// mirroring the modifiers in flowReplaceAttrs.
//
// WHAT THE GUARD CANNOT SEE. A replacement Terraform forces with no change to the flow
// (`terraform apply -replace`, or a `replace_triggered_by` trigger) still starts with the prior-state
// call, but nothing in it differs, so flowReplaceReasons finds no reason and the in-place branch
// plans. Core then forces the replacement and re-plans the create half from configuration alone. A
// tainted flow skips the prior-state call altogether. PlanResourceChange marks neither case, so the
// provider cannot refuse them, and their plan shows each reset instead. Observed with Terraform
// 1.15.6 on loopback: a configuration silent on both, with `replace_triggered_by`, re-created a flow
// without its AI description and with en-US only on every trigger change, with no diagnostic.
// `replace_triggered_by` is configuration, so it repeats with no operator in the loop, which is why
// the docs tell a flow that uses it to declare `ai_description` and `language_codes`. Carrying the
// values over in private state is the only provider-side fix, and it rests on core behavior no
// document promises.
//
// Every value is read with GetAttribute rather than Get into a flowModel: slot_types is a
// []slotTypeModel, which cannot hold an unknown list, and a plan routinely has one.

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// The create defaults. body(), applyComputed and ModifyPlan's create branch all use these, so what
// the plan shows, what is sent and what is written to state cannot drift apart.
const (
	flowDefaultMainLanguage = "en-US"
	flowDefaultUntrained    = true
	flowDefaultSensitive    = false
)

var _ resource.ResourceWithModifyPlan = &flowResource{}

// flowReplaceAttrs are the attributes whose change replaces a flow, in the order a diagnostic names
// them. TestFlowReplaceAttrsMatchSchema pins this list to the schema's replace-forcing modifiers.
var flowReplaceAttrs = []string{"flow_id", "workspace_id", "nodes_json", "slot_types"}

// Diagnostic summaries shared between plan time and apply time.
const (
	flowAIClearSummary       = "ai_description cannot be removed in place"
	flowLanguagesSummary     = "Cannot tell which languages to keep"
	flowMainNotListedSummary = "main_language_code is not in language_codes"
	flowMainSourceDefault    = " (the default, because this configuration does not set it)"
	flowMainSourceState      = " (the flow's current value, because this configuration does not set it)"
	flowRoutingPanelWarning  = "The ACXD console's Routing panel says a flow is matched to a user's " +
		"utterance by its AI description, so a flow re-created without one may stop being routed to."
)

// ModifyPlan dispatches on what Terraform is planning. A null prior state is a create, and it is
// also the create half of every replacement, re-planned by core with the prior state dropped; a
// non-null one is an update, or the first half of a replacement, which is the only call that can
// still see the values a replacement would lose.
func (r *flowResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return // destroy
	}
	if req.State.Raw.IsNull() {
		planFlowCreate(ctx, req, resp) // create, and the create half of every replacement
		return
	}
	planFlowUpdate(ctx, req, resp) // update, or the first half of a replacement
}

// flowAttrReader is what tfsdk.Config, tfsdk.Plan and tfsdk.State have in common.
type flowAttrReader interface {
	GetAttribute(ctx context.Context, p path.Path, target interface{}) diag.Diagnostics
}

func flowString(ctx context.Context, r flowAttrReader, name string, d *diag.Diagnostics) types.String {
	var v types.String
	d.Append(r.GetAttribute(ctx, path.Root(name), &v)...)
	return v
}

func flowBool(ctx context.Context, r flowAttrReader, name string, d *diag.Diagnostics) types.Bool {
	var v types.Bool
	d.Append(r.GetAttribute(ctx, path.Root(name), &v)...)
	return v
}

func flowList(ctx context.Context, r flowAttrReader, name string, d *diag.Diagnostics) types.List {
	var v types.List
	d.Append(r.GetAttribute(ctx, path.Root(name), &v)...)
	return v
}

// flowSlots returns a known slot_types list as models, or nil when the list is null, unknown, or
// holds an element that is itself unknown. Unknown attributes inside a known element are fine:
// types.String and types.Bool can hold them.
func flowSlots(ctx context.Context, r flowAttrReader) []slotTypeModel {
	var d diag.Diagnostics
	l := flowList(ctx, r, "slot_types", &d)
	if d.HasError() || l.IsNull() || l.IsUnknown() {
		return nil
	}
	var out []slotTypeModel
	if diags := l.ElementsAs(ctx, &out, false); diags.HasError() {
		return nil
	}
	return out
}

func isKnown(v interface {
	IsNull() bool
	IsUnknown() bool
}) bool {
	return !v.IsNull() && !v.IsUnknown()
}

// planFlowCreate shows the create defaults in the plan instead of "(known after apply)", and judges
// a configured language list against the main language the create will send.
func planFlowCreate(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	d := &resp.Diagnostics
	cfgMain := flowString(ctx, req.Config, "main_language_code", d)
	cfgUntrained := flowBool(ctx, req.Config, "untrained", d)
	cfgAI := flowString(ctx, req.Config, "ai_description", d)
	cfgCodes := flowList(ctx, req.Config, "language_codes", d)
	if d.HasError() {
		return
	}

	plannedMain := types.StringUnknown()
	switch {
	case cfgMain.IsNull():
		plannedMain = types.StringValue(flowDefaultMainLanguage)
		d.Append(resp.Plan.SetAttribute(ctx, path.Root("main_language_code"), plannedMain)...)
	case !cfgMain.IsUnknown():
		plannedMain = cfgMain
	}
	if cfgUntrained.IsNull() {
		d.Append(resp.Plan.SetAttribute(ctx, path.Root("untrained"), types.BoolValue(flowDefaultUntrained))...)
	}
	if cfgAI.IsNull() {
		d.Append(resp.Plan.SetAttribute(ctx, path.Root("ai_description"), types.StringNull())...)
	}
	// The flow_fields.go attributes: omitted on create, the flow is created without them.
	if flowObject(ctx, req.Config, "metadata", d).IsNull() {
		d.Append(resp.Plan.SetAttribute(ctx, path.Root("metadata"), types.ObjectNull(flowMetadataAttrTypes))...)
	}
	if flowList(ctx, req.Config, "context_variables", d).IsNull() {
		d.Append(resp.Plan.SetAttribute(ctx, path.Root("context_variables"), types.ListNull(flowContextVariableType()))...)
	}
	if flowString(ctx, req.Config, "mcp_json", d).IsNull() {
		d.Append(resp.Plan.SetAttribute(ctx, path.Root("mcp_json"), types.StringNull())...)
	}
	if cfgCodes.IsNull() && !plannedMain.IsUnknown() {
		d.Append(resp.Plan.SetAttribute(ctx, path.Root("language_codes"),
			stringListValue([]string{plannedMain.ValueString()}))...)
	}
	for i, s := range flowSlots(ctx, req.Config) {
		if s.AIDescription.IsNull() {
			d.Append(resp.Plan.SetAttribute(ctx, path.Root("slot_types").AtListIndex(i).AtName("ai_description"),
				types.StringNull())...)
		}
		if s.Sensitive.IsNull() {
			d.Append(resp.Plan.SetAttribute(ctx, path.Root("slot_types").AtListIndex(i).AtName("sensitive"),
				types.BoolValue(flowDefaultSensitive))...)
		}
	}

	if codes, ok := knownListStrings(cfgCodes); ok && !plannedMain.IsUnknown() &&
		!slices.Contains(codes, plannedMain.ValueString()) {
		source := ""
		if cfgMain.IsNull() {
			source = flowMainSourceDefault
		}
		d.AddAttributeError(path.Root("language_codes"), flowMainNotListedSummary,
			flowMainNotListedDetail(plannedMain.ValueString(), source, codes))
	}
}

// planFlowUpdate refuses a replacement that would reset a value the configuration does not set, and
// on an in-place update keeps what the configuration leaves alone.
func planFlowUpdate(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	d := &resp.Diagnostics
	reasons := flowReplaceReasons(ctx, resp.Plan, req.State, d)
	if d.HasError() {
		return
	}
	if len(reasons) > 0 {
		// The second, null-prior call plans the create; there is nothing to plan here.
		flowReplaceGuard(ctx, req, reasons, d)
		return
	}

	id := flowString(ctx, req.State, "flow_id", d).ValueString()
	cfgAI := flowString(ctx, req.Config, "ai_description", d)
	stAI := flowString(ctx, req.State, "ai_description", d)
	planAI := flowString(ctx, resp.Plan, "ai_description", d)
	cfgMain := flowString(ctx, req.Config, "main_language_code", d)
	stMain := flowString(ctx, req.State, "main_language_code", d)
	planMain := flowString(ctx, resp.Plan, "main_language_code", d)
	cfgCodes := flowList(ctx, req.Config, "language_codes", d)
	stCodes := flowList(ctx, req.State, "language_codes", d)
	planCodes := flowList(ctx, resp.Plan, "language_codes", d)
	if d.HasError() {
		return
	}

	// a. An in-place clear the API would acknowledge and ignore.
	if isKnown(cfgAI) && cfgAI.ValueString() == "" && isKnown(stAI) && stAI.ValueString() != "" {
		d.AddAttributeError(path.Root("ai_description"), flowAIClearSummary, flowAIClearPlanDetail(id, stAI.ValueString()))
	}

	// b. UseStateForUnknown keeps only a non-null state value, so a flow without an AI description
	// would otherwise plan "(known after apply)" on every in-place edit.
	if cfgAI.IsNull() && planAI.IsUnknown() {
		d.Append(resp.Plan.SetAttribute(ctx, path.Root("ai_description"), stAI)...)
	}

	// c. language_codes left to the provider: keep the flow's languages, moving the main one.
	if cfgCodes.IsNull() {
		switch {
		case isKnown(planMain) && isKnown(stMain) && !planMain.Equal(stMain):
			if stCodes.IsNull() {
				d.AddAttributeError(path.Root("language_codes"), flowLanguagesSummary,
					fmt.Sprintf("`main_language_code` changes from %q to %q, and the provider moves the "+
						"flow's other languages with it, but this flow's state was written by a provider "+
						"version that did not record `language_codes`, and this plan did not refresh it. "+
						"Run the plan again with refresh enabled (without `-refresh=false`), or set "+
						"`language_codes` in this resource.", stMain.ValueString(), planMain.ValueString()))
				break
			}
			derived := deriveLanguageCodes(listStringValues(stCodes), stMain.ValueString(), planMain.ValueString())
			d.Append(resp.Plan.SetAttribute(ctx, path.Root("language_codes"), stringListValue(derived))...)
		case cfgMain.IsUnknown():
			// The main language is not known until apply, so neither is the list derived from it.
			// UseStateForUnknown has already copied the state's list in, and a known planned value
			// that the apply-time re-plan then derives differently is an inconsistent final plan.
			d.Append(resp.Plan.SetAttribute(ctx, path.Root("language_codes"), types.ListUnknown(types.StringType))...)
		case planCodes.IsUnknown():
			d.Append(resp.Plan.SetAttribute(ctx, path.Root("language_codes"), stCodes)...)
		}
	}

	// d. The membership rule, applied only to a list this configuration wrote. A list that came from
	// state or the server is never judged: that is the service's data, not a mistake to report.
	if codes, ok := knownListStrings(cfgCodes); ok && isKnown(planMain) && !slices.Contains(codes, planMain.ValueString()) {
		source := ""
		if cfgMain.IsNull() {
			source = flowMainSourceState
		}
		d.AddAttributeError(path.Root("language_codes"), flowMainNotListedSummary,
			flowMainNotListedDetail(planMain.ValueString(), source, codes))
	}
}

// flowReplaceReasons recomputes which replace-forcing attributes this plan changes, in
// flowReplaceAttrs order. The string attributes mirror stringplanmodifier.RequiresReplace plus core's
// filter, which drops a path whose final planned value equals the prior one: an unknown value counts
// because it cannot be shown equal. slot_types mirrors listRequiresReplace, which ignores an unknown
// list.
func flowReplaceReasons(ctx context.Context, plan, state flowAttrReader, d *diag.Diagnostics) []string {
	var out []string
	for _, name := range flowReplaceAttrs {
		if name == "slot_types" {
			p, s := flowList(ctx, plan, name, d), flowList(ctx, state, name, d)
			if !p.IsUnknown() && !p.Equal(s) {
				out = append(out, name)
			}
			continue
		}
		p, s := flowString(ctx, plan, name, d), flowString(ctx, state, name, d)
		if p.IsUnknown() || !p.Equal(s) {
			out = append(out, name)
		}
	}
	return out
}

// flowReplaceGuard fails the plan of a replacement whose new flow would differ from the current one
// in a value this configuration does not set, and prints the lines that would carry each one over.
func flowReplaceGuard(ctx context.Context, req resource.ModifyPlanRequest, reasons []string, d *diag.Diagnostics) {
	id := flowString(ctx, req.State, "flow_id", d).ValueString()
	cfgAI := flowString(ctx, req.Config, "ai_description", d)
	cfgMain := flowString(ctx, req.Config, "main_language_code", d)
	cfgUntrained := flowBool(ctx, req.Config, "untrained", d)
	cfgCodes := flowList(ctx, req.Config, "language_codes", d)
	stAI := flowString(ctx, req.State, "ai_description", d)
	stMain := flowString(ctx, req.State, "main_language_code", d)
	stUntrained := flowBool(ctx, req.State, "untrained", d)
	stCodes := flowList(ctx, req.State, "language_codes", d)
	if d.HasError() {
		return
	}
	because := fmt.Sprintf("This plan replaces flow %q, because a change to %s cannot be made in place, "+
		"and a replacement creates the new flow from this configuration alone.", id, joinAttrNames(reasons))

	// a. A null state list means the state predates these attributes and was not refreshed, so its
	// null ai_description says nothing either. Refuse rather than guess.
	if stCodes.IsNull() && (cfgCodes.IsNull() || cfgAI.IsNull()) {
		d.AddError(fmt.Sprintf("Cannot tell what replacing flow %q would reset", id), because+
			" This flow's state was written by a provider version that did not record "+
			"`ai_description` and `language_codes`, and this plan did not refresh it, so the provider "+
			"cannot tell whether the replacement would drop an AI description or languages. Run the "+
			"plan again with refresh enabled (without `-refresh=false`), or set both `ai_description` "+
			"and `language_codes` in this resource.")
		return
	}

	// The main language the create half will send: the configured one, the default when the
	// configuration is silent, or unknown until apply.
	newMain := types.StringUnknown()
	switch {
	case cfgMain.IsNull():
		newMain = types.StringValue(flowDefaultMainLanguage)
	case !cfgMain.IsUnknown():
		newMain = cfgMain
	}

	// b. What the create half would send differently from what the flow holds now.
	var resets, keeps, slotNames, slotAINames []string
	aiReset, langReset := false, false
	if cfgAI.IsNull() && isKnown(stAI) && stAI.ValueString() != "" {
		q := hclQuote(stAI.ValueString())
		resets = append(resets, "ai_description: "+q+" becomes none")
		keeps = append(keeps, "ai_description = "+q)
		aiReset = true
	}
	if cfgMain.IsNull() && isKnown(stMain) && stMain.ValueString() != flowDefaultMainLanguage {
		q := hclQuote(stMain.ValueString())
		resets = append(resets, "main_language_code: "+q+" becomes "+hclQuote(flowDefaultMainLanguage))
		keeps = append(keeps, "main_language_code = "+q)
		langReset = true
	}
	if cfgCodes.IsNull() {
		current := listStringValues(stCodes)
		switch {
		case !newMain.IsUnknown():
			next := []string{newMain.ValueString()}
			// What the flow keeps is the yardstick, not what it holds. A configured main language
			// that differs from the flow's moves the other languages with it, which is what an
			// in-place change plans for an omitted list (deriveLanguageCodes), so the replacement
			// is compared with that and the derived list is the line printed. Comparing with the
			// current list refused a single-language main change the in-place path accepts, and
			// printed a line without the configured main, which ValidateConfig then rejects because
			// the main is not in the list.
			keep := current
			if !cfgMain.IsNull() && isKnown(stMain) && !cfgMain.Equal(stMain) {
				keep = deriveLanguageCodes(current, stMain.ValueString(), newMain.ValueString())
			}
			if !sameMembers(keep, next) {
				resets = append(resets, "language_codes: "+hclList(current)+" becomes "+hclList(next))
				keeps = append(keeps, "language_codes = "+hclList(keep))
				langReset = true
			}
		case len(current) > 1:
			resets = append(resets, "language_codes: "+hclList(current)+" becomes [main_language_code]")
			keeps = append(keeps, "language_codes = "+hclList(current))
			langReset = true
		}
	}
	if cfgUntrained.IsNull() && isKnown(stUntrained) && !stUntrained.ValueBool() {
		resets = append(resets, "untrained: false becomes true")
		keeps = append(keeps, "untrained = false")
	}
	stSlots := flowSlots(ctx, req.State)
	cfgSlots := flowSlots(ctx, req.Config)
	for _, cs := range cfgSlots {
		if !isKnown(cs.Name) || !cs.AIDescription.IsNull() {
			continue
		}
		if v := slotAIDescription(stSlots, cs.Name.ValueString()); isKnown(v) && v.ValueString() != "" {
			slot := "slot_types[" + hclQuote(cs.Name.ValueString()) + "].ai_description"
			q := hclQuote(v.ValueString())
			resets = append(resets, slot+": "+q+" becomes none")
			keeps = append(keeps, "ai_description = "+q+"  # on the slot_types entry named "+hclQuote(cs.Name.ValueString()))
			slotAINames = append(slotAINames, cs.Name.ValueString())
		}
	}
	for _, cs := range cfgSlots {
		if !isKnown(cs.Name) || !cs.Sensitive.IsNull() {
			continue
		}
		for _, ss := range stSlots {
			if ss.Name.ValueString() == cs.Name.ValueString() && isKnown(ss.Sensitive) && ss.Sensitive.ValueBool() {
				resets = append(resets, "slot_types["+hclQuote(cs.Name.ValueString())+"].sensitive: true becomes false")
				slotNames = append(slotNames, cs.Name.ValueString())
				break
			}
		}
	}
	fr, fk := flowFieldResets(ctx, req.Config, req.State, d)
	resets = append(resets, fr...)
	keeps = append(keeps, fk...)
	if len(resets) == 0 {
		return
	}

	// c. One error naming every reset, with the paste block that avoids them.
	var b strings.Builder
	b.WriteString(because + " The configuration does not set these, so the new flow would differ " +
		"from the current one:\n\n")
	for _, r := range resets {
		b.WriteString("  " + r + "\n")
	}
	b.WriteString("\n")
	if aiReset {
		b.WriteString(flowRoutingPanelWarning + "\n\n")
	}
	slotClause := ""
	if len(slotNames) > 0 {
		quoted := make([]string, len(slotNames))
		for i, n := range slotNames {
			quoted[i] = hclQuote(n)
		}
		slotClause = "set `sensitive = true` on the `slot_types` entries named " + strings.Join(quoted, ", ") + "."
	}
	switch {
	case len(keeps) > 0:
		b.WriteString("To carry the current values over, add them to this resource:\n\n")
		for _, k := range keeps {
			b.WriteString("  " + k + "\n")
		}
		b.WriteString("\n")
		if slotClause != "" {
			b.WriteString("and " + slotClause + "\n\n")
		}
	case slotClause != "":
		b.WriteString("To carry the current values over, " + slotClause + "\n\n")
	}
	// The example list is the one the create would send, so pasting it never contradicts a main
	// language the configuration sets.
	accept := []string{flowDefaultMainLanguage}
	if !newMain.IsUnknown() {
		accept = []string{newMain.ValueString()}
	}
	b.WriteString("To accept a change instead, set the new value explicitly, for example " +
		"`language_codes = " + hclList(accept) + "`")
	// The flow-level hint stays unless the only description at risk is a slot's, where it would
	// point at the wrong attribute: the flow's own ai_description does not touch its slots.
	if aiReset || len(slotAINames) == 0 {
		b.WriteString(", or `ai_description = \"\"` to create the new flow without an AI description")
	}
	if len(slotAINames) > 0 {
		quoted := make([]string, len(slotAINames))
		for i, n := range slotAINames {
			quoted[i] = hclQuote(n)
		}
		b.WriteString(", or `ai_description = \"\"` on the `slot_types` entries named " +
			strings.Join(quoted, ", ") + " to create those slots without one")
	}
	if len(fr) > 0 {
		b.WriteString(", or an empty value (`metadata = {}`, `context_variables = []`, `mcp_json = \"{}\"`, a slot's " +
			"`regex = \"\"` or `examples = []`) to create the new flow without it")
	}
	b.WriteString(".")
	if langReset {
		b.WriteString("\n\n`language_codes` sets the flow's languages only: translated message text " +
			"lives in the workspace translation table, which this resource does not manage.")
	}
	d.AddError(fmt.Sprintf("Replacing flow %q would reset values this configuration does not set", id), b.String())
}

// flowAIClearPlanDetail is the plan-time refusal of `ai_description = ""` on a flow that has one.
func flowAIClearPlanDetail(id, current string) string {
	return fmt.Sprintf("Flow %q has an AI description, and the ACXD API cannot clear one in place: a "+
		"`PATCH` carrying `\"\"` or `null` returns success and the value reads back unchanged (verified "+
		"live). Applying this would report success and change nothing.\n\n"+
		"Keep the current value, or remove `ai_description` from the configuration to stop managing "+
		"it; either way the flow keeps its AI description:\n\n"+
		"  ai_description = %s\n\n"+
		"`ai_description = \"\"` takes effect only when a flow is created: a flow created without an AI "+
		"description has none. To remove this one, re-create the flow while `ai_description = \"\"` is "+
		"set, for example by marking it with `terraform taint` and applying. `terraform apply -replace` "+
		"and a `replace_triggered_by` trigger reach this same check first, because the provider cannot "+
		"tell a replacement Terraform forces from an update.", id, hclQuote(current))
}

// flowMainNotListedDetail reports a main language missing from a configured language list. source
// says where the main came from when the configuration does not set it.
func flowMainNotListedDetail(main, source string, codes []string) string {
	return fmt.Sprintf("`main_language_code` is %q%s, which `language_codes` %s does not include. Every "+
		"flow read back from ACXD lists its main language in `languageCodes`, and this provider only "+
		"ever sends that shape, so add %q to `language_codes` or set `main_language_code` to one of "+
		"its entries.", main, source, hclList(codes), main)
}

// deriveLanguageCodes moves a flow's languages to a new main language: the new main replaces the old
// one, or leads the list when the old one was absent, and every other language is kept. A list that
// already includes the new main is kept as it is.
func deriveLanguageCodes(codes []string, oldMain, newMain string) []string {
	if slices.Contains(codes, newMain) {
		return slices.Clone(codes)
	}
	out := make([]string, 0, len(codes)+1)
	replaced := false
	for _, c := range codes {
		if c == oldMain {
			c, replaced = newMain, true
		}
		out = append(out, c)
	}
	if !replaced {
		out = append([]string{newMain}, out...)
	}
	seen := make(map[string]bool, len(out))
	deduped := out[:0]
	for _, c := range out {
		if !seen[c] {
			seen[c] = true
			deduped = append(deduped, c)
		}
	}
	return deduped
}

// sameMembers reports whether two code lists hold the same entries, ignoring order. The service's
// ordering of languageCodes is unverified, so order alone is never treated as a change: not by Read
// (resolveFlowLanguageCodes), not by the plan (languageCodesSameMembers), and not by the replacement
// guard.
func sameMembers(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x, y := slices.Clone(a), slices.Clone(b)
	sort.Strings(x)
	sort.Strings(y)
	return slices.Equal(x, y)
}

// listStringValues returns a list's known string elements; nil for a null or unknown list.
func listStringValues(l types.List) []string {
	raw := listStrings(l)
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		out = append(out, v.(string))
	}
	return out
}

// knownListStrings returns a list's strings only when the list and every element are known and
// non-null: a check that judges a partly known list would judge a value nobody has written yet.
func knownListStrings(l types.List) ([]string, bool) {
	if !isKnown(l) {
		return nil, false
	}
	out := make([]string, 0, len(l.Elements()))
	for _, e := range l.Elements() {
		s, ok := e.(types.String)
		if !ok || !isKnown(s) {
			return nil, false
		}
		out = append(out, s.ValueString())
	}
	return out, true
}

// joinAttrNames renders attribute names for prose: `a`; `a` and `b`; `a`, `b` and `c`.
func joinAttrNames(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = "`" + n + "`"
	}
	switch len(q) {
	case 0:
		return ""
	case 1:
		return q[0]
	default:
		return strings.Join(q[:len(q)-1], ", ") + " and " + q[len(q)-1]
	}
}
