// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Regression locks for the Read-hydration helpers.
//
// These are the highest-risk pure functions in the provider: hydration exists so a
// console edit becomes a visible diff, but a hydration bug produces a diff that NO
// apply can ever settle (the server keeps re-sending the enriched object, the config
// can never produce it). That failure mode already shipped once in a different guise —
// a byte-order difference in nodes_json made Terraform want to destroy and recreate 10
// live flows — so every documented rule below gets a test.
//
// The nested-enrichment case in projectJSON is the single most likely thing to regress,
// because a naive top-level-only projection LOOKS correct against flat fixtures.

func TestProjectJSON(t *testing.T) {
	tests := []struct {
		name     string
		declared any
		server   any
		want     any
	}{
		{
			name:     "drops server-only top-level keys",
			declared: map[string]any{"a": 1.0},
			server:   map[string]any{"a": 1.0, "createdAt": "2026-01-01", "updatedBy": "console"},
			want:     map[string]any{"a": 1.0},
		},
		{
			name:     "surfaces a changed declared value (this is the drift we want to see)",
			declared: map[string]any{"a": 1.0},
			server:   map[string]any{"a": 2.0, "extra": true},
			want:     map[string]any{"a": 2.0},
		},
		{
			// THE case the integrator flagged: enrichment is nested, not just top level.
			// application.settings declares thresholds:{incomprehensionCount:2} and the
			// server returns that object with its other defaults filled in.
			name:     "NESTED enrichment is projected away, not adopted",
			declared: map[string]any{"thresholds": map[string]any{"incomprehensionCount": 2.0}},
			server: map[string]any{
				"thresholds": map[string]any{"incomprehensionCount": 2.0, "confidence": 0.4, "slotRetries": 3.0},
				"clusters":   map[string]any{"enabled": false},
			},
			want: map[string]any{"thresholds": map[string]any{"incomprehensionCount": 2.0}},
		},
		{
			name:     "nested drift inside a declared subtree IS surfaced",
			declared: map[string]any{"thresholds": map[string]any{"incomprehensionCount": 2.0}},
			server:   map[string]any{"thresholds": map[string]any{"incomprehensionCount": 5.0, "confidence": 0.4}},
			want:     map[string]any{"thresholds": map[string]any{"incomprehensionCount": 5.0}},
		},
		{
			// absent != removed — the same discipline as the `existence` tri-state.
			name:     "declared key the server omits keeps its declared value",
			declared: map[string]any{"a": 1.0, "b": "keep"},
			server:   map[string]any{"a": 1.0},
			want:     map[string]any{"a": 1.0, "b": "keep"},
		},
		{
			name:     "arrays project element-wise",
			declared: []any{map[string]any{"k": "v"}},
			server:   []any{map[string]any{"k": "v", "serverOnly": 1.0}},
			want:     []any{map[string]any{"k": "v"}},
		},
		{
			// A longer server array means a genuinely new element; hiding it would hide
			// real drift, so extras come through verbatim.
			name:     "extra server array element is taken verbatim",
			declared: []any{map[string]any{"k": "v"}},
			server:   []any{map[string]any{"k": "v", "x": 1.0}, map[string]any{"new": true}},
			want:     []any{map[string]any{"k": "v"}, map[string]any{"new": true}},
		},
		{
			name:     "type change is drift: server wins",
			declared: map[string]any{"a": map[string]any{"nested": true}},
			server:   map[string]any{"a": "now-a-string"},
			want:     map[string]any{"a": "now-a-string"},
		},
		{
			name:     "scalar: server wins",
			declared: "old",
			server:   "new",
			want:     "new",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := projectJSON(tc.declared, tc.server)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("projectJSON()\n  got:  %#v\n  want: %#v", got, tc.want)
			}
		})
	}
}

