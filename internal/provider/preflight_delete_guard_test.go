// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
)

// The delete-time guard: "is anything still pointing at what I am about to delete?"
//
// This is the inverse of the build gate, and it exists to fire during the apply that BREAKS something
// rather than on the plan after it. The properties worth pinning are its two silences — it must not warn
// when nothing references the variable, and it must not warn when it could not complete the check —
// because a warning on every delete is a warning nobody reads.

// guardServer serves a flow listing and one flow document per id.
func guardServer(t *testing.T, flows map[string]any, breakOn string) *client.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if breakOn != "" && strings.Contains(r.URL.Path, breakOn) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"boom"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/sdk/flows" {
			items := make([]any, 0, len(flows))
			for id := range flows {
				items = append(items, map[string]any{"flowId": id})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/sdk/flows/")
		if f, ok := flows[id]; ok {
			_ = json.NewEncoder(w).Encode(f)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"not found"}`))
	}))
	t.Cleanup(srv.Close)
	c, err := client.New(client.Config{Endpoint: srv.URL, APIToken: "t", WorkspaceID: "ws"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A flow that WRITES the variable through stateModifications — the structural form.
func flowWriting(name string) any {
	return map[string]any{"nodes": map[string]any{
		"n1": map[string]any{"nodeId": "n1", "type": "basic", "metadata": map[string]any{
			"stateModifications": []any{map[string]any{"name": name, "type": "context", "modification": "set"}},
		}},
	}}
}

// A flow that READS the variable through interpolation — the textual form.
func flowReading(name string) any {
	return map[string]any{"nodes": map[string]any{
		"n1": map[string]any{"nodeId": "n1", "type": "basic", "messages": []any{
			map[string]any{"body": "hello {" + name + ":NLX.Context}"},
		}},
	}}
}

func TestDeleteGuardFindsBothReferenceForms(t *testing.T) {
	c := guardServer(t, map[string]any{
		"writer": flowWriting("keepMe"),
		"reader": flowReading("keepMe"),
		"other":  flowWriting("somethingElse"),
	}, "")
	users, checked := flowsStillReferencingContextVariable(context.Background(), c, "keepMe")
	if !checked {
		t.Fatal("the check should have completed")
	}
	if len(users) != 2 {
		t.Fatalf("expected both the writing and the reading flow, got %v", users)
	}
	// Sorted, so a warning does not reorder between runs.
	if users[0] != "reader" || users[1] != "writer" {
		t.Errorf("expected a stable sorted order, got %v", users)
	}
}

// SILENCE 1: nothing references it. A warning here would fire on every ordinary delete.
func TestDeleteGuardSilentWhenUnreferenced(t *testing.T) {
	c := guardServer(t, map[string]any{"other": flowWriting("somethingElse")}, "")
	users, checked := flowsStillReferencingContextVariable(context.Background(), c, "keepMe")
	if !checked {
		t.Fatal("the check should have completed")
	}
	if len(users) != 0 {
		t.Errorf("expected no users, got %v", users)
	}
	var d diag.Diagnostics
	warnIfContextVariableStillReferenced(context.Background(), c, "keepMe", &d)
	if d.WarningsCount() != 0 {
		t.Errorf("expected silence, got: %v", d)
	}
}

// SILENCE 2: the check could not complete. Reporting "nothing references it" on a failed read would be
// a confident wrong answer, and complaining about an unreadable workspace during a delete is noise.
func TestDeleteGuardSilentWhenItCannotCheck(t *testing.T) {
	c := guardServer(t, map[string]any{"writer": flowWriting("keepMe")}, "/sdk/flows/writer")
	users, checked := flowsStillReferencingContextVariable(context.Background(), c, "keepMe")
	if checked {
		t.Error("a failed flow read must make the answer INCOMPLETE, not negative")
	}
	if len(users) != 0 {
		t.Errorf("an incomplete check must not report users: %v", users)
	}
	var d diag.Diagnostics
	warnIfContextVariableStillReferenced(context.Background(), c, "keepMe", &d)
	if d.WarningsCount() != 0 {
		t.Errorf("an incomplete check must be silent, got: %v", d)
	}
}

// The warning has to name the flow, or it cannot be acted on.
func TestDeleteGuardWarningNamesTheFlow(t *testing.T) {
	c := guardServer(t, map[string]any{"welcomeFlow": flowWriting("keepMe")}, "")
	var d diag.Diagnostics
	warnIfContextVariableStillReferenced(context.Background(), c, "keepMe", &d)
	if d.WarningsCount() != 1 {
		t.Fatalf("expected one warning, got %d", d.WarningsCount())
	}
	w := d.Warnings()[0]
	if !strings.Contains(w.Summary(), "keepMe") {
		t.Errorf("the summary must name the variable: %q", w.Summary())
	}
	if !strings.Contains(w.Detail(), "welcomeFlow") {
		t.Errorf("the detail must name the flow so it can be fixed: %q", w.Detail())
	}
	// And it must say the warning may be stale, since Terraform does not order this against a flow
	// update that would make it moot.
	if !strings.Contains(w.Detail(), "same apply") {
		t.Errorf("the detail must explain the stale case: %q", w.Detail())
	}
}

// An empty name is a provider bug, not a reference question — and must not list every flow.
func TestDeleteGuardIgnoresEmptyName(t *testing.T) {
	c := guardServer(t, map[string]any{"writer": flowWriting("keepMe")}, "")
	if users, checked := flowsStillReferencingContextVariable(context.Background(), c, ""); checked || len(users) != 0 {
		t.Errorf("an empty name must be a no-op, got users=%v checked=%v", users, checked)
	}
}
