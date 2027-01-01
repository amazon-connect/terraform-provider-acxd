// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// Locks on acxd_flow's ModifyPlan: the create defaults it shows, the guard that refuses a lossy
// replacement, and what it keeps on an in-place update.
//
// The guard exists because a replacement creates the new flow from configuration alone. Verified
// live: a console-built en-US + fr-CA flow with an AI description, imported and applied clean, lost
// both on its first nodes_json edit, and the plan named neither loss. Each case below builds Config,
// Plan and State the way the framework hands them over: on a replacement the plan is the state with
// the changed attribute, because the guard reads only config, state and the replace attributes.

func unknownString() tftypes.Value { return tftypes.NewValue(tftypes.String, tftypes.UnknownValue) }
func unknownBool() tftypes.Value   { return tftypes.NewValue(tftypes.Bool, tftypes.UnknownValue) }
func unknownCodes() tftypes.Value {
	return tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, tftypes.UnknownValue)
}
func nullCodes() tftypes.Value {
	return tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, nil)
}
func tfBool(b bool) tftypes.Value { return tftypes.NewValue(tftypes.Bool, b) }

// slotsValue builds slot_types; each entry names only the members it sets.
func slotsValue(t *testing.T, s schema.Schema, entries ...map[string]tftypes.Value) tftypes.Value {
	t.Helper()
	ot := s.Type().TerraformType(t.Context()).(tftypes.Object)
	lt := ot.AttributeTypes["slot_types"].(tftypes.List)
	et := lt.ElementType.(tftypes.Object)
	elems := make([]tftypes.Value, 0, len(entries))
	for _, e := range entries {
		vals := make(map[string]tftypes.Value, len(et.AttributeTypes))
		for name, typ := range et.AttributeTypes {
			vals[name] = tftypes.NewValue(typ, nil)
		}
		for name, v := range e {
			if _, ok := et.AttributeTypes[name]; !ok {
				t.Fatalf("slot_types has no member %q", name)
			}
			vals[name] = v
		}
		elems = append(elems, tftypes.NewValue(et, vals))
	}
	return tftypes.NewValue(lt, elems)
}

func unknownSlots(t *testing.T, s schema.Schema) tftypes.Value {
	ot := s.Type().TerraformType(t.Context()).(tftypes.Object)
	return tftypes.NewValue(ot.AttributeTypes["slot_types"], tftypes.UnknownValue)
}

func customerSlot(sensitive tftypes.Value) map[string]tftypes.Value {
	return map[string]tftypes.Value{
		"name": tfString("customerId"), "type": tfString("NLX.AlphaNumeric"), "sensitive": sensitive,
	}
}

const (
	planNodesBefore = `{"a":{"type":"start"}}`
	planNodesAfter  = `{"a":{"type":"start"},"b":{"type":"basic"}}`
)

// with returns a copy of m with the overrides applied.
func with(m map[string]tftypes.Value, over map[string]tftypes.Value) map[string]tftypes.Value {
	out := make(map[string]tftypes.Value, len(m)+len(over))
	for k, v := range m {
		out[k] = v
	}
	for k, v := range over {
		out[k] = v
	}
	return out
}

// runModifyPlan calls ModifyPlan with resp.Plan = req.Plan. A nil state is a create; a nil plan is a
// destroy.
func runModifyPlan(t *testing.T, config, plan, state map[string]tftypes.Value) *resource.ModifyPlanResponse {
	t.Helper()
	s := flowSchemaForTest(t)
	null := tftypes.NewValue(s.Type().TerraformType(t.Context()), nil)
	req := resource.ModifyPlanRequest{
		Config: tfsdk.Config{Schema: s, Raw: objectOf(t, s, config)},
		Plan:   tfsdk.Plan{Schema: s, Raw: null},
		State:  tfsdk.State{Schema: s, Raw: null},
	}
	if plan != nil {
		req.Plan.Raw = objectOf(t, s, plan)
	}
	if state != nil {
		req.State.Raw = objectOf(t, s, state)
	}
	resp := &resource.ModifyPlanResponse{Plan: req.Plan}
	(&flowResource{}).ModifyPlan(t.Context(), req, resp)
	return resp
}

func plannedString(t *testing.T, resp *resource.ModifyPlanResponse, p path.Path) types.String {
	t.Helper()
	var v types.String
	if d := resp.Plan.GetAttribute(t.Context(), p, &v); d.HasError() {
		t.Fatal(d)
	}
	return v
}

func plannedBool(t *testing.T, resp *resource.ModifyPlanResponse, p path.Path) types.Bool {
	t.Helper()
	var v types.Bool
	if d := resp.Plan.GetAttribute(t.Context(), p, &v); d.HasError() {
		t.Fatal(d)
	}
	return v
}

func plannedList(t *testing.T, resp *resource.ModifyPlanResponse, name string) types.List {
	t.Helper()
	var v types.List
	if d := resp.Plan.GetAttribute(t.Context(), path.Root(name), &v); d.HasError() {
		t.Fatal(d)
	}
	return v
}

