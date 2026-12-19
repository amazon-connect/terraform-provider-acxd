// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

// Plan-time validation of a flow's node graph — the validator the SDK does not have.
//
// WHY THIS EXISTS. `ValidateFlow` was removed from the service and nothing replaced it: the route
// answers with the unmatched-route 403, and the upstream report was closed **by design** — build and deploy
// deliberately do not fail on an unresolved reference. Measured, not assumed: an application whose
// flow references a context variable that does not exist builds to `BUILT`, and the build response is
// 279 bytes carrying `applicationId, buildId, createdAt, languageSettings, status, updatedAt, version`
// and no warning of any kind. So there is nothing to surface and nothing to wait for. The console's
// Publish action is the only cross-resource validator that exists.
//
// WHAT THIS CAN AND CANNOT CHECK, because the boundary is Terraform's, not ours. A resource's
// ValidateConfig sees ITS OWN configuration and nothing else — not other resources, not the workspace.
// So the checks here are exactly those answerable from one flow:
//
//	CHECKED HERE (flow-local, no API call, works in `terraform validate`):
//	  - a user_choice node eliciting a slot type the flow does not declare
//	  - a childNodes edge pointing at a node id that is not in the graph
//	  - a start node that is missing, or duplicated
//	  - {System.capturedIntent} used on an untrained flow
//	  - a Generative Journey tool `timeoutMs` outside the model's 1 to 30000
//
//	NOT CHECKABLE HERE (needs the workspace, so it belongs in a build-time pre-flight):
//	  - a context variable referenced but never created
//	  - a data-request field referenced but absent from that request's responseSchema
//	  - a knowledge base referenced by name where an id is required
//	  - a redirect to a flow that does not exist or is not attached to the application
//
// The four unchecked ones are three of the five known failure modes, and they need a client.
// That is a build-resource pre-flight, not a plan-time validator; this file deliberately does not
// pretend to cover them.
//
// EVERY SHAPE HERE CAME FROM A REAL FLOW, read off the live service rather than the model, because the
// node graph is an untyped Document and the model says nothing about its contents:
//
//	user_choice -> metadata.choice.slotTypeId          e.g. "exampleMainIntent"
//	              metadata.choice.associatedSlotIds
//	redirect    -> metadata.redirect.{intentId,type}   type "flow" means another FLOW, not a node
//	any node    -> metadata.stateModifications[]       {name, type: "context", modification, value}
//	any node    -> childNodes[].nodeId                 the internal edges
//
// A WARNING, NOT AN ERROR, wherever a check could be wrong. These rules are inferred from observed
// data on an untyped shape, so a false positive would block a legitimate apply — the one outcome worse
// than the missing validation this replaces. Only structural certainties error: an edge to a node id
// that is not in the map cannot be right whatever the service does with it.

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Assert the flow resource keeps its validator: without this, dropping the method is a silent loss of
// every check below.
var _ resource.ResourceWithValidateConfig = &flowResource{}

// capturedIntentRe matches the redirect token that cannot resolve on an untrained flow.
var capturedIntentRe = regexp.MustCompile(`\{System\.capturedIntent\}`)

// flowFinding is one problem with a graph, kept separate from diagnostics so the checks are testable
// without a framework request.
type flowFinding struct {
	fatal   bool // true = error, false = warning; see the note on inference above
	summary string
	detail  string
}

// ValidateConfig runs the flow-local checks at plan time.
func (r *flowResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	// Attribute by attribute, not into flowModel: `slot_types` is a []slotTypeModel there, and a list
	// from a variable, a module input or another resource is unknown during validate and plan, which a
	// Go slice cannot hold ("Value Conversion Error").
	var codes, slots types.List
	var main, nodes types.String
	var untrained types.Bool
	d := &resp.Diagnostics
	d.Append(req.Config.GetAttribute(ctx, path.Root("language_codes"), &codes)...)
	d.Append(req.Config.GetAttribute(ctx, path.Root("main_language_code"), &main)...)
	d.Append(req.Config.GetAttribute(ctx, path.Root("nodes_json"), &nodes)...)
	d.Append(req.Config.GetAttribute(ctx, path.Root("untrained"), &untrained)...)
	d.Append(req.Config.GetAttribute(ctx, path.Root("slot_types"), &slots)...)
	if d.HasError() {
		return
	}
	// The main language must be one of the flow's languages. Checked here, before the nodes_json
	// early return below, so `terraform validate` reports it whatever nodes_json holds, and only
	// when both values are written in configuration: a main language the default or the flow's
	// current value supplies is judged by ModifyPlan instead, which can see them.
	if langs, ok := knownListStrings(codes); ok && isKnown(main) && !slices.Contains(langs, main.ValueString()) {
		d.AddAttributeError(path.Root("language_codes"), flowMainNotListedSummary,
			flowMainNotListedDetail(main.ValueString(), "", langs))
	}
	// Unknown at plan time is the normal case for a `nodes_json` built from other resources'
	// attributes. Nothing to check, and complaining would make the provider unusable with
	// interpolation.
	if !isKnown(nodes) || nodes.ValueString() == "" {
		return
	}
	// The graph check needs every declared slot name; with any of them unknown it cannot tell a
	// reference to a slot from a typo, so it waits until they are known.
	declared, ok := declaredSlotNames(slots)
	if !ok {
		return
	}
	for _, f := range validateFlowGraph(nodes.ValueString(), declared, untrained.ValueBool()) {
		if f.fatal {
			d.AddAttributeError(path.Root("nodes_json"), f.summary, f.detail)
			continue
		}
		d.AddAttributeWarning(path.Root("nodes_json"), f.summary, f.detail)
	}
}

