// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A basic node whose next step names no node answered every Connect chat with the fallback reply
// (measured live 2026-12-18); the same flow ending on an `end` node worked. Only basic nodes were
// measured, so only basic nodes are warned about, and only as a warning.
func TestValidateFlowGraph_WarnsAboutABasicNodeWithNoNextNode(t *testing.T) {
	const start = `"s": {"nodeId": "s", "type": "start", "childNodes": [{"nodeId": "b", "conditions": []}]}`
	findings := func(nodes string) []flowFinding { return validateFlowGraph("{"+nodes+"}", nil, false) }
	openEnded := func(fs []flowFinding) *flowFinding {
		for i := range fs {
			if fs[i].summary == "Basic node's next step has no node" {
				return &fs[i]
			}
		}
		return nil
	}

	f := openEnded(findings(start + `, "b": {"nodeId": "b", "type": "basic", "childNodes": [{"conditions": []}]}`))
	if f == nil {
		t.Fatal("a basic node with no next node was not warned about")
	}
	if f.fatal {
		t.Error("it must be a warning: the service accepts the graph")
	}
	if !strings.Contains(f.detail, "  b") || !strings.Contains(f.detail, `type = "end"`) {
		t.Errorf("the warning must name the node and show the end-node fix:\n%s", f.detail)
	}

	if f := openEnded(findings(start + `, "b": {"nodeId": "b", "type": "basic", "childNodes": [{"nodeId": "e", "conditions": []}]},
	  "e": {"nodeId": "e", "type": "end", "childNodes": []}`)); f != nil {
		t.Errorf("a flow ending on an end node was warned about: %s", f.detail)
	}
	if f := openEnded(findings(start + `, "b": {"nodeId": "b", "type": "user_input", "childNodes": [{"conditions": []}]}`)); f != nil {
		t.Errorf("only basic nodes were measured, but a user_input node was warned about: %s", f.detail)
	}
}

// A basic node with no childNodes at all is the same dead end as one whose edge names no node.
func TestValidateFlowGraph_WarnsAboutABasicLeaf(t *testing.T) {
	const flow = `{"s": {"nodeId": "s", "type": "start", "childNodes": [{"nodeId": "b", "conditions": []}]},
	  "b": {"nodeId": "b", "type": "basic", "childNodes": []}}`
	fs := validateFlowGraph(flow, nil, false)
	if got := fmSummaries(fs); !strings.Contains(got, "W: Basic node's next step has no node") {
		t.Fatalf("a basic leaf was not warned about:\n%s", got)
	}
}

// A waiting node follows an unconditional edge at once, so it never waits for the customer (measured
// live 2026-12-18). Conditional, generative and target-less edges are all fine.
func TestValidateFlowGraph_WarnsAboutAWaitingNodeThatNeverWaits(t *testing.T) {
	const start = `"s": {"nodeId": "s", "type": "start", "childNodes": [{"nodeId": "w", "conditions": []}]},
	  "e": {"nodeId": "e", "type": "end", "childNodes": []}`
	warned := func(waiting string) *flowFinding {
		fs := validateFlowGraph("{"+start+`, "w": `+waiting+"}", nil, false)
		for i := range fs {
			if fs[i].summary == "Waiting node has an edge with no conditions" {
				return &fs[i]
			}
		}
		return nil
	}
	for _, typ := range []string{"user_input", "user_choice", "intent_capture"} {
		f := warned(`{"nodeId": "w", "type": "` + typ + `", "childNodes": [{"nodeId": "e", "conditions": []}]}`)
		if f == nil {
			t.Errorf("%s with an unconditional edge was not warned about", typ)
			continue
		}
		if f.fatal || !strings.Contains(f.detail, "w ("+typ+")") || !strings.Contains(f.detail, "System.utterance") {
			t.Errorf("%s: want a warning naming the node and showing the fix, got fatal=%v:\n%s", typ, f.fatal, f.detail)
		}
	}
	for name, waiting := range map[string]string{
		"conditional edge": `{"nodeId": "w", "type": "user_input", "childNodes": [{"nodeId": "e", "conditions": [{"left": {"type": "system", "name": "System.utterance"}, "operator": "exists"}]}]}`,
		"generative edge":  `{"nodeId": "w", "type": "user_input", "childNodes": [{"nodeId": "e", "generativeCondition": {"prompt": "p"}}]}`,
		"edge to no node":  `{"nodeId": "w", "type": "user_input", "childNodes": [{"conditions": []}]}`,
		"no edges":         `{"nodeId": "w", "type": "user_input", "childNodes": []}`,
		"a basic node":     `{"nodeId": "w", "type": "basic", "childNodes": [{"nodeId": "e", "conditions": []}]}`,
	} {
		if f := warned(waiting); f != nil {
			t.Errorf("%s was warned about: %s", name, f.detail)
		}
	}
}

// Every flow the examples ship must pass the dead-end and waiting checks: both shapes deploy and then
// fail in a live chat, and examples get copied.
func TestExampleFlowsHaveNoDeadEndsOrNodesThatNeverWait(t *testing.T) {
	flows := map[string]string{}
	src, err := os.ReadFile("../../examples/full/main.tf")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?s)resource "acxd_flow" "(\w+)" \{.*?nodes_json\s+=\s+<<-EOT\n(.*?)\nEOT`)
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		flows["examples/full: "+m[1]] = m[2]
	}
	if len(flows) < 10 {
		t.Fatalf("found %d flows in examples/full, expected its 10: the extraction is broken", len(flows))
	}
	files, _ := filepath.Glob("../../examples/environments/flows/*.json")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		flows[f] = string(b)
	}
	for name, nodes := range flows {
		for _, f := range validateFlowGraph(nodes, nil, false) {
			if f.summary == "Basic node's next step has no node" || f.summary == "Waiting node has an edge with no conditions" {
				t.Errorf("%s: %s\n%s", name, f.summary, f.detail)
			}
		}
	}
}
