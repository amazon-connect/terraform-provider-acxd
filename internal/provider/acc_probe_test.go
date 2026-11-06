// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// Unit locks for the destroy-check plumbing in acc_destroy_test.go.
//
// CheckDestroy itself only ever runs under TF_ACC, so without these its first exercise would
// be a live run against the shared workspace — where a harness bug shows up either as a suite
// that passes while proving nothing, or as a red suite that blames the provider for a defect
// in the test code. Both are cheap to rule out against httptest instead.

// accFakeListHandler serves paginated collection listings: pages[path] is the sequence of
// pages returned for that collection, and a path that is absent answers 403 the way an
// unmatched API Gateway route does.
func accFakeListHandler(pages map[string][][]map[string]any) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := pages[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Missing Authentication Token"}`))
			return
		}
		idx, _ := strconv.Atoi(r.URL.Query().Get("nextToken"))
		if idx < 0 || idx >= len(p) {
			idx = 0
		}
		body := map[string]any{"items": p[idx]}
		if idx+1 < len(p) {
			body["nextToken"] = strconv.Itoa(idx + 1)
		}
		w.Header().Set("content-type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	})
}

func TestDestroyProbeVerdicts(t *testing.T) {
	const flows = "/sdk/flows"
	flowProbe := accProbes["acxd_flow"]

	t.Run("a record that is gone passes", func(t *testing.T) {
		c := newTestClient(t, accFakeListHandler(map[string][][]map[string]any{
			flows: {{{"flowId": "someoneElsesFlow"}}},
		}))
		if err := accProbeAbsent(t.Context(), c, flowProbe, flows, "zzprobeAccFlow", 0); err != nil {
			t.Fatalf("absent record reported as present: %v", err)
		}
	})

	t.Run("a record that survived the destroy fails", func(t *testing.T) {
		c := newTestClient(t, accFakeListHandler(map[string][][]map[string]any{
			flows: {{{"flowId": "zzprobeAccFlow"}}},
		}))
		err := accProbeAbsent(t.Context(), c, flowProbe, flows, "zzprobeAccFlow", 0)
		if err == nil {
			t.Fatal("a surviving resource passed the destroy check: this is the state-only-Delete bug going unnoticed")
		}
		if errors.Is(err, errAccProbeInconclusive) {
			t.Fatalf("a listed record must be a verdict, not inconclusive: %v", err)
		}
	})

	t.Run("a failed listing is inconclusive, never a verdict", func(t *testing.T) {
		// No entry for the collection ⇒ 403, which is also what a domain with no LIST route
		// would answer. Failing the test on that would make every suite hostage to one
		// unhealthy endpoint.
		c := newTestClient(t, accFakeListHandler(nil))
		err := accProbeAbsent(t.Context(), c, flowProbe, flows, "zzprobeAccFlow", 0)
		if !errors.Is(err, errAccProbeInconclusive) {
			t.Fatalf("err = %v, want errAccProbeInconclusive", err)
		}
	})

	t.Run("the second page is searched too", func(t *testing.T) {
		// listFind reads one page only; this workspace has held 200+ records at once, so a
		// single-page probe would report a page-2 orphan as destroyed.
		c := newTestClient(t, accFakeListHandler(map[string][][]map[string]any{
			flows: {
				{{"flowId": "someoneElsesFlow"}},
				{{"flowId": "zzprobeAccFlow"}},
			},
		}))
		if err := accProbeAbsent(t.Context(), c, flowProbe, flows, "zzprobeAccFlow", 0); err == nil {
			t.Fatal("a record on page 2 was reported as destroyed")
		}
	})

	t.Run("a DELETED document tombstone counts as gone", func(t *testing.T) {
		const docs = "/sdk/knowledge-bases/kb-1/documents"
		c := newTestClient(t, accFakeListHandler(map[string][][]map[string]any{
			docs: {{{"documentId": "zzprobe-acc-doc.txt", "uploadStatus": "DELETED"}}},
		}))
		if err := accProbeAbsent(t.Context(), c, accProbes["acxd_knowledge_base_document"], docs, "zzprobe-acc-doc.txt", 0); err != nil {
			t.Fatalf("the tombstone the service deliberately keeps was read as a leaked document: %v", err)
		}
	})
}

