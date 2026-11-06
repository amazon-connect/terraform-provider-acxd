// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// Fixtures captured from the live insurance agent — ten flows that build, deploy and serve, plus the
// workspace's context variables, data requests and knowledge bases. Aliases neutralised; structure
// untouched.

func loadPreflightFixtures(t *testing.T) preflightInputs {
	t.Helper()
	fr, err := os.ReadFile("testdata/preflight/flows.json")
	if err != nil {
		t.Skipf("flows fixture missing (%v)", err)
	}
	wr, err := os.ReadFile("testdata/preflight/workspace.json")
	if err != nil {
		t.Skipf("workspace fixture missing (%v)", err)
	}
	var flows map[string]map[string]any
	if err := json.Unmarshal(fr, &flows); err != nil {
		t.Fatalf("flows fixture is not valid JSON: %v", err)
	}
	var ws struct {
		ContextVariables []string                  `json:"contextVariables"`
		DataRequests     map[string]map[string]any `json:"dataRequests"`
		KnowledgeBases   []string                  `json:"knowledgeBases"`
	}
	if err := json.Unmarshal(wr, &ws); err != nil {
		t.Fatalf("workspace fixture is not valid JSON: %v", err)
	}
	in := preflightInputs{
		flows:            flows,
		dataRequests:     ws.DataRequests,
		contextVariables: map[string]bool{},
		knowledgeBases:   map[string]bool{},
	}
	for _, c := range ws.ContextVariables {
		in.contextVariables[c] = true
	}
	for _, k := range ws.KnowledgeBases {
		in.knowledgeBases[k] = true
	}
	return in
}

// THE TEST THAT DECIDES WHETHER THIS FEATURE SHIPS. The insurance agent builds, deploys and serves, so
// the gate must pass it in silence. A pre-flight that fails a working agent blocks legitimate builds
// and gets switched off within a day — worse than the missing validation it replaces.
func TestPreflightIsSilentOnTheRealAgent(t *testing.T) {
	in := loadPreflightFixtures(t)
	if len(in.flows) < 5 {
		t.Fatalf("fixture has only %d flows; it is meant to be the real agent", len(in.flows))
	}
	got := preflightApplication(in)
	if len(got) != 0 {
		var b strings.Builder
		for _, f := range got {
			b.WriteString("  - " + f.summary + "\n    " + strings.SplitN(f.detail, "\n", 2)[0] + "\n")
		}
		t.Errorf("the pre-flight reported %d finding(s) against a LIVE, SERVING agent. Every one is a "+
			"false positive, and each would block a build that works:\n%s", len(got), b.String())
	}
}

// Each check gets one negative case, built by removing a real resource from the workspace rather than
// by inventing a broken flow — so the check is exercised against genuine node shapes.

func TestPreflightCatchesMissingContextVariable(t *testing.T) {
	in := loadPreflightFixtures(t)
	in.contextVariables = map[string]bool{} // the workspace forgot them all
	got := preflightApplication(in)
	if len(got) == 0 {
		t.Fatal("removing every context variable produced no findings")
	}
	var kinds []string
	for _, f := range got {
		kinds = append(kinds, f.summary)
	}
	joined := strings.Join(kinds, "; ")
	if !strings.Contains(joined, "context variable that does not exist") {
		t.Errorf("expected a context-variable finding, got: %s", joined)
	}
	for _, f := range got {
		if strings.Contains(f.summary, "context variable") && !f.fatal {
			t.Error("a missing context variable must be FATAL: the application builds and then cannot publish")
		}
	}
}

func TestPreflightCatchesMissingDataRequest(t *testing.T) {
	in := loadPreflightFixtures(t)
	in.dataRequests = map[string]map[string]any{} // every data request gone
	got := preflightApplication(in)
	var sawRead, sawInvoke bool
	for _, f := range got {
		if strings.Contains(f.summary, "reads from a data request that does not exist") {
			sawRead = true
		}
		if strings.Contains(f.summary, "invokes a data request that does not exist") {
			sawInvoke = true
		}
	}
	if !sawRead {
		t.Error("a {drId.field:NLX.Variable} read against a missing data request must be reported")
	}
	if !sawInvoke {
		t.Error("a data_request node invoking a missing data request must be reported")
	}
}