func noDiags(t *testing.T, d diag.Diagnostics) {
	t.Helper()
	if d.HasError() {
		t.Errorf("unexpected diagnostics: %v", d)
	}
}

func TestFlowModifyPlan(t *testing.T) {
	s := flowSchemaForTest(t)
	slots := func(sensitive tftypes.Value) tftypes.Value { return slotsValue(t, s, customerSlot(sensitive)) }

	// A create plan as the framework hands it over: config, with every Computed attribute whose
	// config is null marked unknown.
	createConfig := map[string]tftypes.Value{
		"flow_id":    tfString(flowCreateTestID),
		"nodes_json": tfString(planNodesBefore),
		"slot_types": slots(tftypes.NewValue(tftypes.Bool, nil)),
	}
	createPlan := with(createConfig, map[string]tftypes.Value{
		"id": unknownString(), "workspace_id": unknownString(), "untrained": unknownBool(),
		"main_language_code": unknownString(), "ai_description": unknownString(),
		"language_codes": unknownCodes(), "slot_types": slots(unknownBool()),
	})

	t.Run("create shows every default", func(t *testing.T) {
		resp := runModifyPlan(t, createConfig, createPlan, nil)
		noDiags(t, resp.Diagnostics)
		if v := plannedBool(t, resp, path.Root("untrained")); !v.Equal(types.BoolValue(true)) {
			t.Errorf("untrained = %v", v)
		}
		if v := plannedString(t, resp, path.Root("main_language_code")); !v.Equal(types.StringValue("en-US")) {
			t.Errorf("main_language_code = %v", v)
		}
		if v := plannedList(t, resp, "language_codes"); !v.Equal(stringListValue([]string{"en-US"})) {
			t.Errorf("language_codes = %v", v)
		}
		if v := plannedString(t, resp, path.Root("ai_description")); !v.IsNull() {
			t.Errorf("ai_description = %v, want null", v)
		}
		if v := plannedBool(t, resp, path.Root("slot_types").AtListIndex(0).AtName("sensitive")); !v.Equal(types.BoolValue(false)) {
			t.Errorf("slot sensitive = %v", v)
		}
	})

	t.Run("create with a list that leaves out the default main", func(t *testing.T) {
		resp := runModifyPlan(t, with(createConfig, map[string]tftypes.Value{"language_codes": codesValue("fr-CA")}),
			with(createPlan, map[string]tftypes.Value{"language_codes": codesValue("fr-CA")}), nil)
		d := onlyError(t, resp.Diagnostics)
		if d.Summary() != flowMainNotListedSummary || !strings.Contains(d.Detail(), "the default") {
			t.Errorf("diagnostic = %v", d)
		}
	})

	t.Run("create with a main and no list", func(t *testing.T) {
		resp := runModifyPlan(t, with(createConfig, map[string]tftypes.Value{"main_language_code": tfString("fr-CA")}),
			with(createPlan, map[string]tftypes.Value{"main_language_code": tfString("fr-CA")}), nil)
		noDiags(t, resp.Diagnostics)
		if v := plannedList(t, resp, "language_codes"); !v.Equal(stringListValue([]string{"fr-CA"})) {
			t.Errorf("language_codes = %v, want [fr-CA]", v)
		}
	})

	// The adopted console flow: bilingual, an AI description, trained, a sensitive slot.
	adopted := map[string]tftypes.Value{
		"id":                 tfString(flowCreateTestID),
		"flow_id":            tfString(flowCreateTestID),
		"workspace_id":       tfString("test-workspace"),
		"nodes_json":         tfString(planNodesBefore),
		"ai_description":     tfString("Routes balance questions"),
		"language_codes":     codesValue("en-US", "fr-CA"),
		"untrained":          tfBool(false),
		"main_language_code": tfString("en-US"),
		"slot_types":         slots(tfBool(true)),
	}
	silent := map[string]tftypes.Value{
		"flow_id":    tfString(flowCreateTestID),
		"nodes_json": tfString(planNodesAfter),
		"slot_types": slots(tftypes.NewValue(tftypes.Bool, nil)),
	}
	replaced := with(adopted, map[string]tftypes.Value{"nodes_json": tfString(planNodesAfter)})

	t.Run("a silent replacement of the adopted flow is refused", func(t *testing.T) {
		resp := runModifyPlan(t, silent, replaced, adopted)
		d := onlyError(t, resp.Diagnostics)
		if d.Summary() != `Replacing flow "zzprobeFlow" would reset values this configuration does not set` {
			t.Errorf("summary = %q", d.Summary())
		}
		wantContains(t, d.Detail(),
			`ai_description = "Routes balance questions"`,
			`language_codes = ["en-US", "fr-CA"]`,
			`untrained = false`,
			`slot_types["customerId"].sensitive: true becomes false`,
			"Routing panel",
			"`nodes_json`",
			"translation table")
		if strings.Contains(d.Detail(), "main_language_code =") {
			t.Errorf("a main line for a main that is already the default:\n%s", d.Detail())
		}
	})

	t.Run("a replacement with every value declared", func(t *testing.T) {
		cfg := with(silent, map[string]tftypes.Value{
			"ai_description":     tfString("Routes balance questions"),
			"language_codes":     codesValue("en-US", "fr-CA"),
			"untrained":          tfBool(false),
			"main_language_code": tfString("en-US"),
			"slot_types":         slots(tfBool(true)),
		})
		noDiags(t, runModifyPlan(t, cfg, replaced, adopted).Diagnostics)
	})

	t.Run("a replacement with an explicit accept", func(t *testing.T) {
		cfg := with(silent, map[string]tftypes.Value{
			"ai_description": tfString(""),
			"language_codes": codesValue("en-US"),
			"untrained":      tfBool(true),
			"slot_types":     slots(tfBool(false)),
		})
		noDiags(t, runModifyPlan(t, cfg, replaced, adopted).Diagnostics)
	})

	// A flow this provider created with its defaults: existing users are unaffected.
	defaults := with(adopted, map[string]tftypes.Value{
		"ai_description": tftypes.NewValue(tftypes.String, nil),
		"language_codes": codesValue("en-US"),
		"untrained":      tfBool(true),
		"slot_types":     slots(tfBool(false)),
	})
	t.Run("a flow created with the defaults replaces freely", func(t *testing.T) {
		plan := with(defaults, map[string]tftypes.Value{"nodes_json": tfString(planNodesAfter)})
		noDiags(t, runModifyPlan(t, silent, plan, defaults).Diagnostics)
	})

	t.Run("replace reasons", func(t *testing.T) {
		inPlaceCfg := with(silent, map[string]tftypes.Value{"nodes_json": tfString(planNodesBefore)})
		for name, tc := range map[string]struct {
			plan  map[string]tftypes.Value
			fires bool
		}{
			"flow_id":               {with(adopted, map[string]tftypes.Value{"flow_id": tfString("zzprobeOther")}), true},
			"workspace_id":          {with(adopted, map[string]tftypes.Value{"workspace_id": tfString("other-workspace")}), true},
			"a changed slot list":   {with(adopted, map[string]tftypes.Value{"slot_types": slotsValue(t, s, customerSlot(tfBool(true)), map[string]tftypes.Value{"name": tfString("accountId"), "type": tfString("NLX.AlphaNumeric"), "sensitive": tfBool(false)})}), true},
			"an unknown nodes_json": {with(adopted, map[string]tftypes.Value{"nodes_json": unknownString()}), true},
			"an unknown slot list":  {with(adopted, map[string]tftypes.Value{"slot_types": unknownSlots(t, s)}), false},
			"a description edit":    {with(adopted, map[string]tftypes.Value{"description": tfString("after")}), false},
		} {
			t.Run(name, func(t *testing.T) {
				d := runModifyPlan(t, inPlaceCfg, tc.plan, adopted).Diagnostics
				fired := d.HasError() && strings.HasPrefix(d.Errors()[0].Summary(), "Replacing flow")
				if fired != tc.fires {
					t.Errorf("guard fired = %v, want %v: %v", fired, tc.fires, d)
				}
			})
		}
	})

	// State written before these attributes existed, and not refreshed.
	unrecorded := with(defaults, map[string]tftypes.Value{"language_codes": nullCodes()})
	t.Run("an unrecorded state refuses a silent replacement", func(t *testing.T) {
		plan := with(unrecorded, map[string]tftypes.Value{"nodes_json": tfString(planNodesAfter)})
		d := onlyError(t, runModifyPlan(t, silent, plan, unrecorded).Diagnostics)
		if d.Summary() != `Cannot tell what replacing flow "zzprobeFlow" would reset` {
			t.Errorf("summary = %q", d.Summary())
		}
		wantContains(t, d.Detail(), "-refresh=false")
		declared := with(silent, map[string]tftypes.Value{
			"ai_description": tfString("Routes balance questions"), "language_codes": codesValue("en-US"),
		})
		noDiags(t, runModifyPlan(t, declared, plan, unrecorded).Diagnostics)
	})

	t.Run("a French-main flow prints both language lines", func(t *testing.T) {
		state := with(defaults, map[string]tftypes.Value{
			"main_language_code": tfString("fr-CA"), "language_codes": codesValue("fr-CA"),
		})
		plan := with(state, map[string]tftypes.Value{"nodes_json": tfString(planNodesAfter)})
		d := onlyError(t, runModifyPlan(t, silent, plan, state).Diagnostics)
		wantContains(t, d.Detail(), `main_language_code = "fr-CA"`, `language_codes = ["fr-CA"]`, "translation table")
	})

	// A main language reset is a language reset on its own, so it carries the translation note even
	// when the configuration declares the list.
	t.Run("a main-only reset still names the translation table", func(t *testing.T) {
		state := with(defaults, map[string]tftypes.Value{
			"main_language_code": tfString("fr-CA"), "language_codes": codesValue("en-US", "fr-CA"),
		})
		plan := with(state, map[string]tftypes.Value{"nodes_json": tfString(planNodesAfter)})
		cfg := with(silent, map[string]tftypes.Value{"language_codes": codesValue("en-US", "fr-CA")})
		d := onlyError(t, runModifyPlan(t, cfg, plan, state).Diagnostics)
		wantContains(t, d.Detail(), `main_language_code: "fr-CA" becomes "en-US"`, `main_language_code = "fr-CA"`,
			"translation table")
		if strings.Contains(d.Detail(), "language_codes:") {
			t.Errorf("a language_codes reset for a list the configuration declares:\n%s", d.Detail())
		}
	})

	// A main-language change made during a replacement is judged against what the same change makes
	// in place: the other languages move with the main (deriveLanguageCodes). The guard used to
	// compare with the flow's current list, so it refused a single-language main change the in-place
	// path accepts, and the line it printed left out the configured main, which ValidateConfig then
	// rejected because the main was not in the list.
	validate := func(t *testing.T, cfg map[string]tftypes.Value) diag.Diagnostics {
		t.Helper()
		var resp resource.ValidateConfigResponse
		(&flowResource{}).ValidateConfig(t.Context(), resource.ValidateConfigRequest{
			Config: tfsdk.Config{Schema: s, Raw: objectOf(t, s, cfg)},
		}, &resp)
		return resp.Diagnostics
	}
	t.Run("a single-language main change during a replacement is no reset", func(t *testing.T) {
		plan := with(defaults, map[string]tftypes.Value{
			"nodes_json": tfString(planNodesAfter), "main_language_code": tfString("fr-CA"),
		})
		cfg := with(silent, map[string]tftypes.Value{"main_language_code": tfString("fr-CA")})
		noDiags(t, runModifyPlan(t, cfg, plan, defaults).Diagnostics)
	})
	t.Run("a main change during a replacement prints a list that passes validation", func(t *testing.T) {
		state := with(defaults, map[string]tftypes.Value{"language_codes": codesValue("en-US", "fr-CA")})
		plan := with(state, map[string]tftypes.Value{
			"nodes_json": tfString(planNodesAfter), "main_language_code": tfString("en-GB"),
		})
		cfg := with(silent, map[string]tftypes.Value{"main_language_code": tfString("en-GB")})
		d := onlyError(t, runModifyPlan(t, cfg, plan, state).Diagnostics)
		wantContains(t, d.Detail(),
			`language_codes: ["en-US", "fr-CA"] becomes ["en-GB"]`,
			`language_codes = ["en-GB", "fr-CA"]`,
			"for example `language_codes = [\"en-GB\"]`")
		if strings.Contains(d.Detail(), `language_codes = ["en-US", "fr-CA"]`) {
			t.Errorf("the line to keep leaves out the configured main language:\n%s", d.Detail())
		}

		// Pasting the printed line passes ValidateConfig and the guard both.
		pasted := with(cfg, map[string]tftypes.Value{"language_codes": codesValue("en-GB", "fr-CA")})
		if vd := validate(t, pasted); vd.HasError() {
			t.Errorf("the printed line fails validation: %v", vd)
		}
		noDiags(t, runModifyPlan(t, pasted, with(plan, map[string]tftypes.Value{
			"language_codes": codesValue("en-GB", "fr-CA"),
		}), state).Diagnostics)
	})
	t.Run("a main change to a listed language during a replacement keeps the list", func(t *testing.T) {
		state := with(defaults, map[string]tftypes.Value{"language_codes": codesValue("en-US", "fr-CA")})
		plan := with(state, map[string]tftypes.Value{
			"nodes_json": tfString(planNodesAfter), "main_language_code": tfString("fr-CA"),
		})
		cfg := with(silent, map[string]tftypes.Value{"main_language_code": tfString("fr-CA")})
		d := onlyError(t, runModifyPlan(t, cfg, plan, state).Diagnostics)
		wantContains(t, d.Detail(), `language_codes = ["en-US", "fr-CA"]`)
	})

	inPlaceCfg := map[string]tftypes.Value{
		"flow_id":    tfString(flowCreateTestID),
		"nodes_json": tfString(planNodesBefore),
		"slot_types": slots(tftypes.NewValue(tftypes.Bool, nil)),
	}
	// The service applies a clear of the AI description and ignores one of the description.
	t.Run("an AI description clears in place, a description does not", func(t *testing.T) {
		state := with(adopted, map[string]tftypes.Value{"ai_description": tfString("x"), "description": tfString("d")})
		emptied := func(attr string) (cfg, plan map[string]tftypes.Value) {
			empty := map[string]tftypes.Value{attr: tfString("")}
			return with(inPlaceCfg, empty), with(state, empty)
		}
		cfg, plan := emptied("ai_description")
		noDiags(t, runModifyPlan(t, cfg, plan, state).Diagnostics)

		cfg, plan = emptied("description")
		d := onlyError(t, runModifyPlan(t, cfg, plan, state).Diagnostics)
		if d.Summary() != ignoredClearSummary("description") || !diagOnPath(diag.Diagnostics{d}, path.Root("description")) {
			t.Errorf("diagnostic = %v", d)
		}
		// A flow without one has nothing to clear.
		bare := with(state, map[string]tftypes.Value{"description": tfString("")})
		noDiags(t, runModifyPlan(t, cfg, plan, bare).Diagnostics)
	})

	t.Run("a flow without an AI description plans null, not unknown", func(t *testing.T) {
		plan := with(defaults, map[string]tftypes.Value{"description": tfString("after"), "ai_description": unknownString()})
		resp := runModifyPlan(t, inPlaceCfg, plan, defaults)
		noDiags(t, resp.Diagnostics)
		if v := plannedString(t, resp, path.Root("ai_description")); v.IsUnknown() || !v.IsNull() {
			t.Errorf("ai_description = %v, want a known null", v)
		}
	})

	t.Run("a main change keeps the other languages", func(t *testing.T) {
		cfg := with(inPlaceCfg, map[string]tftypes.Value{"main_language_code": tfString("en-GB")})
		plan := with(adopted, map[string]tftypes.Value{"main_language_code": tfString("en-GB")})
		resp := runModifyPlan(t, cfg, plan, adopted)
		noDiags(t, resp.Diagnostics)
		if v := plannedList(t, resp, "language_codes"); !v.Equal(stringListValue([]string{"en-GB", "fr-CA"})) {
			t.Errorf("language_codes = %v, want [en-GB fr-CA]", v)
		}
	})

	t.Run("a main change on an unrecorded state", func(t *testing.T) {
		cfg := with(inPlaceCfg, map[string]tftypes.Value{"main_language_code": tfString("en-GB")})
		plan := with(unrecorded, map[string]tftypes.Value{"main_language_code": tfString("en-GB")})
		d := onlyError(t, runModifyPlan(t, cfg, plan, unrecorded).Diagnostics)
		if d.Summary() != flowLanguagesSummary || !diagOnPath(diag.Diagnostics{d}, path.Root("language_codes")) {
			t.Errorf("diagnostic = %v", d)
		}
	})

	t.Run("the membership check judges only configuration", func(t *testing.T) {
		cfg := with(inPlaceCfg, map[string]tftypes.Value{"language_codes": codesValue("fr-CA")})
		plan := with(defaults, map[string]tftypes.Value{"language_codes": codesValue("fr-CA")})
		d := onlyError(t, runModifyPlan(t, cfg, plan, defaults).Diagnostics)
		if d.Summary() != flowMainNotListedSummary || !strings.Contains(d.Detail(), "the flow's current value") {
			t.Errorf("diagnostic = %v", d)
		}

		// The service's own data is never judged: a flow whose list leaves out its main is its own
		// business until the configuration writes a list.
		odd := with(defaults, map[string]tftypes.Value{"language_codes": codesValue("fr-CA")})
		noDiags(t, runModifyPlan(t, inPlaceCfg, odd, odd).Diagnostics)
	})

	// A main language interpolated from something unknown. The list derived from it cannot be known
	// either, and UseStateForUnknown has already copied the state's list in; planning that known value
	// would make the apply-time re-plan, which derives the list from the now-known main, an
	// inconsistent final plan.
	t.Run("an unknown main leaves the derived list unknown", func(t *testing.T) {
		cfg := with(inPlaceCfg, map[string]tftypes.Value{"main_language_code": unknownString()})
		plan := with(adopted, map[string]tftypes.Value{"main_language_code": unknownString()})
		resp := runModifyPlan(t, cfg, plan, adopted)
		noDiags(t, resp.Diagnostics)
		if v := plannedList(t, resp, "language_codes"); !v.IsUnknown() {
			t.Errorf("language_codes = %v, want unknown until the main language is", v)
		}
	})

	t.Run("destroy", func(t *testing.T) {
		noDiags(t, runModifyPlan(t, inPlaceCfg, nil, adopted).Diagnostics)
	})
}

