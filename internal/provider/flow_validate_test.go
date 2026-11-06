// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The checks are exercised directly rather than through a framework request: validateFlowGraph takes
// plain values precisely so the rules can be tested without building a plan.

func findingsFor(t *testing.T, nodes string, declared []string, untrained bool) []flowFinding {
	t.Helper()
	set := map[string]bool{}
	for _, d := range declared {
		set[d] = true
	}
	return validateFlowGraph(nodes, set, untrained)
}

func summaries(fs []flowFinding) string {
	var b strings.Builder
	for _, f := range fs {
		b.WriteString(f.summary)
		b.WriteString("\n")
	}
	return b.String()
}

// THE MOST IMPORTANT TEST IN THIS FILE: the real, working flow must produce NOTHING. A validator that
// flags a flow the service is happily serving is worse than no validator, because it blocks applies
// that were fine. The fixture is a genuine 13-node flow read off the live service.
func TestFlowValidatorIsSilentOnARealFlow(t *testing.T) {
	raw, err := os.ReadFile("testdata/real_flow_nodes.json")
	if err != nil {
		t.Skipf("fixture missing (%v); the live-shape regression cannot run", err)
	}
	// The real flow declares exampleMainIntent and is untrained.
	got := findingsFor(t, string(raw), []string{"exampleMainIntent"}, true)
	if len(got) != 0 {
		t.Errorf("a real, serving flow produced %d finding(s) — false positives block legitimate "+
			"applies, which is worse than the missing validation this replaces:\n%s", len(got), summaries(got))
	}
}

func TestFlowValidatorCatchesDanglingEdge(t *testing.T) {
	nodes := `{
      "a": {"nodeId":"a","type":"start","childNodes":[{"nodeId":"nope"}]},
      "b": {"nodeId":"b","type":"basic","childNodes":[]}
    }`
	got := findingsFor(t, nodes, nil, false)
	var fatal *flowFinding
	for i := range got {
		if got[i].fatal && strings.Contains(got[i].summary, "do not exist") {
			fatal = &got[i]
		}
	}
	if fatal == nil {
		t.Fatalf("a childNodes edge to a nonexistent node must be an ERROR: got\n%s", summaries(got))
	}
	if !strings.Contains(fatal.detail, "a -> nope") {
		t.Errorf("the error must name the broken edge so it can be found: %q", fatal.detail)
	}
}

func TestFlowValidatorCatchesUndeclaredSlotType(t *testing.T) {
	nodes := `{
      "s": {"nodeId":"s","type":"start","childNodes":[{"nodeId":"c"}]},
      "c": {"nodeId":"c","type":"user_choice","childNodes":[],
            "metadata":{"choice":{"slotTypeId":"notDeclared","source":"slotType"}}}
    }`
	got := findingsFor(t, nodes, []string{"somethingElse"}, false)
	if !strings.Contains(summaries(got), "undeclared slot type") {
		t.Fatalf("a user_choice eliciting an undeclared slot type must be reported: got\n%s", summaries(got))
	}
	// And it must NOT fire when the flow declares it — the false-positive direction.
	if s := summaries(findingsFor(t, nodes, []string{"notDeclared"}, false)); strings.Contains(s, "undeclared slot type") {
		t.Errorf("declared slot type was still reported: %s", s)
	}
}

func TestFlowValidatorCatchesCapturedIntentOnUntrained(t *testing.T) {
	nodes := `{
      "s": {"nodeId":"s","type":"start","childNodes":[{"nodeId":"r"}]},
      "r": {"nodeId":"r","type":"redirect","childNodes":[],
            "metadata":{"redirect":{"intentId":"{System.capturedIntent}","type":"flow"}}}
    }`
	if s := summaries(findingsFor(t, nodes, nil, true)); !strings.Contains(s, "capturedIntent") {
		t.Fatalf("untrained + {System.capturedIntent} must be reported: got\n%s", s)
	}
	// A TRAINED flow may use it, so the same graph must be silent on that count.
	if s := summaries(findingsFor(t, nodes, nil, false)); strings.Contains(s, "capturedIntent") {
		t.Errorf("a trained flow may use {System.capturedIntent}; it was still reported: %s", s)
	}
}

func TestFlowValidatorChecksTheEntryPoint(t *testing.T) {
	none := `{"a":{"nodeId":"a","type":"basic","childNodes":[]}}`
	if s := summaries(findingsFor(t, none, nil, false)); !strings.Contains(s, "no start node") {
		t.Errorf("a graph with no start node must be reported: %s", s)
	}
	two := `{"a":{"nodeId":"a","type":"start","childNodes":[]},"b":{"nodeId":"b","type":"start","childNodes":[]}}`
	if s := summaries(findingsFor(t, two, nil, false)); !strings.Contains(s, "2 start nodes") {
		t.Errorf("two start nodes must be reported: %s", s)
	}
}

// Invalid JSON is the resource's business, not the validator's — two diagnostics for one mistake is
// worse than one.
func TestFlowValidatorStaysQuietOnUnparseableJSON(t *testing.T) {
	if got := findingsFor(t, "{not json", nil, false); len(got) != 0 {
		t.Errorf("expected silence on invalid JSON, got: %s", summaries(got))
	}
}

// Diagnostics must be stable: Go map iteration is randomized, and a validator whose output reorders
// between runs trains people to ignore it.
func TestFlowValidatorOutputIsStable(t *testing.T) {
	nodes := `{
      "s": {"nodeId":"s","type":"start","childNodes":[]},
      "c1":{"nodeId":"c1","type":"user_choice","childNodes":[],"metadata":{"choice":{"slotTypeId":"aaa"}}},
      "c2":{"nodeId":"c2","type":"user_choice","childNodes":[],"metadata":{"choice":{"slotTypeId":"bbb"}}},
      "c3":{"nodeId":"c3","type":"user_choice","childNodes":[],"metadata":{"choice":{"slotTypeId":"ccc"}}}
    }`
	first := summaries(findingsFor(t, nodes, nil, false))
	for i := 0; i < 12; i++ {
		if got := summaries(findingsFor(t, nodes, nil, false)); got != first {
			t.Fatalf("output is not stable across runs:\n--- first ---\n%s\n--- run %d ---\n%s", first, i, got)
		}
	}
	if n := strings.Count(first, "undeclared slot type"); n != 3 {
		t.Errorf("expected all 3 undeclared slot types reported, got %d", n)
	}
}

// A sanity check on the fixture itself: if it stops being a 13-node graph the silence test above is no
// longer testing what it claims to.
func TestRealFlowFixtureIsWhatItClaims(t *testing.T) {
	raw, err := os.ReadFile("testdata/real_flow_nodes.json")
	if err != nil {
		t.Skip("fixture missing")
	}
	var nodes map[string]any
	if err := json.Unmarshal(raw, &nodes); err != nil {
		t.Fatalf("fixture is not valid JSON: %v", err)
	}
	if len(nodes) < 5 {
		t.Errorf("fixture has only %d nodes; it is meant to be a realistic graph", len(nodes))
	}
}