func TestPreflightCatchesMissingKnowledgeBase(t *testing.T) {
	in := loadPreflightFixtures(t)
	in.knowledgeBases = map[string]bool{}
	found := false
	for _, f := range preflightApplication(in) {
		if strings.Contains(f.summary, "knowledge base that does not exist") {
			found = true
		}
	}
	if !found {
		t.Error("a knowledge_base node pointing at an absent id must be reported")
	}
}

// Failure mode 3: a NAME where an id is required. Distinguished from "does not exist" because the fix
// is different — use the resource's `.id` rather than creating anything.
func TestPreflightCatchesKnowledgeBaseByName(t *testing.T) {
	in := loadPreflightFixtures(t)
	// Rewrite the real knowledge_base node to reference a name.
	for _, flow := range in.flows {
		nodes, _ := flow["nodes"].(map[string]any)
		for _, n := range nodes {
			node, _ := n.(map[string]any)
			md, _ := node["metadata"].(map[string]any)
			if kb, ok := md["knowledgeBase"].(map[string]any); ok {
				kb["knowledgeBaseId"] = "support-faq"
			}
		}
	}
	found := false
	for _, f := range preflightApplication(in) {
		if strings.Contains(f.summary, "by name instead of id") {
			found = true
			if !f.fatal {
				t.Error("a knowledge base referenced by name must be FATAL — it cannot resolve")
			}
		}
	}
	if !found {
		t.Error("a non-UUID knowledgeBaseId must be reported as a name-instead-of-id mistake")
	}
}

func TestPreflightCatchesRedirectToUnattachedFlow(t *testing.T) {
	in := loadPreflightFixtures(t)
	// Detach every flow but one, so the redirects in it have nowhere to land.
	var keep string
	for id, f := range in.flows {
		nodes, _ := f["nodes"].(map[string]any)
		for _, n := range nodes {
			node, _ := n.(map[string]any)
			md, _ := node["metadata"].(map[string]any)
			if rd, ok := md["redirect"].(map[string]any); ok {
				if t, _ := rd["type"].(string); t == "flow" {
					keep = id
				}
			}
		}
	}
	if keep == "" {
		t.Skip("no flow in the fixture redirects to another flow")
	}
	in.flows = map[string]map[string]any{keep: in.flows[keep]}
	found := false
	for _, f := range preflightApplication(in) {
		if strings.Contains(f.summary, "not attached to this application") {
			found = true
		}
	}
	if !found {
		t.Error("a redirect to a flow the application does not carry must be reported")
	}
}

// The dotted-path resolver is the one piece most likely to produce a false positive, so its behaviour
// is pinned directly — including that it fails OPEN on a schema it cannot walk.
func TestSchemaHasPath(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"profile": map[string]any{"type": "object", "properties": map[string]any{
				"customerId": map[string]any{"type": "string"},
			}},
			"policies": map[string]any{"type": "array", "items": map[string]any{
				"type": "object", "properties": map[string]any{"policyId": map[string]any{"type": "string"}},
			}},
		},
	}
	for path, want := range map[string]bool{
		"profile":            true,
		"profile.customerId": true,
		"profile.nope":       false,
		"policies":           true,
		"policies.policyId":  true, // descends through `items`
		"policies.nope":      false,
		"absent":             false,
	} {
		if got := schemaHasPath(schema, path); got != want {
			t.Errorf("schemaHasPath(%q) = %v, want %v", path, got, want)
		}
	}
	// FAILS OPEN, deliberately: a schema this cannot walk must not be reported as a missing field,
	// because the caller turns that into a warning on someone's build.
	for _, unwalkable := range []any{
		nil,
		"not a schema",
		map[string]any{"oneOf": []any{}},
		map[string]any{"type": "object", "additionalProperties": true},
	} {
		if !schemaHasPath(unwalkable, "anything.at.all") {
			t.Errorf("schemaHasPath must fail OPEN on a schema it cannot walk: %#v", unwalkable)
		}
	}
}
