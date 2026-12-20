// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Two gates for per-resource workspace scoping, because the failure they guard against is the worst
// this provider can produce: a request sent to the WRONG WORKSPACE. That does not error. It creates,
// reads or deletes a real object in somebody else's tenancy, reports success, and records the result
// in state as though it were correct.
//
// Neither gate can be satisfied by a resource that compiles but forgot a step, which is the whole
// point — there are sixteen resource types and the edit is mechanical, so the plausible bug is not a
// wrong decision but a missed file.

// GATE 1 (schema): every resource exposes `workspace_id`, and exposes it with the semantics that make
// it safe. Optional so it may be inherited; Computed so state records where the object actually
// lives; RequiresReplace because the API has no move-between-workspaces operation and a tenancy
// change means a different object.
func TestEveryResourceHasWorkspaceID(t *testing.T) {
	p := New("test")()
	var missing, notComputed, noReplace, noKeep []string

	for _, f := range p.Resources(t.Context()) {
		r := f()
		var md resource.MetadataResponse
		r.Metadata(t.Context(), resource.MetadataRequest{ProviderTypeName: "acxd"}, &md)
		var sr resource.SchemaResponse
		r.Schema(t.Context(), resource.SchemaRequest{}, &sr)

		attr, ok := sr.Schema.Attributes["workspace_id"]
		if !ok {
			missing = append(missing, md.TypeName)
			continue
		}
		s, ok := attr.(schema.StringAttribute)
		if !ok {
			missing = append(missing, md.TypeName+" (not a StringAttribute)")
			continue
		}
		if !s.Optional || !s.Computed {
			notComputed = append(notComputed, md.TypeName)
		}
		// Compare by TYPE IDENTITY against the real modifier, not by its description text. An
		// earlier version of this test matched the word "replace" in Description(), which silently
		// passed nothing: the framework's wording is "destroy and recreate the resource". Type
		// identity cannot drift with a framework rewording.
		wantReplace := reflect.TypeOf(stringplanmodifier.RequiresReplace())
		wantKeep := reflect.TypeOf(stringplanmodifier.UseStateForUnknown())
		var hasReplace, hasKeep bool
		for _, pm := range s.PlanModifiers {
			switch reflect.TypeOf(pm) {
			case wantReplace:
				hasReplace = true
			case wantKeep:
				hasKeep = true
			}
		}
		// acxd_workspace is exempt, and the exemption is the safety property rather than a
		// concession to it. Everywhere else `workspace_id` names the CONTAINER, so a change means a
		// different object and must replace. On acxd_workspace it names the AUTHORIZER — which
		// credential context talks about the workspace — which is not a property of the workspace.
		// RequiresReplace there would mean re-pointing your authorizer destroys a tenancy and
		// everything inside it. It was written that way once; this comment exists so it is not
		// written that way again.
		//
		// acxd_role and acxd_programmatic_user are exempt for the same reason: they belong to the
		// account, not to a workspace, so `workspace_id` only picks the `x-workspace-id` header their
		// requests carry. A token scoped to one workspace needs that header, and replacing a role or a
		// user to add it would swap the access-control objects themselves.
		headerOnly := map[string]string{
			"acxd_workspace":         "it names the workspace that AUTHORIZES this one, not the one containing it. Replacing on a change would destroy the workspace and every object inside it because someone re-pointed a credential.",
			"acxd_role":              "a role belongs to the account, and the attribute only picks the request header. Replacing on a change would swap the role, and every grant made through it, to add a header.",
			"acxd_programmatic_user": "a programmatic user belongs to the account, and the attribute only picks the request header. Replacing on a change would swap the user and its tokens to add a header.",
		}
		why, exempt := headerOnly[md.TypeName]
		if !hasReplace && !exempt {
			noReplace = append(noReplace, md.TypeName)
		}
		if hasReplace && exempt {
			t.Errorf("%s.workspace_id must NOT force replacement: %s", md.TypeName, why)
		}
		if !hasKeep {
			// Without it, an omitted workspace_id replans as "known after apply" forever, and every
			// plan shows a diff on a resource nothing changed about.
			noKeep = append(noKeep, md.TypeName)
		}
	}

	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("%d resource(s) have no `workspace_id`, so they can only ever address the "+
			"provider's workspace and cannot take part in a single-apply workspace creation:\n  %s",
			len(missing), strings.Join(missing, "\n  "))
	}
	if len(notComputed) > 0 {
		t.Errorf("`workspace_id` must be Optional AND Computed (omitted means inherit, and the "+
			"resolved value is written back so state records the tenancy): %s",
			strings.Join(notComputed, ", "))
	}
	if len(noReplace) > 0 {
		t.Errorf("`workspace_id` must carry RequiresReplace — there is no move-between-workspaces "+
			"API and changing it means a different object: %s", strings.Join(noReplace, ", "))
	}
	if len(noKeep) > 0 {
		t.Errorf("`workspace_id` must carry UseStateForUnknown, or an omitted value replans as "+
			"\"known after apply\" on every run: %s", strings.Join(noKeep, ", "))
	}
}