func TestDeriveLanguageCodes(t *testing.T) {
	for _, tc := range []struct {
		codes         []string
		oldMain, main string
		want          []string
	}{
		{[]string{"en-US"}, "en-US", "en-GB", []string{"en-GB"}},
		{[]string{"en-US", "fr-CA"}, "en-US", "en-GB", []string{"en-GB", "fr-CA"}},
		{[]string{"en-US", "fr-CA"}, "en-US", "fr-CA", []string{"en-US", "fr-CA"}},
		{[]string{"fr-CA"}, "en-US", "en-GB", []string{"en-GB", "fr-CA"}},
		{[]string{}, "x", "fr-CA", []string{"fr-CA"}},
	} {
		in := slices.Clone(tc.codes)
		if got := deriveLanguageCodes(tc.codes, tc.oldMain, tc.main); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("deriveLanguageCodes(%v, %s, %s) = %v, want %v", tc.codes, tc.oldMain, tc.main, got, tc.want)
		}
		if !reflect.DeepEqual(in, tc.codes) {
			t.Errorf("deriveLanguageCodes modified its input: %v became %v", in, tc.codes)
		}
	}
}

// TestFlowReplaceAttrsMatchSchema pins flowReplaceAttrs, which the guard uses to recompute
// replacement, to what the schema's modifiers actually do. A replace-forcing attribute missing from
// the list is a replacement the guard never sees: the create half is then planned from configuration
// alone and drops what the configuration does not set, which is the defect the guard exists for.
//
// The pin is behavioral. It runs every top-level attribute's modifiers through an update that
// changes the configured value and asks which of them request replacement. It used to compare each
// modifier's Description with plain RequiresReplace's, and that missed every conditional variant:
// RequiresReplaceIfConfigured on ai_description, or listplanmodifier.RequiresReplace on
// language_codes, left the whole suite green while an in-place edit of either re-created the flow and
// dropped its other languages. The last subtest proves this version catches each shape.
func TestFlowReplaceAttrsMatchSchema(t *testing.T) {
	s := flowSchemaForTest(t)
	var forced []string
	for name := range s.Attributes {
		if flowAttrForcesReplace(t, s, name) {
			forced = append(forced, name)
		}
	}
	sort.Strings(forced)
	want := slices.Clone(flowReplaceAttrs)
	sort.Strings(want)
	if !reflect.DeepEqual(forced, want) {
		t.Errorf("replace-forcing attributes = %v, flowReplaceAttrs = %v", forced, want)
	}
	for _, name := range []string{"ai_description", "language_codes"} {
		if slices.Contains(forced, name) {
			t.Errorf("%s forces replacement: changing it must never re-create a flow, it is changed in place by a PATCH", name)
		}
	}

	t.Run("the pin catches every replace-forcing modifier shape", func(t *testing.T) {
		alwaysReplace := func(_ context.Context, _ planmodifier.StringRequest, resp *stringplanmodifier.RequiresReplaceIfFuncResponse) {
			resp.RequiresReplace = true
		}
		for name, add := range map[string]func(schema.Attribute) schema.Attribute{
			"ai_description": func(a schema.Attribute) schema.Attribute {
				at := a.(schema.StringAttribute)
				at.PlanModifiers = append(slices.Clone(at.PlanModifiers), stringplanmodifier.RequiresReplaceIfConfigured())
				return at
			},
			"description": func(a schema.Attribute) schema.Attribute {
				at := a.(schema.StringAttribute)
				at.PlanModifiers = append(slices.Clone(at.PlanModifiers), stringplanmodifier.RequiresReplaceIf(alwaysReplace, "", ""))
				return at
			},
			"main_language_code": func(a schema.Attribute) schema.Attribute {
				at := a.(schema.StringAttribute)
				at.PlanModifiers = append(slices.Clone(at.PlanModifiers), stringplanmodifier.RequiresReplace())
				return at
			},
			"language_codes": func(a schema.Attribute) schema.Attribute {
				at := a.(schema.ListAttribute)
				at.PlanModifiers = append(slices.Clone(at.PlanModifiers), listplanmodifier.RequiresReplace())
				return at
			},
			"untrained": func(a schema.Attribute) schema.Attribute {
				at := a.(schema.BoolAttribute)
				at.PlanModifiers = append(slices.Clone(at.PlanModifiers), boolplanmodifier.RequiresReplace())
				return at
			},
		} {
			mutated := s
			mutated.Attributes = maps.Clone(s.Attributes)
			mutated.Attributes[name] = add(s.Attributes[name])
			if !flowAttrForcesReplace(t, mutated, name) {
				t.Errorf("a replace-forcing modifier added to %s went unnoticed", name)
			}
			if flowAttrForcesReplace(t, s, name) {
				t.Errorf("%s forces replacement in the real schema", name)
			}
		}
	})
}

