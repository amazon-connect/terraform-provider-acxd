// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"net/http"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

// updatedAt joined KnowledgeBaseDocumentSummary in SDK v0.8.0. Since a service fix
// (all Regions, 2026-12-16) the documents listing returns the model's createdAt/updatedAt; before it,
// raw storage records named them createdTimestamp/lastUpdatedTimestamp. Both shapes are read, the
// current one first.
func TestApplyDocumentSummary_UpdatedAt(t *testing.T) {
	cases := []struct {
		name string
		sum  map[string]any
		want types.String
	}{
		{"model name", map[string]any{"documentId": "d", "updatedAt": "2026-12-18T10:00:00Z"}, types.StringValue("2026-12-18T10:00:00Z")},
		{"old raw storage name", map[string]any{"documentId": "d", "lastUpdatedTimestamp": "2026-12-18T11:00:00Z"}, types.StringValue("2026-12-18T11:00:00Z")},
		{"model name wins", map[string]any{"documentId": "d", "lastUpdatedTimestamp": "2026-12-18T11:00:00Z", "updatedAt": "2026-12-18T10:00:00Z"}, types.StringValue("2026-12-18T10:00:00Z")},
		{"epoch seconds", map[string]any{"documentId": "d", "updatedAt": float64(1766052000)}, types.StringValue("2025-12-18T10:00:00Z")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := kbDocumentModel{UpdatedAt: types.StringNull(), CreatedAt: types.StringNull()}
			applyDocumentSummary(&m, tc.sum)
			if !m.UpdatedAt.Equal(tc.want) {
				t.Errorf("updated_at = %s, want %s", m.UpdatedAt, tc.want)
			}
			if !m.CreatedAt.IsNull() {
				t.Errorf("created_at must not be filled from an updated timestamp, got %s", m.CreatedAt)
			}
		})
	}
	t.Run("absent stays as it was", func(t *testing.T) {
		// An API that predates updatedAt returns none: the attribute stays null (resolved, not
		// unknown), and a prior value is not wiped.
		m := kbDocumentModel{UpdatedAt: types.StringNull()}
		applyDocumentSummary(&m, map[string]any{"documentId": "d", "uploadStatus": "UPLOADED"})
		if !m.UpdatedAt.IsNull() {
			t.Errorf("updated_at = %s, want null", m.UpdatedAt)
		}
		m.UpdatedAt = types.StringValue("2026-12-18T10:00:00Z")
		applyDocumentSummary(&m, map[string]any{"documentId": "d"})
		if m.UpdatedAt.ValueString() != "2026-12-18T10:00:00Z" {
			t.Errorf("updated_at was wiped: %s", m.UpdatedAt)
		}
	})
}

// The same through the read path: a fake listing in the shape the service returns today.
func TestKBDocumentReadFillsUpdatedAtFromListing(t *testing.T) {
	m := &kbDocumentModel{
		KnowledgeBaseID: types.StringValue("3f1c0000-0000-4000-8000-000000000000"),
		DocumentID:      types.StringValue("manuals/policy.pdf"),
		CreatedAt:       types.StringNull(),
		UpdatedAt:       types.StringNull(),
	}
	r := &kbDocumentResource{c: newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != "/sdk/knowledge-bases/3f1c0000-0000-4000-8000-000000000000/documents" {
			http.Error(w, `{"message":"unexpected"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[
			{"documentId":"other.pdf","uploadStatus":"UPLOADED","updatedAt":"2026-01-01T00:00:00Z"},
			{"documentId":"manuals/policy.pdf","uploadStatus":"UPLOADED",
			 "createdAt":"2026-12-17T09:00:00Z","updatedAt":"2026-12-18T09:30:00Z"}]}`))
	}))}
	lr := r.findInList(context.Background(), m)
	if lr.found != existsYes {
		t.Fatalf("found = %v, want existsYes (err %v)", lr.found, lr.err)
	}
	applyDocumentSummary(m, lr.item)
	if got := m.UpdatedAt.ValueString(); got != "2026-12-18T09:30:00Z" {
		t.Errorf("updated_at = %q, want the matching document's timestamp", got)
	}
	if got := m.CreatedAt.ValueString(); got != "2026-12-17T09:00:00Z" {
		t.Errorf("created_at = %q: adding updated_at must not disturb it", got)
	}
}
