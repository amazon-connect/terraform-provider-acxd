// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

// Cross-resource pre-flight for an application build — the gate the SDK removed.
//
// WHY THIS IS A BUILD-TIME CHECK AND NOT A PLAN-TIME ONE. `flow_validate.go` covers what one flow can
// answer about itself. Everything here needs the WORKSPACE: whether a context variable exists, whether
// a data request declares the field a flow reads, whether a knowledge base id is real. A resource's
// ValidateConfig cannot see other resources, so the only place with both the graph and a client is
// `acxd_application_build`, immediately before it POSTs.
//
// That placement is also where the failure belongs. `CreateApplicationBuild` reaches `BUILT` for an
// application the console's Publish then rejects — measured: an unresolved `{Context.*}` builds fine and
// the build response carries no warning of any kind, 279 bytes of pure metadata. So a build is exactly
// the moment a caller believes their application works, and exactly the moment nothing tells them otherwise.
//
// THE FIVE CHECKS ARE THE FIVE KNOWN FAILURE MODES: build and deploy do not validate references, so
// these are checked here. Three of the five need the
// workspace and are here; the other two are flow-local and live in flow_validate.go.
//
// EVERY REFERENCE FORM BELOW WAS READ OFF A LIVE, WORKING APPLICATION — ten flows, 67 nodes — because the node
// graph is an untyped Document and the model describes none of this:
//
//	{NAME:NLX.Context}                     read a context variable
//	stateModifications[{type:"context"}]   write a context variable, by `name`
//	{DRID.field.path:NLX.Variable}         read a field from a data request's response
//	dataRequests[].variableId              invoke a data request
//	metadata.knowledgeBase.knowledgeBaseId reference a knowledge base
//	metadata.redirect.intentId (type flow) redirect to another flow
//	{System.X:NLX.System}                  a system token — never a resource, always skipped
//
// EXCEPT GENERATIVE JOURNEY TOOLS, which the insurance application does not use (its one journey has
// `tools: []`). Their forms come from the SDK model — GenerativeJourneyTool in flows.smithy — and the
// `dataRequest` one is confirmed by a second live application that calls a flow-module data request as a
// tool (testdata/preflight/journey_tools_agent.json, captured 2026-10-30):
//
//	metadata.generativeJourney.tools[]     {type, dataRequest, flowId, knowledgeBaseId, timeoutMs, ...}
//	  type "dataRequest"   -> dataRequest.dataRequestId  (live; `variableId`, the name node-level
//	                          dataRequests use on the wire, is accepted too)
//	  type "flow"          -> flowId                     (model only)
//	  type "knowledgeBase" -> knowledgeBaseId            (model only)
//
// A Generative Journey reaches a flow-module data request this way: the module is wrapped in a
// data request, and the data request is attached as a `dataRequest` tool.
//
// THE GATE ONLY RUNS WHEN A BUILD IS CUT, and that is its main limitation. Found by using the provider
// rather than by reasoning: renaming a context variable in the configuration, while leaving the flow that
// writes it untouched, replaced the variable and cut NO new build — `content_hash` hashed only the
// flow, which had not changed. So no check ran, and the build already deployed silently became
// invalid.
//
// Nothing here can fix that: a build resource is only asked to do anything when its own attributes
// change. The mitigation belongs in the configuration, and `content_hash`'s documentation now says it —
// hash what the flows REFERENCE, not just the flows.
//
// FALSE POSITIVES ARE THE FAILURE MODE THAT MATTERS HERE, because this gate blocks a build. The rules
// are inferred from observed data, so the regression test that matters most asserts SILENCE on the real
// insurance application: ten flows that build, deploy and serve. A validator that fails a working application is
// worse than the missing validation it replaces, and would be switched off within a day.

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
)