// flowAttrForcesReplace runs one top-level attribute's plan modifiers, in order and chained the way
// the framework runs them, through an update of an existing flow whose configuration changes that
// attribute, and reports whether any of them asked for replacement. Config, plan and state are full
// objects, because the framework's conditional modifiers read them to tell an update from a create.
func flowAttrForcesReplace(t *testing.T, s schema.Schema, name string) bool {
	t.Helper()
	ctx := t.Context()
	a := s.Attributes[name]
	before, after := replaceProbeValues(t, name, a.GetType().TerraformType(ctx))
	cfg := tfsdk.Config{Schema: s, Raw: objectOf(t, s, map[string]tftypes.Value{name: after})}
	plan := tfsdk.Plan{Schema: s, Raw: objectOf(t, s, map[string]tftypes.Value{name: after})}
	state := tfsdk.State{Schema: s, Raw: objectOf(t, s, map[string]tftypes.Value{name: before})}
	value := func(v tftypes.Value) attr.Value {
		t.Helper()
		av, err := a.GetType().ValueFromTerraform(ctx, v)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return av
	}
	p := path.Root(name)
	forced := false
	switch at := a.(type) {
	case schema.StringAttribute:
		req := planmodifier.StringRequest{Path: p, Config: cfg, Plan: plan, State: state,
			ConfigValue: value(after).(types.String), PlanValue: value(after).(types.String), StateValue: value(before).(types.String)}
		for _, pm := range at.PlanModifiers {
			resp := &planmodifier.StringResponse{PlanValue: req.PlanValue}
			pm.PlanModifyString(ctx, req, resp)
			forced = forced || resp.RequiresReplace
			req.PlanValue = resp.PlanValue
		}
	case schema.BoolAttribute:
		req := planmodifier.BoolRequest{Path: p, Config: cfg, Plan: plan, State: state,
			ConfigValue: value(after).(types.Bool), PlanValue: value(after).(types.Bool), StateValue: value(before).(types.Bool)}
		for _, pm := range at.PlanModifiers {
			resp := &planmodifier.BoolResponse{PlanValue: req.PlanValue}
			pm.PlanModifyBool(ctx, req, resp)
			forced = forced || resp.RequiresReplace
			req.PlanValue = resp.PlanValue
		}
	case schema.ListAttribute:
		forced = listModifiersForceReplace(ctx, at.PlanModifiers, planmodifier.ListRequest{Path: p, Config: cfg, Plan: plan, State: state,
			ConfigValue: value(after).(types.List), PlanValue: value(after).(types.List), StateValue: value(before).(types.List)})
	case schema.ListNestedAttribute:
		forced = listModifiersForceReplace(ctx, at.PlanModifiers, planmodifier.ListRequest{Path: p, Config: cfg, Plan: plan, State: state,
			ConfigValue: value(after).(types.List), PlanValue: value(after).(types.List), StateValue: value(before).(types.List)})
	case schema.SingleNestedAttribute:
		req := planmodifier.ObjectRequest{Path: p, Config: cfg, Plan: plan, State: state,
			ConfigValue: value(after).(types.Object), PlanValue: value(after).(types.Object), StateValue: value(before).(types.Object)}
		for _, pm := range at.PlanModifiers {
			resp := &planmodifier.ObjectResponse{PlanValue: req.PlanValue}
			pm.PlanModifyObject(ctx, req, resp)
			forced = forced || resp.RequiresReplace
			req.PlanValue = resp.PlanValue
		}
	default:
		t.Fatalf("acxd_flow.%s is a %T, which flowAttrForcesReplace cannot drive: teach it the kind, or the pin skips the attribute", name, a)
	}
	return forced
}

