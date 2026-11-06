// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import "testing"

func TestMergeJSON(t *testing.T) {
	// empty string → empty map (not an error)
	if m, err := mergeJSON(""); err != nil || len(m) != 0 {
		t.Fatalf("empty: got %v, %v", m, err)
	}
	// valid object
	m, err := mergeJSON(`{"type":"positive","description":"d"}`)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if m["type"] != "positive" || m["description"] != "d" {
		t.Fatalf("bad parse: %#v", m)
	}
	// invalid JSON → error (guards against silently sending garbage)
	if _, err := mergeJSON(`{not json`); err == nil {
		t.Fatalf("expected error for invalid JSON")
	}
	// a JSON array is not an object → error
	if _, err := mergeJSON(`["a","b"]`); err == nil {
		t.Fatalf("expected error for non-object JSON")
	}
}

func TestFirstString(t *testing.T) {
	body := map[string]any{"knowledgeBaseId": "kb-123", "empty": "", "num": 5.0}
	if got := firstString(body, "id", "knowledgeBaseId"); got != "kb-123" {
		t.Fatalf("want kb-123, got %q", got)
	}
	// skips empty-string and non-string values, returns "" if none match
	if got := firstString(body, "empty", "num", "missing"); got != "" {
		t.Fatalf("want empty, got %q", got)
	}
}