// declaredSlotTypeNames collects what the flow says it can elicit. A slot type entry carries both
// `name` and `type` and live data has them equal, so both are accepted rather than guessing which one
// a user_choice node matches against.
// declaredSlotNames is the set of slot names and types a flow declares, and ok=false when the list or
// any name or type in it is unknown.
func declaredSlotNames(slots types.List) (map[string]bool, bool) {
	out := map[string]bool{}
	if slots.IsNull() {
		return out, true
	}
	if slots.IsUnknown() {
		return nil, false
	}
	for _, el := range slots.Elements() {
		obj, ok := el.(types.Object)
		if !ok || obj.IsNull() {
			continue
		}
		if obj.IsUnknown() {
			return nil, false
		}
		for _, key := range []string{"name", "type"} {
			v, _ := obj.Attributes()[key].(types.String)
			if v.IsUnknown() {
				return nil, false
			}
			if v.ValueString() != "" {
				out[v.ValueString()] = true
			}
		}
	}
	return out, true
}

// validateFlowGraph is the whole checker, taking plain values so it is testable directly.
func validateFlowGraph(nodesJSON string, declaredSlotTypes map[string]bool, untrained bool) []flowFinding {
	var nodes map[string]map[string]any
	if err := json.Unmarshal([]byte(nodesJSON), &nodes); err != nil {
		// Not this function's job: the resource already rejects invalid JSON with a better message,
		// and duplicating it here would produce two diagnostics for one mistake.
		return nil
	}
	if len(nodes) == 0 {
		return nil
	}
	var out []flowFinding

	// --- structural: edges must land on a node in this graph -----------------
	//
	// FATAL, because it cannot be a false positive: `childNodes[].nodeId` names a node in the same map
	// by construction, so a value that is not a key is a broken graph regardless of anything the
	// service might do. This is also the class most likely to arise from hand-editing an exported
	// flow, or from the provider's own friendly-key remapping being fed an unmapped name.
	var dangling []string
	starts := 0
	for id, n := range nodes {
		if t, _ := n["type"].(string); t == "start" {
			starts++
		}
		for _, child := range asList(n["childNodes"]) {
			c, ok := child.(map[string]any)
			if !ok {
				continue
			}
			target, _ := c["nodeId"].(string)
			if target == "" {
				continue
			}
			if _, exists := nodes[target]; !exists {
				dangling = append(dangling, fmt.Sprintf("%s -> %s", id, target))
			}
		}
	}
	if len(dangling) > 0 {
		sort.Strings(dangling)
		out = append(out, flowFinding{
			fatal:   true,
			summary: "Flow has edges pointing at nodes that do not exist",
			detail: "These `childNodes` edges name a node id that is not a key in `nodes_json`, so the " +
				"conversation cannot traverse them:\n\n  " + strings.Join(dangling, "\n  ") +
				"\n\nThe service accepts this and the application still builds to `BUILT`, so nothing " +
				"downstream will tell you. Fix the id, or add the missing node.",
		})
	}

	// --- a basic node's next step must be a node ----------------------------
	//
	// A WARNING, scoped to what was measured. Live through Amazon Connect (2026-12-18): a welcome flow
	// `start -> basic` whose basic node's child has no `nodeId` built, deployed, and then answered every
	// chat with the application's ACXD.Fallback reply ("I'm experiencing some technical difficulties"),
	// while the same flow ending on an `end` node greeted the customer. The provider's own examples used
	// to end that way. Other node types were not tested, so they are not flagged, and it stays a warning
	// because the service accepts the graph.
	//
	// A basic node with NO childNodes at all is the same dead end: the runtime treats any basic node it
	// cannot leave as a misconfiguration and reroutes to the fallback flow. The one exception is a flow
	// invoked as an MCP tool, where a basic leaf is the flow's return value, which the detail says.
	var openEnded []string
	for _, id := range sortedKeys(nodes) {
		n := nodes[id]
		if t, _ := n["type"].(string); t != "basic" {
			continue
		}
		children := asList(n["childNodes"])
		if len(children) == 0 {
			openEnded = append(openEnded, id)
			continue
		}
		for _, child := range children {
			if c, ok := child.(map[string]any); ok {
				if target, _ := c["nodeId"].(string); target == "" {
					openEnded = append(openEnded, id)
					break
				}
			}
		}
	}
	if len(openEnded) > 0 {
		out = append(out, flowFinding{
			summary: "Basic node's next step has no node",
			detail: "These `basic` nodes have no edge to a node, either no `childNodes` or a `childNodes` entry with no `nodeId`:\n\n  " +
				strings.Join(openEnded, "\n  ") +
				"\n\nThe service accepts this and the application builds and deploys, but at runtime the conversation " +
				"falls back to the application's \"technical difficulties\" reply instead of continuing (verified " +
				"through Amazon Connect). End the flow on an `end` node instead:\n\n" +
				"  childNodes = [{ nodeId = \"<end node id>\", conditions = [] }]\n" +
				"  \"<end node id>\" = { nodeId = \"<end node id>\", type = \"end\", childNodes = [] }\n\n" +
				"The exception is a flow used as an MCP tool, where a `basic` node with no `childNodes` returns its " +
				"messages to the calling agent.",
		})
	}

	// --- a waiting node must not have an edge that always matches ----------
	//
	// A WARNING. The runtime evaluates a node's edges as soon as it reaches the node and follows the
	// first that matches, and an edge with no conditions always matches. A `user_input`, `user_choice`
	// or `intent_capture` node waits for the customer only when none of its edges match, so one with an
	// unconditional edge passes straight through without waiting. Verified through Amazon Connect
	// (2026-12-18): `user_input -> end` and `user_input -> split` never waited, and the same nodes waited
	// once every edge had a condition. An edge with no `nodeId` is not flagged: it leads nowhere, so the
	// node still waits.
	var neverWaits []string
	for _, id := range sortedKeys(nodes) {
		n := nodes[id]
		t, _ := n["type"].(string)
		if t != "user_input" && t != "user_choice" && t != "intent_capture" {
			continue
		}
		for _, child := range asList(n["childNodes"]) {
			c, ok := child.(map[string]any)
			if !ok || c["generativeCondition"] != nil || len(asList(c["conditions"])) > 0 {
				continue
			}
			if target, _ := c["nodeId"].(string); target != "" {
				neverWaits = append(neverWaits, fmt.Sprintf("%s (%s)", id, t))
				break
			}
		}
	}
	if len(neverWaits) > 0 {
		out = append(out, flowFinding{
			summary: "Waiting node has an edge with no conditions",
			detail: "These nodes should wait for the customer, but have an edge with no conditions:\n\n  " +
				strings.Join(neverWaits, "\n  ") +
				"\n\nAn edge with no conditions always matches, and the conversation follows it as soon as it reaches " +
				"the node, so the node never waits for a reply (verified through Amazon Connect). Give every edge a " +
				"condition: for example a `generativeCondition` that reads the reply, `{System.utterance:NLX.System}`, " +
				"with a catch-all that requires one:\n\n" +
				"  conditions = [{ left = { type = \"system\", name = \"System.utterance\" }, operator = \"exists\" }]\n\n" +
				"If the node can be reached partway through a turn that already has a reply, after a redirect for " +
				"example, the `acxd_flow` documentation shows how to make it wait there too.",
		})
	}

	// --- a graph needs exactly one entry point ------------------------------
	switch starts {
	case 1: // the normal case
	case 0:
		out = append(out, flowFinding{
			summary: "Flow has no start node",
			detail: "No node in `nodes_json` has `\"type\": \"start\"`. `POST /sdk/flows` rejects this " +
				"outright — the create fails with a 400 — so this is caught at apply either way; " +
				"reporting it at plan time saves the round trip.",
		})
	default:
		out = append(out, flowFinding{
			summary: fmt.Sprintf("Flow has %d start nodes", starts),
			detail: "More than one node has `\"type\": \"start\"`, so which one begins the conversation is " +
				"whatever the service picks. Keep exactly one.",
		})
	}

	// --- user_choice must elicit a slot type the flow declares --------------
	//
	// The fourth known failure mode, and the one a caller is most likely to hit: `slot_types` is a
	// flow-level declaration, and a user_choice node that names a type absent from it produces an
	// application that builds and then fails to publish.
	for _, id := range sortedKeys(nodes) {
		n := nodes[id]
		if t, _ := n["type"].(string); t != "user_choice" {
			continue
		}
		md, _ := n["metadata"].(map[string]any)
		choice, _ := md["choice"].(map[string]any)
		want, _ := choice["slotTypeId"].(string)
		if want == "" {
			continue
		}
		if !declaredSlotTypes[want] {
			out = append(out, flowFinding{
				summary: "user_choice node elicits an undeclared slot type",
				detail: fmt.Sprintf("Node %s elicits slot type %q, which this flow's `slot_types` does not "+
					"declare. A `user_choice` node can only elicit a slot the flow declares, so the "+
					"application will build successfully and then be rejected by the console's Publish "+
					"action.\n\nAdd it:\n\n  slot_types = [{ name = %q, type = %q }]",
					id, want, want, want),
			})
		}
	}

	// --- {System.capturedIntent} cannot resolve on an untrained flow ---------
	//
	// Failure mode 5. `untrained` skips Lex NLU training, and without it there is no captured intent to
	// redirect on.
	if untrained && capturedIntentRe.MatchString(nodesJSON) {
		out = append(out, flowFinding{
			summary: "{System.capturedIntent} used on an untrained flow",
			detail: "This flow sets `untrained = true`, which skips Lex NLU training — so there is no " +
				"captured intent for `{System.capturedIntent}` to resolve to, and the application will " +
				"build and then fail to publish.\n\nEither set `untrained = false` to train the flow, or " +
				"remove the redirect that depends on a captured intent.",
		})
	}

	// --- Generative Journey tool timeouts ----------------------------------
	//
	// GenerativeJourneyTool.timeoutMs is @range(min: 1, max: 30000) in the SDK model, and the
	// runtime applies it to dataRequest, flow and knowledgeBase tools. A WARNING,
	// because this is the model's range rather than one measured against the service, and this file only
	// errors on structural certainties. The field's placement on the tool is live-verified: the application in
	// testdata/preflight/journey_tools_agent.json sets `timeoutMs: 8000` on its dataRequest tool.
	for _, id := range sortedKeys(nodes) {
		for i, tool := range journeyTools(nodes[id]) {
			raw, present := tool["timeoutMs"]
			if !present || raw == nil {
				continue
			}
			ms, isNumber := raw.(float64)
			if isNumber && ms == float64(int64(ms)) && ms >= 1 && ms <= 30000 {
				continue
			}
			out = append(out, flowFinding{
				summary: "Generative Journey tool timeout is out of range",
				detail: fmt.Sprintf("Node %s, tool %d: `timeoutMs` is %v. It must be a whole number of "+
					"milliseconds from 1 to 30000 (30 seconds).", id, i, raw),
			})
		}
	}
	return out
}