func listModifiersForceReplace(ctx context.Context, mods []planmodifier.List, req planmodifier.ListRequest) bool {
	forced := false
	for _, pm := range mods {
		resp := &planmodifier.ListResponse{PlanValue: req.PlanValue}
		pm.PlanModifyList(ctx, req, resp)
		forced = forced || resp.RequiresReplace
		req.PlanValue = resp.PlanValue
	}
	return forced
}

// replaceProbeValues returns two different values of typ, a before and an after, to drive an
// attribute's modifiers through a change. A list's after holds an extra element, so a modifier that
// ignores order still sees a change.
func replaceProbeValues(t *testing.T, name string, typ tftypes.Type) (before, after tftypes.Value) {
	t.Helper()
	object := func(ot tftypes.Object, suffix string) tftypes.Value {
		vals := make(map[string]tftypes.Value, len(ot.AttributeTypes))
		for n, at := range ot.AttributeTypes {
			switch {
			case at.Is(tftypes.String):
				vals[n] = tftypes.NewValue(at, "zzprobe"+suffix)
			case at.Is(tftypes.Bool):
				vals[n] = tftypes.NewValue(at, false)
			case at.Is(tftypes.List{ElementType: tftypes.String}):
				vals[n] = tftypes.NewValue(at, []tftypes.Value{tftypes.NewValue(tftypes.String, "zzprobe"+suffix)})
			default:
				t.Fatalf("%s.%s: no probe value for %s", name, n, at)
			}
		}
		return tftypes.NewValue(ot, vals)
	}
	switch tt := typ.(type) {
	case tftypes.Object:
		return object(tt, "A"), object(tt, "B")
	case tftypes.List:
		switch et := tt.ElementType.(type) {
		case tftypes.Object:
			first := object(et, "A")
			return tftypes.NewValue(tt, []tftypes.Value{first}), tftypes.NewValue(tt, []tftypes.Value{first, object(et, "B")})
		default:
			if et.Is(tftypes.String) {
				return tftypes.NewValue(tt, []tftypes.Value{tfString("en-US")}),
					tftypes.NewValue(tt, []tftypes.Value{tfString("en-US"), tfString("fr-CA")})
			}
		}
	default:
		switch {
		case typ.Is(tftypes.String):
			return tftypes.NewValue(typ, "zzprobeBefore"), tftypes.NewValue(typ, "zzprobeAfter")
		case typ.Is(tftypes.Bool):
			return tftypes.NewValue(typ, false), tftypes.NewValue(typ, true)
		}
	}
	t.Fatalf("acxd_flow.%s: no probe values for %s; teach replaceProbeValues the type, or the pin skips the attribute", name, typ)
	return before, after
}

