// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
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