// asList returns v as a []any, or nil. The node graph is an untyped document, so every access has to
// tolerate a shape that is not what it looks like.
func asList(v any) []any {
	out, _ := v.([]any)
	return out
}

// sortedKeys keeps diagnostics in a stable order — Go map iteration is randomized, and a validator
// whose output reorders between runs is one nobody trusts.
func sortedKeys(m map[string]map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// flowLanguageCodesShape is the part of the language_codes contract a list validator can judge on
// its own: not empty, and no code twice. Membership in the LanguageCode enum is languageCodeMembers'
// job, and the main language's membership needs main_language_code too, so ValidateConfig and
// ModifyPlan own that.
type flowLanguageCodesShape struct{}

func (flowLanguageCodesShape) Description(_ context.Context) string {
	return "must not be empty and must not repeat a code"
}

func (v flowLanguageCodesShape) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (flowLanguageCodesShape) ValidateList(_ context.Context, req validator.ListRequest, resp *validator.ListResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	elems := req.ConfigValue.Elements()
	if len(elems) == 0 {
		resp.Diagnostics.AddAttributeError(req.Path, "language_codes is empty",
			"A flow serves at least its main language. Omit `language_codes` to serve "+
				"`main_language_code` only.")
		return
	}
	seen := map[string]bool{}
	for i, el := range elems {
		s, ok := el.(types.String)
		if !ok || !isKnown(s) {
			continue // an unknown element resolves during apply
		}
		if seen[s.ValueString()] {
			resp.Diagnostics.AddAttributeError(req.Path.AtListIndex(i), "language_codes repeats a code",
				fmt.Sprintf("`language_codes` lists %q more than once.", s.ValueString()))
			continue
		}
		seen[s.ValueString()] = true
	}
}