// The plan treats a reorder alone as no change, as Read does: an import adopts the service's order,
// and a configuration listing the same codes in another order planned an update and sent a PATCH
// that only reordered the list.
func TestLanguageCodesSameMembers(t *testing.T) {
	enFr := stringListValue([]string{"en-US", "fr-CA"})
	frEn := stringListValue([]string{"fr-CA", "en-US"})
	plan := func(config, state types.List) types.List {
		req := planmodifier.ListRequest{Path: path.Root("language_codes"), ConfigValue: config, PlanValue: config, StateValue: state}
		resp := &planmodifier.ListResponse{PlanValue: req.PlanValue}
		languageCodesSameMembers{}.PlanModifyList(t.Context(), req, resp)
		return resp.PlanValue
	}
	unknown := types.ListUnknown(types.StringType)
	null := types.ListNull(types.StringType)
	for name, tc := range map[string]struct{ config, state, want types.List }{
		"a reorder plans the prior order":      {frEn, enFr, enFr},
		"a membership change plans as written": {stringListValue([]string{"en-US"}), enFr, stringListValue([]string{"en-US"})},
		"an added code plans as written":       {stringListValue([]string{"fr-CA", "en-US", "en-GB"}), enFr, stringListValue([]string{"fr-CA", "en-US", "en-GB"})},
		"a create plans as written":            {frEn, null, frEn},
		"an unknown configuration is left":     {unknown, enFr, unknown},
		"an unchanged list is left":            {enFr, enFr, enFr},
	} {
		if got := plan(tc.config, tc.state); !got.Equal(tc.want) {
			t.Errorf("%s: planned %v, want %v", name, got, tc.want)
		}
	}
	// A null configuration is left to UseStateForUnknown and ModifyPlan: the modifier never invents a
	// list from state for an attribute the configuration does not set.
	req := planmodifier.ListRequest{ConfigValue: null, PlanValue: unknown, StateValue: enFr}
	resp := &planmodifier.ListResponse{PlanValue: unknown}
	languageCodesSameMembers{}.PlanModifyList(t.Context(), req, resp)
	if !resp.PlanValue.IsUnknown() {
		t.Errorf("a null configuration planned %v", resp.PlanValue)
	}

	la := flowSchemaForTest(t).Attributes["language_codes"].(schema.ListAttribute)
	if !slices.ContainsFunc(la.PlanModifiers, func(m planmodifier.List) bool { _, ok := m.(languageCodesSameMembers); return ok }) {
		t.Error("language_codes does not carry languageCodesSameMembers, so a reorder alone plans an update again")
	}
}