var (
	// {someName:NLX.Context} — a context variable read.
	contextReadRe = regexp.MustCompile(`\{([A-Za-z0-9_]+):NLX\.Context\}`)
	// {dataRequestId.field.path:NLX.Variable} — a data-request response field read.
	drFieldRe = regexp.MustCompile(`\{([A-Za-z0-9_]+)\.([A-Za-z0-9_.]+):NLX\.Variable\}`)
	// A UUID, for telling a knowledge base id from a knowledge base NAME. Named distinctly because the
	// acceptance helpers already define a uuidRe for their own purposes.
	preflightUUIDRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// preflightInputs is everything the checks need, gathered by the caller so this function performs no
// I/O and can be tested against fixtures captured from the live service.
type preflightInputs struct {
	// flows maps a flow id to its full document, for every flow attached to the application.
	flows map[string]map[string]any
	// contextVariables is the set of names that exist in the workspace.
	contextVariables map[string]bool
	// dataRequests maps a data request id to its document, for resolving responseSchema field paths.
	dataRequests map[string]map[string]any
	// knowledgeBases is the set of knowledge base ids that exist in the workspace.
	knowledgeBases map[string]bool
}

// preflightApplication returns everything wrong with the references in an application's flows.
//
// Findings are sorted, because Go map iteration is randomized and a gate whose message reorders between
// runs is one people stop reading.
func preflightApplication(in preflightInputs) []flowFinding {
	var out []flowFinding
	for _, flowID := range sortedFlowIDs(in.flows) {
		flow := in.flows[flowID]
		raw, err := json.Marshal(flow)
		if err != nil {
			continue
		}
		body := string(raw)
		nodes, _ := flow["nodes"].(map[string]any)

		// --- 1. context variables READ but never created ---------------------
		for _, name := range sortedUnique(matchGroup(contextReadRe, body, 1)) {
			if !in.contextVariables[name] {
				out = append(out, flowFinding{
					fatal:   true,
					summary: "Flow reads a context variable that does not exist",
					detail: fmt.Sprintf("Flow %q reads `{%s:NLX.Context}`, and no context variable named %q "+
						"exists in this workspace.\n\nThe build will still succeed — the service does not check "+
						"this — and the console's Publish action will then reject the application. Add:\n\n"+
						"  resource \"acxd_context_variable\" \"%s\" {\n    name        = %q\n"+
						"    schema_json = jsonencode({ type = \"string\" })\n  }",
						flowID, name, name, name, name),
				})
			}
		}

		// --- 2. context variables WRITTEN but never created ------------------
		for _, name := range sortedUnique(contextWriteNames(nodes)) {
			if !in.contextVariables[name] {
				out = append(out, flowFinding{
					fatal:   true,
					summary: "Flow writes a context variable that does not exist",
					detail: fmt.Sprintf("Flow %q has a node whose `stateModifications` set context variable "+
						"%q, which does not exist in this workspace. Declare it with `acxd_context_variable`, "+
						"or the application builds and then fails to publish.", flowID, name),
				})
			}
		}

		// --- 3. data-request fields that the request does not declare --------
		for _, ref := range sortedUnique(drFieldRefs(body)) {
			drID, fieldPath, _ := strings.Cut(ref, "|")
			dr, ok := in.dataRequests[drID]
			if !ok {
				out = append(out, flowFinding{
					fatal:   true,
					summary: "Flow reads from a data request that does not exist",
					detail: fmt.Sprintf("Flow %q reads `{%s.%s:NLX.Variable}`, and no data request %q exists "+
						"in this workspace.", flowID, drID, fieldPath, drID),
				})
				continue
			}
			if !schemaHasPath(dr["responseSchema"], fieldPath) {
				out = append(out, flowFinding{
					// A WARNING, not an error: resolving a dotted path through a JSON Schema means
					// walking `properties` and descending `items` for arrays, and a schema using
					// composition (`oneOf`, `$ref`, `additionalProperties`) would make a correct
					// reference look absent. Wrong here costs a blocked build, so it warns.
					summary: "Flow reads a data-request field the request does not declare",
					detail: fmt.Sprintf("Flow %q reads `{%s.%s:NLX.Variable}`, but data request %q does not "+
						"declare %q in its `response_schema`.\n\nThis is the second of the five known failure modes: the "+
						"application builds and the console's Publish action rejects it. If the schema uses "+
						"composition this check cannot see through it — verify before assuming it is wrong.",
						flowID, drID, fieldPath, drID, fieldPath),
				})
			}
		}

		// --- 4. data requests invoked but absent -----------------------------
		for _, drID := range sortedUnique(invokedDataRequests(nodes)) {
			if _, ok := in.dataRequests[drID]; !ok {
				out = append(out, flowFinding{
					fatal:   true,
					summary: "Flow invokes a data request that does not exist",
					detail: fmt.Sprintf("Flow %q has a `data_request` node invoking %q, which does not exist "+
						"in this workspace.", flowID, drID),
				})
			}
		}

		// --- 5. knowledge bases: by id, and the id must be real --------------
		for _, ref := range sortedUnique(knowledgeBaseRefs(nodes)) {
			switch {
			case !preflightUUIDRe.MatchString(ref):
				out = append(out, flowFinding{
					fatal:   true,
					summary: "Flow references a knowledge base by name instead of id",
					detail: fmt.Sprintf("Flow %q has a `knowledge_base` node whose `knowledgeBaseId` is %q, "+
						"which is not a UUID. This field takes the knowledge base's server **id**, not its "+
						"name — the third known failure mode, which builds successfully and then fails to "+
						"publish.\n\nUse `acxd_knowledge_base.<name>.id`.", flowID, ref),
				})
			case !in.knowledgeBases[ref]:
				out = append(out, flowFinding{
					fatal:   true,
					summary: "Flow references a knowledge base that does not exist",
					detail: fmt.Sprintf("Flow %q references knowledge base %q, which is a well-formed id but "+
						"is not in this workspace.", flowID, ref),
				})
			}
		}

		// --- 6. redirects to flows not attached to this application ----------
		for _, target := range sortedUnique(redirectFlowTargets(nodes)) {
			// A redirect whose target is a token rather than a flow id is the untrained-capturedIntent
			// case, which flow_validate.go reports at plan time. Not repeated here.
			if strings.HasPrefix(target, "{") {
				continue
			}
			if _, ok := in.flows[target]; !ok {
				out = append(out, flowFinding{
					fatal:   true,
					summary: "Flow redirects to a flow not attached to this application",
					detail: fmt.Sprintf("Flow %q redirects to flow %q, which is not among the flows attached "+
						"to this application. A redirect can only reach a flow the application carries, so "+
						"add it to `acxd_application.flow_ids`.", flowID, target),
				})
			}
		}

		// --- 7. Generative Journey tools ------------------------------------
		//
		// The data request check is fatal for the same reason check 4 is: an id that is not in the
		// workspace cannot resolve, and the `dataRequest` tool shape is live-verified. The knowledge base
		// and flow checks WARN: their tool shapes come from the SDK model only, so a hard error could
		// block a working build if the wire shape differs (a knowledge base tool might carry something
		// other than a bare id), and whether a flow TOOL must be attached has not been measured.
		for _, ref := range journeyToolRefs(nodes) {
			switch ref.kind {
			case "dataRequest":
				if _, ok := in.dataRequests[ref.id]; !ok {
					out = append(out, flowFinding{
						fatal:   true,
						summary: "Generative Journey tool invokes a data request that does not exist",
						detail: fmt.Sprintf("Flow %q has a Generative Journey (node %s) with a `dataRequest` tool "+
							"invoking %q, which does not exist in this workspace.", flowID, ref.nodeID, ref.id),
					})
				}
			case "knowledgeBase":
				switch {
				case !preflightUUIDRe.MatchString(ref.id):
					out = append(out, flowFinding{
						summary: "Generative Journey tool references a knowledge base by name instead of id",
						detail: fmt.Sprintf("Flow %q has a Generative Journey (node %s) with a `knowledgeBase` tool "+
							"whose `knowledgeBaseId` is %q, which is not a UUID. It takes the knowledge base's "+
							"server **id**: use `acxd_knowledge_base.<name>.id`.", flowID, ref.nodeID, ref.id),
					})
				case !in.knowledgeBases[ref.id]:
					out = append(out, flowFinding{
						summary: "Generative Journey tool references a knowledge base that does not exist",
						detail: fmt.Sprintf("Flow %q has a Generative Journey (node %s) with a `knowledgeBase` tool "+
							"referencing %q, which is not in this workspace.", flowID, ref.nodeID, ref.id),
					})
				}
			case "flow":
				if _, ok := in.flows[ref.id]; !ok {
					out = append(out, flowFinding{
						summary: "Generative Journey tool names a flow not attached to this application",
						detail: fmt.Sprintf("Flow %q has a Generative Journey (node %s) with a `flow` tool naming "+
							"flow %q, which is not among the flows attached to this application. A redirect can "+
							"only reach an attached flow, and a flow tool most likely has the same constraint; "+
							"add it to `acxd_application.flow_ids` if the tool should work.",
							flowID, ref.nodeID, ref.id),
					})
				}
			}
		}
	}
	return out
}

// --- reference extraction ---------------------------------------------------

func contextWriteNames(nodes map[string]any) []string {
	var out []string
	for _, n := range nodes {
		node, ok := n.(map[string]any)
		if !ok {
			continue
		}
		md, _ := node["metadata"].(map[string]any)
		for _, sm := range asList(md["stateModifications"]) {
			mod, ok := sm.(map[string]any)
			if !ok {
				continue
			}
			if t, _ := mod["type"].(string); t != "context" {
				continue
			}
			if name, _ := mod["name"].(string); name != "" {
				out = append(out, name)
			}
		}
	}
	return out
}

// drFieldRefs returns "drId|field.path" pairs, joined so the pair can go through sortedUnique.
func drFieldRefs(body string) []string {
	var out []string
	for _, m := range drFieldRe.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1]+"|"+m[2])
	}
	return out
}

