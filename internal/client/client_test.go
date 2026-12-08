// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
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

// --- helpers -----------------------------------------------------------------

func countKey(v any, key string) int {
	n := 0
	switch t := v.(type) {
	case map[string]any:
		if _, ok := t[key]; ok {
			n++
		}
		for _, sub := range t {
			n += countKey(sub, key)
		}
	case []any:
		for _, sub := range t {
			n += countKey(sub, key)
		}
	}
	return n
}