func TestDestroyProbeItemHasID(t *testing.T) {
	item := map[string]any{"name": "zzprobeAccGuardrail", "trigger": "output"}
	// The guardrail id is read from guardrailId/id/name in that order on create, so a state
	// id that came from `name` must still be found in a listing that carries only `name`.
	if !accItemHasID(item, accProbes["acxd_guardrail"].idKeys, "zzprobeAccGuardrail") {
		t.Error("an identifier present under a later candidate key was missed: that is a false pass")
	}
	if accItemHasID(item, accProbes["acxd_guardrail"].idKeys, "somethingElse") {
		t.Error("matched a record that is not ours")
	}
	if accItemHasID(map[string]any{"id": 42.0}, []string{"id"}, "42") {
		t.Error("a non-string field must not match")
	}
}

// TestSweepNameMatchesOnlyFixtures is the guard on the one thing keeping a sweep away from
// other testers' work in this SHARED workspace.
func TestSweepNameMatchesOnlyFixtures(t *testing.T) {
	sweep := []string{"zzprobeAccFlow", "ZZProbeAccTag", "zzprobe-acc-doc.txt"}
	keep := []string{
		"example-insurance",     // the live agent
		"exampleMainMenu",       // one of its flows
		"myzzprobeFlow",         // prefix must anchor: matching mid-string would sweep this
		"zzprob",                // near miss
		" zzprobeAccFlow",       // leading space ⇒ not our name
		"customer-zzprobe-test", // someone else's, coincidentally containing the word
	}
	for _, n := range sweep {
		if !accSweepNameRe.MatchString(n) {
			t.Errorf("%q is a suite fixture and would be left behind", n)
		}
	}
	for _, n := range keep {
		if accSweepNameRe.MatchString(n) {
			t.Errorf("%q is NOT a suite fixture and would be DELETED from a shared workspace", n)
		}
	}
}

// TestDestroyProbesCoverEveryResourceType keeps the table honest as resources are added: a type
// with no entry cannot be destroy-checked, and the acceptance test for it would fail with
// "no accProbes entry" only once someone ran the live suite.
func TestDestroyProbesCoverEveryResourceType(t *testing.T) {
	p := New("test")()
	for _, f := range p.Resources(t.Context()) {
		var md resource.MetadataResponse
		f().Metadata(t.Context(), resource.MetadataRequest{ProviderTypeName: "acxd"}, &md)
		probe, ok := accProbes[md.TypeName]
		if !ok {
			t.Errorf("%s has no accProbes entry (acc_destroy_test.go), so nothing verifies its destroy", md.TypeName)
			continue
		}
		if probe.undeletable != "" {
			continue // asserted-unverifiable on purpose, with the reason recorded
		}
		if probe.list == "" || len(probe.idKeys) == 0 {
			t.Errorf("%s probe needs both a list path and idKeys", md.TypeName)
		}
		if strings.Contains(probe.list, "%s") != (probe.parentAttr != "") {
			t.Errorf("%s probe: list %q and parentAttr %q disagree about being a sub-collection",
				md.TypeName, probe.list, probe.parentAttr)
		}
	}
}

// accTestState builds the pre-destroy state shape CheckDestroy is handed. Data sources land
// in the same map as managed resources, keyed "data.<type>.<name>", which is the distinction
// the check has to honour.
func accTestState(resources map[string]*terraform.ResourceState) *terraform.State {
	return &terraform.State{
		Modules: []*terraform.ModuleState{{Path: []string{"root"}, Resources: resources}},
	}
}

func accStateResource(typeName, id string, attrs map[string]string) *terraform.ResourceState {
	if attrs == nil {
		attrs = map[string]string{}
	}
	attrs["id"] = id
	return &terraform.ResourceState{
		Type:    typeName,
		Primary: &terraform.InstanceState{ID: id, Attributes: attrs},
	}
}