func invokedDataRequests(nodes map[string]any) []string {
	var out []string
	for _, n := range nodes {
		node, ok := n.(map[string]any)
		if !ok {
			continue
		}
		for _, dr := range asList(node["dataRequests"]) {
			d, ok := dr.(map[string]any)
			if !ok {
				continue
			}
			// `variableId` is the data request's id — named for the variable it populates rather than
			// for what it points at, which is worth knowing when reading a flow by hand.
			if id, _ := d["variableId"].(string); id != "" {
				out = append(out, id)
			}
		}
	}
	return out
}

// journeyToolRef is one resource a Generative Journey tool points at.
type journeyToolRef struct {
	nodeID, kind, id string
}

// journeyTools returns a node's Generative Journey tools, or nil when it has none.
func journeyTools(node map[string]any) []map[string]any {
	md, _ := node["metadata"].(map[string]any)
	gj, _ := md["generativeJourney"].(map[string]any)
	var out []map[string]any
	for _, t := range asList(gj["tools"]) {
		if tm, ok := t.(map[string]any); ok {
			out = append(out, tm)
		}
	}
	return out
}

// journeyToolRefs returns every data request, flow and knowledge base a flow's Generative Journey
// tools reference, deduplicated and sorted so findings are stable. Keyed on the tool's `type`, which
// is what the runtime dispatches on; a tool of another type (mcpFlow, modality) carries no reference
// this pre-flight can resolve.
func journeyToolRefs(nodes map[string]any) []journeyToolRef {
	seen := map[journeyToolRef]bool{}
	var out []journeyToolRef
	for _, nodeID := range sortedAnyKeys(nodes) {
		node, ok := nodes[nodeID].(map[string]any)
		if !ok {
			continue
		}
		for _, tool := range journeyTools(node) {
			kind, _ := tool["type"].(string)
			var id string
			switch kind {
			case "dataRequest":
				dr, _ := tool["dataRequest"].(map[string]any)
				id = firstString(dr, "dataRequestId", "variableId")
			case "flow":
				id, _ = tool["flowId"].(string)
			case "knowledgeBase":
				id, _ = tool["knowledgeBaseId"].(string)
			}
			ref := journeyToolRef{nodeID: nodeID, kind: kind, id: id}
			if id == "" || seen[ref] {
				continue
			}
			seen[ref] = true
			out = append(out, ref)
		}
	}
	return out
}

func sortedAnyKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func knowledgeBaseRefs(nodes map[string]any) []string {
	var out []string
	for _, n := range nodes {
		node, ok := n.(map[string]any)
		if !ok {
			continue
		}
		md, _ := node["metadata"].(map[string]any)
		kb, _ := md["knowledgeBase"].(map[string]any)
		if id, _ := kb["knowledgeBaseId"].(string); id != "" {
			out = append(out, id)
		}
	}
	return out
}

func redirectFlowTargets(nodes map[string]any) []string {
	var out []string
	for _, n := range nodes {
		node, ok := n.(map[string]any)
		if !ok {
			continue
		}
		md, _ := node["metadata"].(map[string]any)
		rd, _ := md["redirect"].(map[string]any)
		if t, _ := rd["type"].(string); t != "flow" {
			continue
		}
		if id, _ := rd["intentId"].(string); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// --- JSON Schema path resolution -------------------------------------------

// schemaHasPath reports whether a dotted field path resolves through a JSON Schema.
//
// Walks `properties` for each segment and descends through `items` for an array, which is what a
// reference to a field inside a list needs. Returns TRUE when it cannot tell — an unresolvable schema
// must not be reported as a missing field, because the caller turns this into a warning on someone's
// build.
func schemaHasPath(schema any, path string) bool {
	node, ok := schema.(map[string]any)
	if !ok {
		return true // no schema to check against; not a finding
	}
	for _, seg := range strings.Split(path, ".") {
		// Descend into an array's element schema before looking for a property.
		for {
			if t, _ := node["type"].(string); t == "array" {
				if items, ok := node["items"].(map[string]any); ok {
					node = items
					continue
				}
			}
			break
		}
		props, ok := node["properties"].(map[string]any)
		if !ok {
			// Composition, additionalProperties, or a free-form object: cannot tell, so do not claim
			// the field is absent.
			return true
		}
		next, ok := props[seg].(map[string]any)
		if !ok {
			return false
		}
		node = next
	}
	return true
}

// --- small helpers ----------------------------------------------------------

func matchGroup(re *regexp.Regexp, s string, group int) []string {
	var out []string
	for _, m := range re.FindAllStringSubmatch(s, -1) {
		out = append(out, m[group])
	}
	return out
}

func sortedUnique(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, v := range in {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

func sortedFlowIDs(m map[string]map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// --- gathering, and the gate itself -----------------------------------------

// gatherPreflight reads everything the checks need for one application.
//
// Returns an error only when the workspace could not be read. The CALLER must treat that as
// "unchecked", never as "blocked": a build that fails because the validator could not run would make
// this feature a liability the first time a LIST throttles.
func gatherPreflight(ctx context.Context, c *client.Client, appID string) (preflightInputs, error) {
	in := preflightInputs{
		flows:            map[string]map[string]any{},
		contextVariables: map[string]bool{},
		dataRequests:     map[string]map[string]any{},
		knowledgeBases:   map[string]bool{},
	}

	// The application's attached flows. Only these matter: a flow that exists in the workspace but is
	// not attached cannot be reached, and a redirect to it is a real finding.
	app, err := c.Do(ctx, "GET", "/sdk/applications/"+appID, nil)
	if err != nil || app == nil {
		return in, fmt.Errorf("reading application %s: %w", appID, err)
	}
	for _, f := range asList(app.Body["flows"]) {
		fm, ok := f.(map[string]any)
		if !ok {
			continue
		}
		id := firstString(fm, "flowId", "id")
		if id == "" {
			continue
		}
		flow, err := c.Do(ctx, "GET", "/sdk/flows/"+id, nil)
		if err != nil || flow == nil {
			return in, fmt.Errorf("reading flow %s: %w", id, err)
		}
		in.flows[id] = flow.Body
	}

	cvs, err := dsListAll(ctx, c, "/sdk/context-variables")
	if err != nil {
		return in, fmt.Errorf("listing context variables: %w", err)
	}
	for _, cv := range cvs {
		if n := firstString(cv, "name"); n != "" {
			in.contextVariables[n] = true
		}
	}

	// Each data request is fetched individually: the LIST summary does not carry `responseSchema`, and
	// that is the whole point of check 3.
	drs, err := dsListAll(ctx, c, "/sdk/data-requests")
	if err != nil {
		return in, fmt.Errorf("listing data requests: %w", err)
	}
	for _, d := range drs {
		id := firstString(d, "dataRequestId", "id")
		if id == "" {
			continue
		}
		full, err := c.Do(ctx, "GET", "/sdk/data-requests/"+id, nil)
		if err != nil || full == nil {
			// One unreadable data request should not lose the other checks: record what the summary
			// knows so the "does it exist" test still works, and let the field check fail open.
			in.dataRequests[id] = d
			continue
		}
		in.dataRequests[id] = full.Body
	}

	kbs, err := dsListAll(ctx, c, "/sdk/knowledge-bases")
	if err != nil {
		return in, fmt.Errorf("listing knowledge bases: %w", err)
	}
	for _, kb := range kbs {
		if id := firstString(kb, "knowledgeBaseId", "id"); id != "" {
			in.knowledgeBases[id] = true
		}
	}
	return in, nil
}

// runBuildPreflight is the gate. It reports findings into diags and returns false when the build must
// not proceed.
//
// THREE PROPERTIES THAT MATTER MORE THAN THE CHECKS:
//
//  1. A gather failure NEVER blocks. It warns that the build was not validated and proceeds — the
//     provider's job is to build, and a validator that turns a throttled LIST into a failed apply
//     would be switched off immediately, taking the useful checks with it.
//  2. Warnings never block. Only findings marked fatal do.
//  3. There is an escape hatch. `skip_preflight = true` turns the whole thing off, because these rules
//     are inferred from an untyped graph and a caller who knows the gate is wrong must not be stuck.
func runBuildPreflight(ctx context.Context, c *client.Client, appID string, skip bool, diags *diag.Diagnostics) bool {
	if skip {
		diags.AddWarning("Build pre-flight skipped",
			"`skip_preflight = true`, so this build was not checked for unresolved references. The service "+
				"does not check them either: it will report `BUILT` regardless, and the console's Publish "+
				"action is what rejects the application.")
		return true
	}
	in, err := gatherPreflight(ctx, c, appID)
	if err != nil {
		diags.AddWarning("Build pre-flight could not run",
			"The build is proceeding UNCHECKED because the workspace could not be read: "+err.Error()+
				"\n\nThis is deliberately not an error — a validator that failed the build when it could not "+
				"read the workspace would be worse than none. Nothing about the build itself is wrong; it "+
				"simply was not verified.")
		return true
	}
	findings := preflightApplication(in)
	fatal := 0
	for _, f := range findings {
		if f.fatal {
			fatal++
			diags.AddError(f.summary, f.detail+
				"\n\nThis was found before the build was cut, because the service would have returned "+
				"`BUILT` and told you nothing. To build anyway, set `skip_preflight = true`.")
			continue
		}
		diags.AddWarning(f.summary, f.detail)
	}
	return fatal == 0
}

// --- the other direction: who still references what I am deleting? ----------

// flowsStillReferencingContextVariable returns the ids of flows that still read or write a context
// variable, and whether the check could be completed at all.
//
// WHY THIS EXISTS, AND WHY IT IS THE OTHER DIRECTION. The build gate and the preflight data source both
// ask "does this flow's reference resolve?", and both are read at a moment that may be too early: a data
// source is read during PLAN, so the apply that deletes a referenced variable passes its own check and
// only the next plan notices. Asking the inverse question — "is anything still pointing at the thing I
// am about to delete?" — can be asked by the resource being deleted, DURING the apply that breaks it.
// That closes the timing gap for the most common case without changing when anything else runs.
//
// A WARNING, NEVER AN ERROR, and the reason is ordering rather than caution. Terraform gives no
// guaranteed order between deleting this variable and updating a flow that stops referencing it, unless
// the configuration created a dependency edge. So a flow read here may still show its OLD content, and
// blocking the delete would fail an apply that was about to be perfectly consistent. A warning is
// visible in exactly the run that causes the problem and costs nothing when it is wrong.
//
// Costs one listing plus one GET per flow, on DELETE only — a rare operation, unlike a plan.
func flowsStillReferencingContextVariable(ctx context.Context, c *client.Client, name string) (users []string, checked bool) {
	if name == "" {
		return nil, false
	}
	items, err := dsListAll(ctx, c, "/sdk/flows")
	if err != nil {
		return nil, false
	}
	readToken := "{" + name + ":NLX.Context}"
	for _, it := range items {
		id := firstString(it, "flowId", "id")
		if id == "" {
			continue
		}
		res, err := c.Do(ctx, "GET", "/sdk/flows/"+id, nil)
		if err != nil || res == nil {
			// One unreadable flow makes the answer incomplete rather than negative: reporting "nothing
			// references it" on a failed read would be the confident wrong answer.
			return nil, false
		}
		raw, err := json.Marshal(res.Body)
		if err != nil {
			return nil, false
		}
		if strings.Contains(string(raw), readToken) {
			users = append(users, id)
			continue
		}
		nodes, _ := res.Body["nodes"].(map[string]any)
		for _, written := range contextWriteNames(nodes) {
			if written == name {
				users = append(users, id)
				break
			}
		}
	}
	sort.Strings(users)
	return sortedUnique(users), true
}

// warnIfContextVariableStillReferenced is the Delete-time guard. Separated from the resource so the
// wording lives next to the reasoning above.
func warnIfContextVariableStillReferenced(ctx context.Context, c *client.Client, name string, diags *diag.Diagnostics) {
	users, checked := flowsStillReferencingContextVariable(ctx, c, name)
	if !checked || len(users) == 0 {
		// Silent when nothing references it, and silent when the check could not run — a delete is not
		// the place to complain that the workspace was unreadable.
		return
	}
	diags.AddWarning("Context variable "+name+" is still referenced by a flow",
		"Deleting it leaves "+strings.Join(users, ", ")+" pointing at a context variable that no longer "+
			"exists. The service will not object: the application still builds to `BUILT`, and the "+
			"console's Publish action is what rejects it.\n\n"+
			"If those flows are being updated in the same apply to stop referencing it, this warning is "+
			"stale and can be ignored — Terraform does not guarantee an order between the two unless the "+
			"configuration creates a dependency. Otherwise update the flows, or put the referenced "+
			"resources into `acxd_application_build.content_hash` so the next build refuses instead.")
}