// GATE 2 (source): no resource reaches the API through the provider-wide client. Every request must
// go through a client scoped by the resource's own workspace_id, or the attribute is decoration.
//
// A source-level check rather than a behavioral one because that is what actually catches this. A
// resource that forgot to scope still compiles, still passes its own tests against a provider whose
// workspace happens to be the right one, and only misbehaves when a config sets workspace_id per
// resource — the exact case no existing test covers.
//
// `r.c` remains legal as an ARGUMENT (scopedClient(r.c, …), resolveWorkspaceID(r.c, …)): those are
// how the provider default is read. What is banned is calling through it.
func TestNoResourceCallsTheUnscopedClient(t *testing.T) {
	files, err := filepath.Glob("resource_*.go")
	if err != nil {
		t.Fatal(err)
	}
	// r.c.Do(...), r.c.Stage(), listFind(ctx, r.c, ...) — any use of r.c that is not being passed
	// to one of the two helpers whose job is to read the provider default.
	callThrough := regexp.MustCompile(`r\.c\.[A-Za-z]`)
	passedBare := regexp.MustCompile(`[^(,]\s*\br\.c\b\s*[,)]`)

	var offenders []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			code := line
			if idx := strings.Index(code, "//"); idx >= 0 {
				code = code[:idx] // comments may discuss r.c freely
			}
			if callThrough.MatchString(code) {
				offenders = append(offenders, f+":"+itoa(i+1)+": calls through the unscoped client: "+strings.TrimSpace(line))
				continue
			}
			if passedBare.MatchString(code) &&
				!strings.Contains(code, "scopedClient(") && !strings.Contains(code, "resolveWorkspaceID(") {
				offenders = append(offenders, f+":"+itoa(i+1)+": passes the unscoped client: "+strings.TrimSpace(line))
			}
		}
	}
	if len(offenders) > 0 {
		t.Errorf("%d site(s) bypass per-resource workspace scoping. Each would send its request to "+
			"the PROVIDER's workspace regardless of the resource's `workspace_id` — silently, with a "+
			"success and a state write:\n  %s", len(offenders), strings.Join(offenders, "\n  "))
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}