func TestRefreshDeclaredJSON(t *testing.T) {
	t.Run("unchanged returns the ORIGINAL bytes so key order never churns", func(t *testing.T) {
		// The SDK re-serializes in its own key order. If hydration wrote the server's
		// bytes back on every read, state would differ from config byte-wise forever.
		prior := types.StringValue(`{"b":2,"a":1}`) // deliberately not alphabetical
		server := map[string]any{"a": 1.0, "b": 2.0, "createdAt": "x"}
		got := refreshDeclaredJSON(prior, server)
		if got.ValueString() != prior.ValueString() {
			t.Errorf("expected original bytes preserved\n  got:  %s\n  want: %s", got.ValueString(), prior.ValueString())
		}
	})

	t.Run("real drift is written back", func(t *testing.T) {
		prior := types.StringValue(`{"a":1}`)
		got := refreshDeclaredJSON(prior, map[string]any{"a": 9.0})
		var m map[string]any
		if err := json.Unmarshal([]byte(got.ValueString()), &m); err != nil {
			t.Fatalf("result is not valid JSON: %v", err)
		}
		if m["a"] != 9.0 {
			t.Errorf("expected drift a=9, got %v", m)
		}
	})

	t.Run("non-object server value keeps state", func(t *testing.T) {
		prior := types.StringValue(`{"a":1}`)
		for _, v := range []any{nil, "string", 42.0, []any{1.0}} {
			if got := refreshDeclaredJSON(prior, v); got.ValueString() != prior.ValueString() {
				t.Errorf("server=%#v should keep state, got %s", v, got.ValueString())
			}
		}
	})

	t.Run("empty server object keeps state", func(t *testing.T) {
		prior := types.StringValue(`{"a":1}`)
		if got := refreshDeclaredJSON(prior, map[string]any{}); got.ValueString() != prior.ValueString() {
			t.Errorf("empty server object should keep state, got %s", got.ValueString())
		}
	})

	t.Run("unparseable or empty prior keeps state (nothing to project onto)", func(t *testing.T) {
		for _, p := range []types.String{types.StringValue("not json"), types.StringValue(""), types.StringNull()} {
			got := refreshDeclaredJSON(p, map[string]any{"a": 1.0})
			if got.ValueString() != p.ValueString() {
				t.Errorf("prior=%q should be kept, got %q", p.ValueString(), got.ValueString())
			}
		}
	})

	t.Run("skipKeys keep their declared value even when the server differs", func(t *testing.T) {
		// Used where a key is write-only or server-rewritten and must not drive a diff.
		prior := types.StringValue(`{"a":1,"secret":"mine"}`)
		got := refreshDeclaredJSON(prior, map[string]any{"a": 1.0, "secret": "SERVER-REWROTE"}, "secret")
		if got.ValueString() != prior.ValueString() {
			t.Errorf("skipped key should not cause a diff\n  got:  %s\n  want: %s", got.ValueString(), prior.ValueString())
		}
	})
}

func TestRefreshOptionalString(t *testing.T) {
	tests := []struct {
		name  string
		prior types.String
		v     any
		want  types.String
	}{
		// Our writes omit empty strings, so the server reports unset as "". Writing that
		// over a null would show `"" -> null` on every plan, forever.
		{"server empty + null state: both mean unset, keep null", types.StringNull(), "", types.StringNull()},
		{"absent from response: no information, keep state", types.StringValue("keep"), nil, types.StringValue("keep")},
		{"non-string in response: keep state", types.StringValue("keep"), 42.0, types.StringValue("keep")},
		{"server value adopted", types.StringNull(), "new", types.StringValue("new")},
		{"server change adopted", types.StringValue("old"), "new", types.StringValue("new")},
		// A server-side clear of a previously non-empty value IS real drift.
		{"server cleared a set value: surface it", types.StringValue("was-set"), "", types.StringValue("")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := refreshOptionalString(tc.prior, tc.v)
			if got.IsNull() != tc.want.IsNull() || got.ValueString() != tc.want.ValueString() {
				t.Errorf("got (null=%v, %q), want (null=%v, %q)",
					got.IsNull(), got.ValueString(), tc.want.IsNull(), tc.want.ValueString())
			}
		})
	}
}

func TestMergeSlotValue(t *testing.T) {
	// Slot-type hydration has to avoid three specific perpetual-diff traps, all
	// documented on slotTypeResource.hydrate.
	t.Run("unpinned value_id stays null", func(t *testing.T) {
		// The backend mints a fresh valueId on recreate. Adopting the server's uuid would
		// make every unpinned value a permanent `null -> "<uuid>"` diff AND silently
		// change what the next apply sends.
		prior := slotValueModel{Value: types.StringValue("Auto"), ValueID: types.StringNull()}
		got := mergeSlotValue(prior, map[string]any{"value": "Auto", "valueId": "server-uuid-123"})
		if !got.ValueID.IsNull() {
			t.Errorf("unpinned value_id must stay null, got %q", got.ValueID.ValueString())
		}
	})

	t.Run("pinned value_id is refreshed", func(t *testing.T) {
		prior := slotValueModel{Value: types.StringValue("Auto"), ValueID: types.StringValue("pinned-1")}
		got := mergeSlotValue(prior, map[string]any{"value": "Auto", "valueId": "pinned-1"})
		if got.ValueID.ValueString() != "pinned-1" {
			t.Errorf("pinned value_id should be kept/refreshed, got %q", got.ValueID.ValueString())
		}
	})

	t.Run("matching synonyms keep the prior null-vs-empty representation", func(t *testing.T) {
		// Writes always send `synonyms: []` and the server echoes `[]`, but a config that
		// omits synonyms has it NULL in state. Equal sets must not change representation.
		prior := slotValueModel{Value: types.StringValue("Auto"), Synonyms: nil}
		got := mergeSlotValue(prior, map[string]any{"value": "Auto", "synonyms": []any{}})
		if len(got.Synonyms) != 0 {
			t.Errorf("empty-vs-null synonyms should stay as they were, got %#v", got.Synonyms)
		}
	})

	t.Run("changed synonyms are surfaced", func(t *testing.T) {
		prior := slotValueModel{Value: types.StringValue("Auto"), Synonyms: []types.String{types.StringValue("car")}}
		got := mergeSlotValue(prior, map[string]any{"value": "Auto", "synonyms": []any{"car", "vehicle"}})
		if len(got.Synonyms) != 2 {
			t.Fatalf("expected 2 synonyms (real drift), got %#v", got.Synonyms)
		}
	})
}
