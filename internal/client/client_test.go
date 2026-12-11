// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"encoding/json"
	"testing"
)

// --- NormalizeNodes ----------------------------------------------------------

func TestNormalizeNodes_injectsMessagesModalitiesMessageId(t *testing.T) {
	nodes := map[string]any{
		// start node with no messages / no modalities at all
		"start": map[string]any{"nodeId": "start", "type": "start"},
		// basic node whose message lacks a messageId + metadata
		"greet": map[string]any{
			"nodeId": "greet", "type": "basic",
			"messages": []any{map[string]any{"type": "text", "body": "hi"}},
		},
	}
	NormalizeNodes(nodes)

	start := nodes["start"].(map[string]any)
	if _, ok := start["messages"].([]any); !ok {
		t.Fatalf("start node missing messages[]: %#v", start)
	}
	if _, ok := start["modalities"].(map[string]any); !ok {
		t.Fatalf("start node missing modalities{}: %#v", start)
	}

	greet := nodes["greet"].(map[string]any)
	msg := greet["messages"].([]any)[0].(map[string]any)
	id, ok := msg["messageId"].(string)
	if !ok || id == "" {
		t.Fatalf("message missing generated messageId: %#v", msg)
	}
	if len(id) != 36 { // uuid v4 canonical form
		t.Fatalf("messageId not a uuid: %q", id)
	}
	if _, ok := msg["metadata"]; !ok {
		t.Fatalf("message missing metadata: %#v", msg)
	}
}

// A generative-journey node keeps fields the normalizer does not know about. Public SDK v0.7.0 added
// promptVersion "latest" and a 60000 maximum on the journey timeout; acxd_flow passes both through
// in nodes_json, so the only provider requirement is that NormalizeNodes adds keys and never drops
// or rewrites one.
func TestNormalizeNodes_preservesGenerativeJourneyFields(t *testing.T) {
	const id = "c01ed665-c81d-4e0e-8cc9-857172a85df5"
	nodes := map[string]any{
		id: map[string]any{
			"nodeId": id, "type": "basic",
			"metadata": map[string]any{
				"generativeJourney": map[string]any{"promptVersion": "latest", "timeout": float64(60000)},
			},
		},
	}
	NormalizeNodes(nodes)
	b, err := json.Marshal(nodes)
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	gj := back[id].(map[string]any)["metadata"].(map[string]any)["generativeJourney"].(map[string]any)
	if gj["promptVersion"] != "latest" || gj["timeout"] != float64(60000) {
		t.Fatalf("generativeJourney changed by NormalizeNodes: %#v", gj)
	}
}

func TestNormalizeNodes_preservesExistingMessageId(t *testing.T) {
	nodes := map[string]any{
		"n": map[string]any{
			"nodeId": "n", "type": "basic",
			"modalities": map[string]any{"already": "here"},
			"messages":   []any{map[string]any{"type": "text", "body": "x", "messageId": "keep-me"}},
		},
	}
	NormalizeNodes(nodes)
	msg := nodes["n"].(map[string]any)["messages"].([]any)[0].(map[string]any)
	if msg["messageId"] != "keep-me" {
		t.Fatalf("overwrote an existing messageId: %v", msg["messageId"])
	}
	// existing modalities must not be clobbered
	if m := nodes["n"].(map[string]any)["modalities"].(map[string]any); m["already"] != "here" {
		t.Fatalf("clobbered existing modalities: %#v", m)
	}
}

func TestNormalizeNodes_remapsNonUUIDKeysConsistently(t *testing.T) {
	// Friendly ids must become UUIDs (the flow validator requires UUID node ids),
	// and childNodes references must be rewritten to match.
	nodes := map[string]any{
		"start-node": map[string]any{"nodeId": "start-node", "type": "start",
			"childNodes": []any{map[string]any{"nodeId": "greet", "conditions": []any{}}}},
		"greet": map[string]any{"nodeId": "greet", "type": "basic",
			"messages": []any{map[string]any{"type": "text", "body": "hi"}}},
	}
	out := NormalizeNodes(nodes)

	// keys are all UUIDs now
	var startKey, greetKey string
	for k, v := range out {
		if !isUUID(k) {
			t.Fatalf("node key %q is not a UUID after normalize", k)
		}
		n := v.(map[string]any)
		if n["type"] == "start" {
			startKey = k
		} else {
			greetKey = k
		}
		if n["nodeId"] != k {
			t.Fatalf("node %q has mismatched nodeId %v", k, n["nodeId"])
		}
	}
	// the start node's childNodes ref must point at the greet node's NEW uuid
	start := out[startKey].(map[string]any)
	ref := start["childNodes"].([]any)[0].(map[string]any)["nodeId"]
	if ref != greetKey {
		t.Fatalf("childNodes ref %v does not match remapped greet key %v", ref, greetKey)
	}
}

func TestNormalizeNodes_preservesExistingUUIDKeys(t *testing.T) {
	id := "0377b08d-8640-43d9-964b-1a654fce180f"
	nodes := map[string]any{id: map[string]any{"nodeId": id, "type": "start", "childNodes": []any{}}}
	out := NormalizeNodes(nodes)
	if _, ok := out[id]; !ok {
		t.Fatalf("existing UUID key was remapped; keys=%v", keysOf(out))
	}
}

func keysOf(m map[string]any) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	return ks
}

// New's endpoint/stage resolution and its required-field errors are covered in
// endpoint_test.go, which keeps the two entry points (the `endpoint` attribute and
// ACXD_SDK_URL) tabled together.
