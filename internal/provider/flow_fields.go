// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Flow fields a replacement used to drop: the flow's metadata (folder path and tags), its context
// variables, its MCP configuration, and each slot's regex and examples. The service stores and returns
// all of them, and a PATCH that leaves them out keeps them (measured live 2026-12-23), so they were
// safe across in-place updates. But nodes_json and slot_types force replacement, and a replacement
// creates the new flow from configuration alone, so before 1.7.0 every node edit to a flow organized
// or configured in the console silently erased them.
//
// Each is Optional+Computed: refreshed on read, kept when omitted, changed in place where the API
// allows (metadata, context variables, MCP), and covered by the replacement guard, which refuses a
// replacement that would drop one the configuration does not set and prints the line to add.

// flowContextVariableTypes is the FlowContextVariableType enum.
var flowContextVariableTypes = []string{"text", "number", "boolean"}

var flowMetadataAttrTypes = map[string]attr.Type{
	"path": types.StringType,
	"tags": types.ListType{ElemType: types.StringType},
}

var flowContextVariableAttrTypes = map[string]attr.Type{
	"name": types.StringType,
	"type": types.StringType,
}

func flowObject(ctx context.Context, r flowAttrReader, name string, d *diag.Diagnostics) types.Object {
	var v types.Object
	d.Append(r.GetAttribute(ctx, path.Root(name), &v)...)
	return v
}

// flowMetadataFromWire settles `metadata` from a flow record. An absent or empty record reads as null,
// except that a prior value that is itself empty is kept, so a configuration that wrote one does not
// see a diff no apply can settle.
func flowMetadataFromWire(prior types.Object, v any) types.Object {
	m, _ := v.(map[string]any)
	p, _ := m["path"].(string)
	tags := stringsFromAny(m["tags"])
	priorPath, priorTags := types.StringNull(), types.ListNull(types.StringType)
	if isKnown(prior) {
		if s, ok := prior.Attributes()["path"].(types.String); ok {
			priorPath = s
		}
		if l, ok := prior.Attributes()["tags"].(types.List); ok {
			priorTags = l
		}
	}
	outPath := types.StringNull()
	switch {
	case p != "":
		outPath = types.StringValue(p)
	case isKnown(priorPath) && priorPath.ValueString() == "":
		outPath = priorPath
	}
	outTags := types.ListNull(types.StringType)
	switch {
	case len(tags) > 0:
		outTags = types.ListValueMust(types.StringType, stringValues(tags))
	case isKnown(priorTags) && len(priorTags.Elements()) == 0:
		outTags = priorTags
	}
	// No metadata at all reads as null. Metadata the service returns emptied, as a clear leaves it
	// (`{"path":"","tags":[]}`), reads as {}, so `metadata = {}` imports and refreshes clean.
	if outPath.IsNull() && outTags.IsNull() && !isKnown(prior) && m == nil {
		return types.ObjectNull(flowMetadataAttrTypes)
	}
	return types.ObjectValueMust(flowMetadataAttrTypes, map[string]attr.Value{"path": outPath, "tags": outTags})
}

