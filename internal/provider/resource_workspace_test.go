// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"reflect"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Regression locks for acxd_workspace.
//
// A workspace is the container for everything else, so its failure modes are the worst in the
// provider: read the id under the wrong key and Create reports success while state holds no id at
// all; conclude wrongly that a workspace is gone and Terraform proposes recreating an entire
// tenancy. Both are locked below.

// The naming trap, made a test so nobody "fixes" it in either direction.
//
// The SDK returns `workspaceId`. The CONSOLE's API returns the same value as `applicationId`
// (captured: `PUT /acxd/api/cxn/applications` -> `{"applicationId":"e5f6a7b8-…"}`), and
// the SDK separately has an `applications` collection meaning AGENTS. The resource talks only to the
// SDK, so it must read `workspaceId` and must NOT accept `applicationId` — silently accepting the
// latter would let an agent id land in a workspace's state and every subsequent request would be
// scoped to the wrong thing.
func TestWorkspaceHydrate_ReadsWorkspaceIdOnly(t *testing.T) {
	t.Run("reads workspaceId", func(t *testing.T) {
		var m workspaceModel
		m.hydrate(map[string]any{"workspaceId": "d4c3b2a1", "name": "workspace-one"})
		if got := m.ID.ValueString(); got != "d4c3b2a1" {
			t.Errorf("ID = %q, want d4c3b2a1", got)
		}
		if got := m.Name.ValueString(); got != "workspace-one" {
			t.Errorf("Name = %q, want example", got)
		}
	})

	t.Run("does NOT adopt applicationId as the workspace id", func(t *testing.T) {
		var m workspaceModel
		m.hydrate(map[string]any{"applicationId": "e5f6a7b8", "name": "workspace-two"})
		if !m.ID.IsNull() {
			t.Errorf("ID = %q; applicationId is the console's name for this value and the SDK's name "+
				"for an AGENT id. Adopting it here would scope every later request to the wrong object.",
				m.ID.ValueString())
		}
	})

	t.Run("an empty workspaceId does not overwrite a known id", func(t *testing.T) {
		m := workspaceModel{ID: types.StringValue("d4c3b2a1")}
		m.hydrate(map[string]any{"workspaceId": "", "name": "workspace-one"})
		if got := m.ID.ValueString(); got != "d4c3b2a1" {
			t.Errorf("ID = %q, want the prior id retained", got)
		}
	})
}

// Tags are three-state, and the middle state is the one that bites: null means "not managed here",
// so neither body() nor hydrate() may touch them. Sending `tags: []` for a null would silently clear
// tags somebody set in the console.
func TestWorkspaceTags_NullMeansUnmanaged(t *testing.T) {
	t.Run("body omits tags when null", func(t *testing.T) {
		m := workspaceModel{Name: types.StringValue("ws")}
		if _, present := m.body()["tags"]; present {
			t.Error("body() sent tags for a null list; that would clear tags set elsewhere")
		}
	})

	t.Run("body sends an explicit empty list", func(t *testing.T) {
		m := workspaceModel{Name: types.StringValue("ws"), Tags: []types.String{}}
		v, present := m.body()["tags"]
		if !present {
			t.Fatal("body() omitted tags for an explicit empty list; that is how a config CLEARS tags")
		}
		got, ok := v.([]any)
		if !ok {
			t.Fatalf("tags is %T, want []any (tfStrings' return type, which encoding/json needs)", v)
		}
		if len(got) != 0 {
			t.Errorf("tags = %v, want []", got)
		}
	})

	t.Run("hydrate leaves null tags alone", func(t *testing.T) {
		var m workspaceModel
		m.hydrate(map[string]any{"workspaceId": "x", "tags": []any{"fromConsole"}})
		if m.Tags != nil {
			t.Errorf("Tags = %v, want nil: the config does not manage tags, so a server value must "+
				"not become a permanent diff", m.Tags)
		}
	})

	t.Run("hydrate refreshes managed tags", func(t *testing.T) {
		m := workspaceModel{Tags: []types.String{types.StringValue("old")}}
		m.hydrate(map[string]any{"workspaceId": "x", "tags": []any{"new", "second"}})
		want := []types.String{types.StringValue("new"), types.StringValue("second")}
		if !reflect.DeepEqual(m.Tags, want) {
			t.Errorf("Tags = %v, want %v", m.Tags, want)
		}
	})

	t.Run("hydrate skips non-string tag members rather than panicking", func(t *testing.T) {
		m := workspaceModel{Tags: []types.String{types.StringValue("old")}}
		m.hydrate(map[string]any{"workspaceId": "x", "tags": []any{"keep", 42, nil}})
		want := []types.String{types.StringValue("keep")}
		if !reflect.DeepEqual(m.Tags, want) {
			t.Errorf("Tags = %v, want %v", m.Tags, want)
		}
	})
}