// TestFlowSchema_SilentComputedKeepsStateInPlace pins the modifiers that keep an in-place edit in
// place (see the note on Schema). Without them an omitted `untrained` or `main_language_code` was
// overwritten with the default on every in-place edit, and an omitted slot `sensitive` turned a
// description edit into a replacement.
func TestFlowSchema_SilentComputedKeepsStateInPlace(t *testing.T) {
	ctx := context.Background()
	sch := flowSchemaForTest(t)
	keepsString := func(a schema.Attribute) bool {
		want := stringplanmodifier.UseStateForUnknown().Description(ctx)
		at, ok := a.(schema.StringAttribute)
		if !ok {
			return false
		}
		for _, pm := range at.PlanModifiers {
			if pm.Description(ctx) == want {
				return true
			}
		}
		return false
	}
	keepsBool := func(a schema.Attribute) bool {
		want := boolplanmodifier.UseStateForUnknown().Description(ctx)
		at, ok := a.(schema.BoolAttribute)
		if !ok {
			return false
		}
		for _, pm := range at.PlanModifiers {
			if pm.Description(ctx) == want {
				return true
			}
		}
		return false
	}
	keepsList := func(a schema.Attribute) bool {
		want := listplanmodifier.UseStateForUnknown().Description(ctx)
		at, ok := a.(schema.ListAttribute)
		if !ok {
			return false
		}
		for _, pm := range at.PlanModifiers {
			if pm.Description(ctx) == want {
				return true
			}
		}
		return false
	}
	if !keepsBool(sch.Attributes["untrained"]) {
		t.Error("untrained has no UseStateForUnknown")
	}
	if !keepsString(sch.Attributes["main_language_code"]) {
		t.Error("main_language_code has no UseStateForUnknown")
	}
	if !keepsString(sch.Attributes["ai_description"]) {
		t.Error("ai_description has no UseStateForUnknown")
	}
	if !keepsList(sch.Attributes["language_codes"]) {
		t.Error("language_codes has no UseStateForUnknown")
	}
	slotsAttr, ok := sch.Attributes["slot_types"].(schema.ListNestedAttribute)
	if !ok || !keepsBool(slotsAttr.NestedObject.Attributes["sensitive"]) {
		t.Error("slot_types[].sensitive has no UseStateForUnknown: an omitted sensitive turns a description edit into a replacement")
	}
}
