// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"reflect"
	"testing"
)

// decodeDiff parses a captured response body the way the client hands it over.
func decodeDiff(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("fixture is not valid JSON: %v", err)
	}
	return m
}

// A real response with one modified flow, captured live and neutralised only in the flow id.
const diffOneChangedFlow = `{"application":{"bot":{"properties":[],"settings":[],"modifiedSlots":[],
 "modifiedVariables":[],"modifiedActions":[],"attachedIntents":[],"detachedIntents":[],
 "modifiedIntents":[{"intentId":"exampleMainMenu","languageDependent":[],"attachedSlots":[],
 "detachedSlots":[],"modifiedSlots":[],"attachedTrees":[],"detachedTrees":[],"modifiedTrees":[]}]}}}`

// The same response for two identical builds: every list empty.
const diffNoChanges = `{"application":{"bot":{"properties":[],"settings":[],"modifiedSlots":[],
 "modifiedVariables":[],"modifiedActions":[],"attachedIntents":[],"detachedIntents":[],
 "modifiedIntents":[]}}}`

func TestDiffHasChanges(t *testing.T) {
	if !diffHasChanges(decodeDiff(t, diffOneChangedFlow)) {
		t.Error("a diff reporting a modified flow must report has_changes")
	}
	if diffHasChanges(decodeDiff(t, diffNoChanges)) {
		t.Error("a diff with every change list empty must not report has_changes")
	}
}

// The gate must not answer "no changes" for a change category the service adds later. That is the
// one failure mode a promotion gate cannot have — it reads as approval.
func TestDiffHasChangesSeesUnknownCategories(t *testing.T) {
	body := decodeDiff(t, `{"application":{"bot":{"modifiedIntents":[],
	 "modifiedSomethingWeHaveNeverHeardOf":[{"id":"x"}]}}}`)
	if !diffHasChanges(body) {
		t.Error("an unrecognised non-empty change list must still count as a change")
	}
}

// A body that is not the expected shape must not be read as "nothing changed" either — but
// has_changes cannot invent a change from nothing, so the honest answer is false and the caller
// still has diff_json. This pins the behaviour so a later refactor states its choice deliberately.
func TestDiffHasChangesOnUnexpectedShape(t *testing.T) {
	for name, body := range map[string]string{
		"empty":       `{}`,
		"no bot":      `{"application":{}}`,
		"bot is null": `{"application":{"bot":null}}`,
	} {
		if diffHasChanges(decodeDiff(t, body)) {
			t.Errorf("%s: expected false rather than a fabricated change", name)
		}
	}
}

func TestChangedFlowIDs(t *testing.T) {
	got := changedFlowIDs(decodeDiff(t, diffOneChangedFlow))
	if want := []string{"exampleMainMenu"}; !reflect.DeepEqual(got, want) {
		t.Errorf("changedFlowIDs = %v, want %v", got, want)
	}
	if got := changedFlowIDs(decodeDiff(t, diffNoChanges)); len(got) != 0 {
		t.Errorf("an unchanged build reported flow ids: %v", got)
	}
}

// Ids are collected from attach and detach as well as modify, de-duplicated, and returned in
// first-seen order — a set rendered in map order would churn the plan on every refresh.
func TestChangedFlowIDsDeduplicatesAndOrders(t *testing.T) {
	body := decodeDiff(t, `{"application":{"bot":{
	 "attachedIntents":[{"intentId":"aaa"}],
	 "detachedIntents":[{"intentId":"bbb"}],
	 "modifiedIntents":[{"intentId":"aaa","modifiedTrees":[{"intentId":"aaa"}]},{"intentId":"ccc"}]}}}`)
	got := changedFlowIDs(body)
	if len(got) != 3 {
		t.Fatalf("expected 3 distinct ids, got %v", got)
	}
	seen := map[string]bool{}
	for _, id := range got {
		if seen[id] {
			t.Errorf("%q appears twice in %v", id, got)
		}
		seen[id] = true
	}
	for _, want := range []string{"aaa", "bbb", "ccc"} {
		if !seen[want] {
			t.Errorf("missing %q from %v", want, got)
		}
	}
	// Stable across calls: same input, same order.
	if again := changedFlowIDs(body); !reflect.DeepEqual(got, again) {
		t.Errorf("order is not stable: %v then %v", got, again)
	}
}