// tagsEqual decides whether Update sends a PATCH at all, so a wrong answer is either a lost change
// or an infinite diff.
func TestTagsEqual(t *testing.T) {
	s := func(v ...string) []types.String {
		out := make([]types.String, 0, len(v))
		for _, x := range v {
			out = append(out, types.StringValue(x))
		}
		return out
	}
	tests := []struct {
		name string
		a, b []types.String
		want bool
	}{
		{"both nil", nil, nil, true},
		{"nil and empty are both \"no tags\"", nil, s(), true},
		{"same order", s("a", "b"), s("a", "b"), true},
		{"different order is a real change (this API's list is ordered)", s("a", "b"), s("b", "a"), false},
		{"different length", s("a"), s("a", "b"), false},
		{"different value", s("a"), s("z"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tagsEqual(tt.a, tt.b); got != tt.want {
				t.Errorf("tagsEqual(%v, %v) = %v, want %v", tt.a, tt.b, got, tt.want)
			}
		})
	}
}

// settleComputed exists because the framework rejects an unknown value after apply, and a real
// workspace GET returns only createdAt/name/updatedAt/workspaceId — `version` and `updatedBy` are
// absent, so nothing else would ever resolve them.
func TestWorkspaceSettleComputed_NoUnknownsSurvive(t *testing.T) {
	m := workspaceModel{
		ID:        types.StringValue("x"),
		CreatedAt: types.StringUnknown(),
		UpdatedAt: types.StringUnknown(),
		UpdatedBy: types.StringUnknown(),
		Version:   types.StringUnknown(),
	}
	m.settleComputed()
	for name, f := range map[string]types.String{
		"created_at": m.CreatedAt, "updated_at": m.UpdatedAt,
		"updated_by": m.UpdatedBy, "version": m.Version,
	} {
		if f.IsUnknown() {
			t.Errorf("%s is still unknown; the apply would fail with \"provider produced inconsistent result\"", name)
		}
		if !f.IsNull() {
			t.Errorf("%s = %q, want null", name, f.ValueString())
		}
	}

	t.Run("a value the server did send is preserved", func(t *testing.T) {
		m := workspaceModel{CreatedAt: types.StringValue("2026-08-20T13:48:36.824Z"), Version: types.StringUnknown()}
		m.settleComputed()
		if got := m.CreatedAt.ValueString(); got != "2026-08-20T13:48:36.824Z" {
			t.Errorf("created_at = %q, want it left alone", got)
		}
		if !m.Version.IsNull() {
			t.Error("version should have settled to null")
		}
	})
}

// The name pattern is validated at plan time on purpose: the service's 400 quotes the regex but does
// not say which character offended, and underscores — the single most likely thing a Terraform user
// types — are rejected.
func TestWorkspaceNamePattern(t *testing.T) {
	ok := []string{"workspace-one", "workspace-two", "My Workspace", "O'Brien", "a,b", "a.b", "a-b", "A"}
	bad := []string{"my_workspace", "", "emoji🙂", "tab\there", "slash/es", "paren(s)"}
	for _, s := range ok {
		if !workspaceNamePattern.MatchString(s) {
			t.Errorf("%q should be accepted", s)
		}
	}
	for _, s := range bad {
		if workspaceNamePattern.MatchString(s) {
			t.Errorf("%q should be rejected", s)
		}
	}
}