func TestCheckDestroyedVerdicts(t *testing.T) {
	// The fake service still lists both a fixture flow and the live agent's flow, so every
	// subtest below distinguishes "reported" from "ignored" against a listing that really
	// does contain the record.
	srv := httptest.NewServer(accFakeListHandler(map[string][][]map[string]any{
		"/sdk/flows": {{
			{"flowId": "zzprobeAccFlow"},
			{"flowId": "exampleMainMenu"},
		}},
	}))
	t.Cleanup(srv.Close)

	// accClientForStage reads these exactly as provider.Configure does, and ACXD_SDK_URL wins
	// over the stage — so this drives the same code path the live suite uses.
	t.Setenv("ACXD_SDK_API_TOKEN", "test-token")
	t.Setenv("ACXD_WORKSPACE_ID", "test-workspace")
	t.Setenv("ACXD_SDK_URL", srv.URL)

	restore := accDestroyWait
	accDestroyWait = 0 // a surviving record is a verdict here, not something to wait out
	t.Cleanup(func() { accDestroyWait = restore })

	t.Run("a leaked resource fails the test", func(t *testing.T) {
		err := testAccCheckDestroyed(t)(accTestState(map[string]*terraform.ResourceState{
			"acxd_flow.test": accStateResource("acxd_flow", "zzprobeAccFlow",
				map[string]string{"flow_id": "zzprobeAccFlow"}),
		}))
		if err == nil || !strings.Contains(err.Error(), "zzprobeAccFlow") {
			t.Fatalf("err = %v, want a failure naming the leaked flow", err)
		}
	})

	t.Run("a destroyed resource passes", func(t *testing.T) {
		err := testAccCheckDestroyed(t)(accTestState(map[string]*terraform.ResourceState{
			"acxd_flow.test": accStateResource("acxd_flow", "zzprobeGoneFlow",
				map[string]string{"flow_id": "zzprobeGoneFlow"}),
		}))
		if err != nil {
			t.Fatalf("unexpected failure: %v", err)
		}
	})

	t.Run("a data source is never probed", func(t *testing.T) {
		// The data-source tests read the LIVE example-insurance agent, which is still there
		// afterwards by design. Probing it would fail every one of those tests.
		err := testAccCheckDestroyed(t)(accTestState(map[string]*terraform.ResourceState{
			"data.acxd_flow.live": accStateResource("acxd_flow", "exampleMainMenu",
				map[string]string{"flow_id": "exampleMainMenu"}),
		}))
		if err != nil {
			t.Fatalf("a data source read was treated as a resource to destroy: %v", err)
		}
	})

	t.Run("a build is reported rather than failed", func(t *testing.T) {
		// There is no DeleteApplicationBuild operation, so the server record necessarily
		// outlives the destroy. That has to be a logged fact, not a red test.
		err := testAccCheckDestroyed(t)(accTestState(map[string]*terraform.ResourceState{
			"acxd_application_build.v": accStateResource("acxd_application_build", "build-1",
				map[string]string{"application_id": "app-1", "build_id": "build-1"}),
		}))
		if err != nil {
			t.Fatalf("unexpected failure: %v", err)
		}
	})

	t.Run("an undescribed resource type is a hard failure", func(t *testing.T) {
		err := testAccCheckDestroyed(t)(accTestState(map[string]*terraform.ResourceState{
			"acxd_future_thing.x": accStateResource("acxd_future_thing", "zzprobeThing", nil),
		}))
		if err == nil || !strings.Contains(err.Error(), "accProbes") {
			t.Fatalf("err = %v, want a demand for an accProbes entry: silently skipping a type "+
				"reintroduces the gap this file closes", err)
		}
	})

	t.Run("a sub-collection with no parent id is skipped", func(t *testing.T) {
		// A create that failed before the parent existed leaves nothing addressable, and
		// fmt.Sprintf would otherwise build "/sdk/knowledge-bases//documents".
		err := testAccCheckDestroyed(t)(accTestState(map[string]*terraform.ResourceState{
			"acxd_knowledge_base_document.d": accStateResource("acxd_knowledge_base_document", "",
				map[string]string{"document_id": "zzprobe-acc-doc.txt"}),
		}))
		if err != nil {
			t.Fatalf("unexpected failure: %v", err)
		}
	})
}

// TestDestroyProbeWaitsAreBounded guards the two waits: the async one has to be long enough for a
// knowledge base's deletion to land (observed at seconds, allowed minutes by
// resource_knowledge_base.go), and neither may be so long that a single leaked resource
// stalls the suite.
func TestDestroyProbeWaitsAreBounded(t *testing.T) {
	if accDestroyAsyncWait <= accDestroyWait {
		t.Error("the async wait must exceed the synchronous one; knowledge bases delete asynchronously")
	}
	if accDestroyAsyncWait > 5*time.Minute || accDestroyPoll > accDestroyWait {
		t.Error("waits are out of proportion: a destroy check must not dominate the suite runtime")
	}
}