// GATE 3 (source): every state write resolves the effective workspace_id first.
//
// This gate exists because the acceptance suite caught what two source gates and 72 unit tests did
// not. `acxd_knowledge_base_document` wrote state four times without ever resolving `workspace_id`,
// so the attribute stayed UNKNOWN through apply and the framework rejected the result outright:
//
//	Error: Provider returned invalid result object after apply
//
// the provider still indicated an unknown value for
// acxd_knowledge_base_document.d.workspace_id
//
// It was the one file whose requests go through helpers that scope themselves from the model rather
// than a `c := scopedClient(...)` local, so the mechanical pass that added these calls keyed on the
// local and skipped it. A counting gate does not care how the file is shaped.
//
// Counting rather than parsing on purpose: the failure mode is a MISSING call, and "fewer resolves
// than state writes" catches that whatever the surrounding code looks like. It over-counts a resource
// that resolves twice for one write, which is harmless — no resource does.
func TestEveryResourceResolvesWorkspaceID(t *testing.T) {
	files, err := filepath.Glob("resource_*.go")
	if err != nil {
		t.Fatal(err)
	}
	var offenders []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		writes := strings.Count(src, "resp.State.Set(ctx, &m)")
		resolves := strings.Count(src, "resolveWorkspaceID(")
		if writes > resolves {
			offenders = append(offenders, f+": "+itoa(writes)+" state write(s), only "+
				itoa(resolves)+" resolveWorkspaceID call(s)")
		}
	}
	if len(offenders) > 0 {
		t.Errorf("%d resource(s) can write state with workspace_id still unknown, which fails the "+
			"apply with \"provider produced inconsistent result\" and reads to the user as a provider "+
			"bug (it is one):\n  %s", len(offenders), strings.Join(offenders, "\n  "))
	}
}

// The helpers' own contracts, since every resource now depends on them being exactly right.
func TestScopedClientAndResolve(t *testing.T) {
	base, err := client.New(client.Config{
		Region: "ca-central-1", APIToken: "acxd_live_x", WorkspaceID: "provider-ws",
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("a declared workspace wins", func(t *testing.T) {
		got := scopedClient(base, types.StringValue("resource-ws"))
		if got.WorkspaceID() != "resource-ws" {
			t.Errorf("scoped to %q, want resource-ws", got.WorkspaceID())
		}
		if base.WorkspaceID() != "provider-ws" {
			t.Errorf("the base client was MUTATED to %q; ForWorkspace must copy, or one resource's "+
				"workspace would leak into every other resource sharing the provider", base.WorkspaceID())
		}
	})

	for name, v := range map[string]types.String{
		"null":    types.StringNull(),
		"unknown": types.StringUnknown(),
		"empty":   types.StringValue(""),
	} {
		t.Run(name+" inherits the provider's", func(t *testing.T) {
			if got := scopedClient(base, v); got.WorkspaceID() != "provider-ws" {
				t.Errorf("scoped to %q, want provider-ws", got.WorkspaceID())
			}
		})
	}

	t.Run("unknown must inherit, not error", func(t *testing.T) {
		// During the plan that creates a workspace, a dependent resource's workspace_id IS
		// unknown. Treating that as an error would break the single-apply path this all exists for.
		if scopedClient(base, types.StringUnknown()) == nil {
			t.Fatal("unknown produced a nil client")
		}
	})

	t.Run("resolve records the effective workspace, never unknown", func(t *testing.T) {
		if got := resolveWorkspaceID(base, types.StringUnknown()); got.ValueString() != "provider-ws" {
			t.Errorf("resolve(unknown) = %v, want provider-ws — an unknown Computed value left in "+
				"state fails the apply with \"provider produced inconsistent result\"", got)
		}
		if got := resolveWorkspaceID(base, types.StringValue("resource-ws")); got.ValueString() != "resource-ws" {
			t.Errorf("resolve(declared) = %v, want resource-ws", got)
		}
	})

	t.Run("no workspace anywhere resolves to null, and the request is still sent", func(t *testing.T) {
		bare, err := client.New(client.Config{Region: "ca-central-1", APIToken: "acxd_live_x"})
		if err != nil {
			t.Fatalf("New must accept a missing workspace, since a resource may supply it: %v", err)
		}
		if got := resolveWorkspaceID(bare, types.StringNull()); !got.IsNull() {
			t.Errorf("resolve = %v, want null", got)
		}
		// No assertion that Do refuses. It used to, and that made every TEAM-scoped route
		// unreachable — /sdk/workspaces, /sdk/team, /sdk/roles and friends need no workspace, and
		// CreateWorkspace is the one a caller needs before they hold any workspace at all. The
		// header is now omitted when unset and the service decides; internal/client covers both
		// halves of that in TestNoWorkspace_RequestIsStillSent and
		// TestNoWorkspace_ServiceRefusalIsTranslated.
	})
}