func stringValues(in []types.String) []attr.Value {
	out := make([]attr.Value, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

// flowMetadataToWire is `metadata` as the API takes it, or nil when the configuration does not set it.
//
// Both keys are always sent. The service ignores a PATCH of `metadata: {}` or `null` and keeps what it
// holds, but `{ "path": "", "tags": [] }` clears it (measured live 2026-12-23). So a declared object
// is authoritative for both fields: one it leaves out is sent empty, and `metadata = {}` clears.
func flowMetadataToWire(o types.Object) map[string]any {
	if !isKnown(o) {
		return nil
	}
	out := map[string]any{"path": "", "tags": []any{}}
	if s, ok := o.Attributes()["path"].(types.String); ok && isKnown(s) {
		out["path"] = s.ValueString()
	}
	if l, ok := o.Attributes()["tags"].(types.List); ok && isKnown(l) {
		out["tags"] = listStrings(l)
	}
	return out
}

func flowContextVariableType() types.ObjectType {
	return types.ObjectType{AttrTypes: flowContextVariableAttrTypes}
}

// flowContextVariablesFromWire settles `context_variables` from a flow record, with the same
// empty-versus-null rule as metadata.
func flowContextVariablesFromWire(prior types.List, v any) types.List {
	raw, _ := v.([]any)
	vals := make([]attr.Value, 0, len(raw))
	for _, it := range raw {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		vals = append(vals, types.ObjectValueMust(flowContextVariableAttrTypes, map[string]attr.Value{
			"name": dsString(m, "name"),
			"type": dsString(m, "type"),
		}))
	}
	if len(vals) == 0 {
		if isKnown(prior) && len(prior.Elements()) == 0 {
			return prior
		}
		return types.ListNull(flowContextVariableType())
	}
	return types.ListValueMust(flowContextVariableType(), vals)
}

// flowContextVariablesToWire is `contextVariables` as the API takes it, or nil when not set.
func flowContextVariablesToWire(l types.List) []any {
	if !isKnown(l) {
		return nil
	}
	out := make([]any, 0, len(l.Elements()))
	for _, e := range l.Elements() {
		o, ok := e.(types.Object)
		if !ok || !isKnown(o) {
			continue
		}
		cv := map[string]any{}
		if s, ok := o.Attributes()["name"].(types.String); ok && isKnown(s) {
			cv["name"] = s.ValueString()
		}
		if s, ok := o.Attributes()["type"].(types.String); ok && isKnown(s) {
			cv["type"] = s.ValueString()
		}
		out = append(out, cv)
	}
	return out
}

// flowMCPFromWire settles `mcp_json` from a flow record. A prior value that means the same JSON is
// kept verbatim, so formatting never shows as a diff.
func flowMCPFromWire(prior types.String, v any) types.String {
	m, _ := v.(map[string]any)
	if len(m) == 0 {
		if isKnown(prior) && strings.TrimSpace(prior.ValueString()) == "{}" {
			return prior
		}
		return types.StringNull()
	}
	if isKnown(prior) {
		var p any
		if json.Unmarshal([]byte(prior.ValueString()), &p) == nil && reflect.DeepEqual(p, any(m)) {
			return prior
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return prior
	}
	return types.StringValue(string(b))
}

// flowMCPToWire parses `mcp_json`, or returns nil when it is not set.
func flowMCPToWire(s types.String) (any, error) {
	if !isKnown(s) || strings.TrimSpace(s.ValueString()) == "" {
		return nil, nil
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(s.ValueString()), &v); err != nil {
		return nil, fmt.Errorf("mcp_json is not a JSON object: %w", err)
	}
	return v, nil
}

// refreshKeyedList is refreshKeyedBool for a string list, where [] plays the part of false.
func refreshKeyedList(prior types.List, v any) types.List {
	vals := stringsFromAny(v)
	if len(vals) > 0 {
		return types.ListValueMust(types.StringType, stringValues(vals))
	}
	if isKnown(prior) && len(prior.Elements()) == 0 {
		return prior
	}
	return types.ListNull(types.StringType)
}

// slotByName returns the slot of that name, and whether there is one.
func slotByName(slots []slotTypeModel, name string) (slotTypeModel, bool) {
	for _, s := range slots {
		if s.Name.ValueString() == name {
			return s, true
		}
	}
	return slotTypeModel{}, false
}

// flowFieldResets adds, to the replacement guard's lists, every flow field this file covers that the
// configuration omits and the flow holds now: what the replacement would reset, and the line that
// carries it over.
func flowFieldResets(ctx context.Context, cfg, state flowAttrReader, d *diag.Diagnostics) (resets, keeps []string) {
	if cfgMeta, stMeta := flowObject(ctx, cfg, "metadata", d), flowObject(ctx, state, "metadata", d); cfgMeta.IsNull() && isKnown(stMeta) {
		if w := flowMetadataToWire(stMeta); w["path"] != "" || len(asSlice(w["tags"])) > 0 {
			line := hclFlowMetadata(stMeta)
			resets = append(resets, "metadata: "+line+" becomes none")
			keeps = append(keeps, "metadata = "+line)
		}
	}
	if cfgCV, stCV := flowList(ctx, cfg, "context_variables", d), flowList(ctx, state, "context_variables", d); cfgCV.IsNull() && isKnown(stCV) && len(stCV.Elements()) > 0 {
		line := hclContextVariables(stCV)
		resets = append(resets, "context_variables: "+line+" becomes none")
		keeps = append(keeps, "context_variables = "+line)
	}
	if cfgMCP, stMCP := flowString(ctx, cfg, "mcp_json", d), flowString(ctx, state, "mcp_json", d); cfgMCP.IsNull() && isKnown(stMCP) && strings.TrimSpace(stMCP.ValueString()) != "" && strings.TrimSpace(stMCP.ValueString()) != "{}" {
		resets = append(resets, "mcp_json: the flow's MCP configuration becomes none")
		keeps = append(keeps, "mcp_json = "+hclQuote(stMCP.ValueString()))
	}
	stSlots := flowSlots(ctx, state)
	for _, cs := range flowSlots(ctx, cfg) {
		if !isKnown(cs.Name) {
			continue
		}
		ss, ok := slotByName(stSlots, cs.Name.ValueString())
		if !ok {
			continue
		}
		at := "  # on the slot_types entry named " + hclQuote(cs.Name.ValueString())
		if cs.Regex.IsNull() && isKnown(ss.Regex) && ss.Regex.ValueString() != "" {
			resets = append(resets, "slot_types["+hclQuote(cs.Name.ValueString())+"].regex: "+hclQuote(ss.Regex.ValueString())+" becomes none")
			keeps = append(keeps, "regex = "+hclQuote(ss.Regex.ValueString())+at)
		}
		if cs.Examples.IsNull() && isKnown(ss.Examples) && len(ss.Examples.Elements()) > 0 {
			ex := listStringValues(ss.Examples)
			resets = append(resets, "slot_types["+hclQuote(cs.Name.ValueString())+"].examples: "+hclList(ex)+" becomes none")
			keeps = append(keeps, "examples = "+hclList(ex)+at)
		}
	}
	return resets, keeps
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func hclFlowMetadata(o types.Object) string {
	var parts []string
	if s, ok := o.Attributes()["path"].(types.String); ok && isKnown(s) {
		parts = append(parts, "path = "+hclQuote(s.ValueString()))
	}
	if l, ok := o.Attributes()["tags"].(types.List); ok && isKnown(l) {
		parts = append(parts, "tags = "+hclList(listStringValues(l)))
	}
	return "{ " + strings.Join(parts, ", ") + " }"
}

func hclContextVariables(l types.List) string {
	var items []string
	for _, e := range l.Elements() {
		o, ok := e.(types.Object)
		if !ok {
			continue
		}
		n, _ := o.Attributes()["name"].(types.String)
		t, _ := o.Attributes()["type"].(types.String)
		items = append(items, "{ name = "+hclQuote(n.ValueString())+", type = "+hclQuote(t.ValueString())+" }")
	}
	return "[" + strings.Join(items, ", ") + "]"
}
