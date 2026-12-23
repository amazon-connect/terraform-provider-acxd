// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// End-to-end locks on acxd_flow's two live-verified defects, driven by the real Terraform CLI.
//
// The unit tests prove what the provider sends. What they cannot prove is what Terraform core does
// with it: that a replacement is planned as a second, null-prior PlanResourceChange, that core drops
// a replace path whose final planned value equals the prior one, what state looks like after a
// `create_before_destroy` create fails, that core passes `create_before_destroy` on to a resource's
// dependencies, that a `replace_triggered_by` replacement never shows the provider a change, and that
// core accepts a planned list equal to the prior one in place of a reordered configuration. So these run the provider under terraform-plugin-testing
// against an in-process fake of the flow API (loopback only, no live service, no credentials), the
// pattern write_only_e2e_test.go set. They need a `terraform` binary and skip without one, which is
// the case in CI's unit-test job. Pinned on Terraform 1.15.6; the core behaviors they rely on are
// not documented guarantees.

// fakeFlows is an in-memory /sdk/flows that behaves like the live one where it matters here: a POST
// for a held id is a 409, GET omits aiDescription when it is unset, and a PATCH carrying an
// aiDescription of "" or null is acknowledged and ignored.
type fakeFlows struct {
	mu      sync.Mutex
	flows   map[string]map[string]any
	log     []string
	patches []map[string]any
}

func newFakeFlows() *fakeFlows { return &fakeFlows{flows: map[string]map[string]any{}} }

func (f *fakeFlows) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, r.Method+" "+r.URL.Path)
	if r.URL.Path == "/sdk/flows" && r.Method == http.MethodPost {
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		id, _ := body["flowId"].(string)
		if _, held := f.flows[id]; held {
			writeJSON(w, http.StatusConflict, map[string]any{"__type": "ConflictException", "message": "Flow already exists"})
			return
		}
		if v, ok := body["aiDescription"]; ok && (v == nil || v == "") {
			delete(body, "aiDescription")
		}
		f.flows[id] = body
		writeJSON(w, http.StatusOK, f.record(id))
		return
	}
	id, ok := strings.CutPrefix(r.URL.Path, "/sdk/flows/")
	if !ok {
		http.Error(w, `{"message":"Missing Authentication Token"}`, http.StatusForbidden)
		return
	}
	stored, held := f.flows[id]
	if !held {
		writeJSON(w, http.StatusNotFound, map[string]any{"message": "Flow not found"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, f.record(id))
	case http.MethodPatch:
		var patch map[string]any
		_ = json.Unmarshal(raw, &patch)
		f.patches = append(f.patches, patch)
		for k, v := range patch {
			if k == "aiDescription" && (v == nil || v == "") {
				continue // acknowledged and ignored, as live
			}
			stored[k] = v
		}
		writeJSON(w, http.StatusOK, f.record(id))
	case http.MethodDelete:
		delete(f.flows, id)
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, `{"message":"Missing Authentication Token"}`, http.StatusForbidden)
	}
}

// record is the GET shape: a copy carrying flowId, without aiDescription when it is unset.
func (f *fakeFlows) record(id string) map[string]any {
	b, _ := json.Marshal(f.flows[id])
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	out["flowId"] = id
	if v, ok := out["aiDescription"]; ok && (v == nil || v == "") {
		delete(out, "aiDescription")
	}
	return out
}

func (f *fakeFlows) seed(id string, rec map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.flows[id] = rec
}

func (f *fakeFlows) stored(id string) (map[string]any, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.flows[id]; !ok {
		return nil, false
	}
	return f.record(id), true
}

func (f *fakeFlows) count(req string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.log {
		if r == req {
			n++
		}
	}
	return n
}

func (f *fakeFlows) lastPatch() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.patches) == 0 {
		return nil
	}
	return f.patches[len(f.patches)-1]
}

// shortenFlowRecheck makes the held-id re-read instant, so a refused create does not wait 2 s.
func shortenFlowRecheck(t *testing.T) {
	t.Helper()
	prev := flowRecheckDelay
	flowRecheckDelay = time.Millisecond
	t.Cleanup(func() { flowRecheckDelay = prev })
}

const (
	e2eStartNode  = "1b9d1f2e-3a4b-4c5d-8e9f-0a1b2c3d4e5f"
	e2eSecondNode = "2c8e2f3a-4b5c-4d6e-9f0a-1b2c3d4e5f6a"
)

// e2eNodes is the original graph, a lone start node; e2eNodesEdited adds a second node, which is a
// nodes_json change and so a replacement.
var (
	e2eNodes = fmt.Sprintf(`jsonencode({
    %q = { nodeId = %q, type = "start", childNodes = [{ conditions = [] }] }
  })`, e2eStartNode, e2eStartNode)
	e2eNodesEdited = fmt.Sprintf(`jsonencode({
    %q = { nodeId = %q, type = "start", childNodes = [{ nodeId = %q, conditions = [] }] }
    %q = { nodeId = %q, type = "basic", childNodes = [{ conditions = [] }] }
  })`, e2eStartNode, e2eStartNode, e2eSecondNode, e2eSecondNode, e2eSecondNode)
)

func flowE2EConfig(url, flowID, nodes, extra string) string {
	return woProviderBlock(url) + fmt.Sprintf(`
resource "acxd_flow" "t" {
  flow_id    = %q
  nodes_json = %s
%s
}`, flowID, nodes, extra)
}

func storedNodeIDs(f *fakeFlows, id string) []string {
	rec, ok := f.stored(id)
	if !ok {
		return nil
	}
	nodes, _ := rec["nodes"].(map[string]any)
	out := make([]string, 0, len(nodes))
	for k := range nodes {
		out = append(out, k)
	}
	return out
}

// The live data-loss case. Under create_before_destroy the replacement's create needs the id
// the old flow still holds; it used to get a 409, and the cleanup then deleted the old flow.
func TestFlowCreateBeforeDestroy_EndToEnd(t *testing.T) {
	requireTerraformBinary(t)
	shortenFlowRecheck(t)
	fake := newFakeFlows()
	srv := httptest.NewServer(fake)
	defer srv.Close()
	original := flowE2EConfig(srv.URL, flowCreateTestID, e2eNodes, "")
	edited := flowE2EConfig(srv.URL, flowCreateTestID, e2eNodesEdited, `
  lifecycle {
    create_before_destroy = true
  }`)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: original},
			{
				Config:      edited,
				ExpectError: regexp.MustCompile(`(?s)Flow\s+"zzprobeFlow"\s+already\s+exists`),
			},
			// Terraform 1.15.6 restores the old object as current when the create half of a
			// create_before_destroy replacement fails, so the original configuration plans no
			// changes here and the Check sees the flow exactly as step 1 left it. Had the old object
			// stayed deposed, this step would plan its deletion: ExpectEmptyPlan pins the core
			// behavior, and the DELETE assertion below pins the provider side whatever core does.
			{
				Config: original,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
				Check: func(*terraform.State) error {
					if ids := storedNodeIDs(fake, flowCreateTestID); !reflect.DeepEqual(ids, []string{e2eStartNode}) {
						return fmt.Errorf("the original flow did not survive: stored nodes %v", ids)
					}
					if n := fake.count("POST /sdk/flows"); n != 1 {
						return fmt.Errorf("%d POSTs, want only step 1's", n)
					}
					if n := fake.count("DELETE /sdk/flows/" + flowCreateTestID); n != 0 {
						return fmt.Errorf("%d DELETEs of the flow being replaced", n)
					}
					return nil
				},
			},
		},
	})
}

// The second live case. A configuration declaring a flow_id the console (or another
// configuration) holds is refused without a POST, and the flow is left exactly as it was.
func TestFlowIDCollision_EndToEnd(t *testing.T) {
	requireTerraformBinary(t)
	shortenFlowRecheck(t)
	fake := newFakeFlows()
	srv := httptest.NewServer(fake)
	defer srv.Close()
	seed := map[string]any{
		"flowId":           "zzprobeConsole",
		"description":      "Built in the console",
		"aiDescription":    "Routes balance questions",
		"untrained":        false,
		"mainLanguageCode": "en-US",
		"languageCodes":    []any{"en-US", "fr-CA"},
		"slotTypes":        []any{},
		"nodes":            map[string]any{e2eStartNode: map[string]any{"type": "start"}},
	}
	fake.seed("zzprobeConsole", seed)
	want := fake.record("zzprobeConsole")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:      flowE2EConfig(srv.URL, "zzprobeConsole", e2eNodes, ""),
			ExpectError: regexp.MustCompile(`(?s)already\s+exists`),
		}},
	})

	if got, _ := fake.stored("zzprobeConsole"); !reflect.DeepEqual(got, want) {
		t.Errorf("the console's flow changed:\n got %#v\nwant %#v", got, want)
	}
	if n := fake.count("POST /sdk/flows"); n != 0 {
		t.Errorf("%d POSTs into a held id", n)
	}
	if n := fake.count("DELETE /sdk/flows/zzprobeConsole"); n != 0 {
		t.Errorf("%d DELETEs of the console's flow", n)
	}
}

// The second defect. A replacement creates from configuration alone, so a configuration that
// stops declaring the AI description and the languages must be refused before anything is deleted,
// and one that declares them must carry both into the new flow.
func TestFlowReplaceGuard_EndToEnd(t *testing.T) {
	requireTerraformBinary(t)
	shortenFlowRecheck(t)
	fake := newFakeFlows()
	srv := httptest.NewServer(fake)
	defer srv.Close()
	declared := `
  ai_description = "Routes balance questions"
  language_codes = ["en-US", "fr-CA"]`

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: flowE2EConfig(srv.URL, flowCreateTestID, e2eNodes, declared)},
			// Omitting both leaves them alone: no diff.
			{Config: flowE2EConfig(srv.URL, flowCreateTestID, e2eNodes, ""), PlanOnly: true},
			// Omitting both while replacing would drop both: refused at plan time.
			{
				Config:      flowE2EConfig(srv.URL, flowCreateTestID, e2eNodesEdited, ""),
				ExpectError: regexp.MustCompile(`(?s)Replacing\s+flow\s+"zzprobeFlow"\s+would\s+reset`),
			},
			// Declaring both carries them over.
			{
				Config: flowE2EConfig(srv.URL, flowCreateTestID, e2eNodesEdited, declared),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("acxd_flow.t", plancheck.ResourceActionDestroyBeforeCreate),
				}},
				Check: func(*terraform.State) error {
					rec, ok := fake.stored(flowCreateTestID)
					if !ok {
						return fmt.Errorf("no flow after the replacement")
					}
					if rec["aiDescription"] != "Routes balance questions" {
						return fmt.Errorf("aiDescription = %#v after the replacement", rec["aiDescription"])
					}
					if !reflect.DeepEqual(rec["languageCodes"], []any{"en-US", "fr-CA"}) {
						return fmt.Errorf("languageCodes = %#v after the replacement", rec["languageCodes"])
					}
					if ids := storedNodeIDs(fake, flowCreateTestID); len(ids) != 2 {
						return fmt.Errorf("stored nodes %v, want the edited graph", ids)
					}
					return nil
				},
			},
			// Import fills both, so an adopted flow starts with the values the guard judges.
			{
				Config:                  flowE2EConfig(srv.URL, flowCreateTestID, e2eNodesEdited, declared),
				ResourceName:            "acxd_flow.t",
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"nodes_json"},
			},
		},
	})
}

// In-place edits stay in place. A slot that omits `sensitive` used to make a description edit
// replace the flow, and an omitted `untrained` planned "(known after apply)" and was written back as
// the default.
func TestFlowInPlaceEditsStayInPlace_EndToEnd(t *testing.T) {
	requireTerraformBinary(t)
	shortenFlowRecheck(t)
	fake := newFakeFlows()
	srv := httptest.NewServer(fake)
	defer srv.Close()
	slots := `
  slot_types = [{ name = "customerId", type = "NLX.AlphaNumeric" }]`

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: flowE2EConfig(srv.URL, flowCreateTestID, e2eNodes, `
  description    = "before"
  language_codes = ["en-US", "fr-CA"]`+slots)},
			{
				Config: flowE2EConfig(srv.URL, flowCreateTestID, e2eNodes, `
  description    = "after"
  language_codes = ["en-US", "fr-CA"]`+slots),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("acxd_flow.t", plancheck.ResourceActionUpdate),
					plancheck.ExpectKnownValue("acxd_flow.t", tfjsonpath.New("ai_description"), knownvalue.Null()),
					plancheck.ExpectKnownValue("acxd_flow.t", tfjsonpath.New("untrained"), knownvalue.Bool(true)),
				}},
				Check: func(*terraform.State) error {
					if got := fake.lastPatch(); !reflect.DeepEqual(got, map[string]any{"description": "after"}) {
						return fmt.Errorf("last PATCH = %#v, want only the description", got)
					}
					return nil
				},
			},
			{
				Config: flowE2EConfig(srv.URL, flowCreateTestID, e2eNodes, `
  description        = "after"
  main_language_code = "en-GB"`+slots),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("acxd_flow.t", plancheck.ResourceActionUpdate),
					plancheck.ExpectKnownValue("acxd_flow.t", tfjsonpath.New("language_codes"),
						knownvalue.ListExact([]knownvalue.Check{knownvalue.StringExact("en-GB"), knownvalue.StringExact("fr-CA")})),
				}},
				Check: func(*terraform.State) error {
					got := fake.lastPatch()
					want := map[string]any{"mainLanguageCode": "en-GB", "languageCodes": []any{"en-GB", "fr-CA"}}
					if !reflect.DeepEqual(got, want) {
						return fmt.Errorf("last PATCH = %#v, want %#v", got, want)
					}
					return nil
				},
			},
			// The two new attributes change in place too, through a real CLI plan and not only the
			// resource-level ModifyPlan the unit tests call. That is the lock on their attribute
			// modifiers: a conditional replace modifier on either would plan a replacement here.
			{
				Config: flowE2EConfig(srv.URL, flowCreateTestID, e2eNodes, `
  description        = "after"
  main_language_code = "en-GB"
  ai_description     = "Routes balance questions"
  language_codes     = ["en-GB", "fr-CA", "en-US"]`+slots),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("acxd_flow.t", plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					got := fake.lastPatch()
					want := map[string]any{
						"aiDescription": "Routes balance questions", "mainLanguageCode": "en-GB",
						"languageCodes": []any{"en-GB", "fr-CA", "en-US"},
					}
					if !reflect.DeepEqual(got, want) {
						return fmt.Errorf("last PATCH = %#v, want %#v", got, want)
					}
					return nil
				},
			},
			{
				Config: flowE2EConfig(srv.URL, flowCreateTestID, e2eNodes, `
  description        = "after"
  main_language_code = "en-GB"
  ai_description     = "Routes account questions"
  language_codes     = ["en-GB", "fr-CA", "en-US"]`+slots),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("acxd_flow.t", plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					if got := fake.lastPatch(); !reflect.DeepEqual(got, map[string]any{"aiDescription": "Routes account questions"}) {
						return fmt.Errorf("last PATCH = %#v, want only the AI description", got)
					}
					if n := fake.count("POST /sdk/flows"); n != 1 {
						return fmt.Errorf("%d POSTs: an in-place edit re-created the flow", n)
					}
					return nil
				},
			},
		},
	})
}

// A flow does not have to set create_before_destroy to be replaced under it. Terraform applies the
// setting to every resource that a resource setting it depends on, so this flow, with no lifecycle
// block, is refused like the one in TestFlowCreateBeforeDestroy_EndToEnd, and the message has to name
// the resource that depends on it rather than send the user to a setting this one does not have.
func TestFlowInheritedCreateBeforeDestroy_EndToEnd(t *testing.T) {
	requireTerraformBinary(t)
	shortenFlowRecheck(t)
	fake := newFakeFlows()
	srv := httptest.NewServer(fake)
	defer srv.Close()
	config := func(nodes, depLifecycle string) string {
		return flowE2EConfig(srv.URL, flowCreateTestID, nodes, "") + fmt.Sprintf(`

resource "acxd_flow" "dep" {
  flow_id     = "zzprobeDependent"
  nodes_json  = %s
  description = acxd_flow.t.id
%s
}`, e2eNodes, depLifecycle)
	}
	inherits := `
  lifecycle {
    create_before_destroy = true
  }`

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: config(e2eNodes, inherits)},
			{
				Config:      config(e2eNodesEdited, inherits),
				ExpectError: regexp.MustCompile(`(?s)Flow\s+"zzprobeFlow"\s+already\s+exists.*setting\s+need\s+not\s+be\s+on\s+this\s+resource`),
			},
			// The remedy the message gives: remove the setting from the dependent, and the same edit
			// destroys first. Destroy-first also proves the refused step left the old flow in place,
			// because a missing flow would plan a create instead.
			{
				Config: config(e2eNodesEdited, ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("acxd_flow.t", plancheck.ResourceActionDestroyBeforeCreate),
				}},
				Check: func(*terraform.State) error {
					if n := fake.count("DELETE /sdk/flows/" + flowCreateTestID); n != 1 {
						return fmt.Errorf("%d DELETEs of the flow, want only this step's destroy", n)
					}
					if ids := storedNodeIDs(fake, flowCreateTestID); len(ids) != 2 {
						return fmt.Errorf("stored nodes %v, want the edited graph", ids)
					}
					return nil
				},
			},
		},
	})
}

// replace_triggered_by forces a replacement the provider cannot see: the prior-state plan has no
// change in it, so the guard finds no reason to run, and core then plans the create half from
// configuration alone. The documentation says so and tells such a flow to declare its values. This
// pins both halves: declared values survive every trigger, and a silent configuration loses them
// with no diagnostic, which is the limit the documentation states. If the second half ever starts
// failing, core has begun to tell providers about forced replacements, and the documentation and the
// guard should be revisited.
func TestFlowReplaceTriggeredBy_EndToEnd(t *testing.T) {
	requireTerraformBinary(t)
	shortenFlowRecheck(t)
	fake := newFakeFlows()
	srv := httptest.NewServer(fake)
	defer srv.Close()
	config := func(extra, trigger string) string {
		return flowE2EConfig(srv.URL, flowCreateTestID, e2eNodes, extra+`
  lifecycle {
    replace_triggered_by = [terraform_data.trigger]
  }`) + fmt.Sprintf(`

resource "terraform_data" "trigger" {
  input = %q
}`, trigger)
	}
	declared := `
  ai_description = "Routes balance questions"
  language_codes = ["en-US", "fr-CA"]`

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: config(declared, "one")},
			{
				Config: config(declared, "two"),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("acxd_flow.t", plancheck.ResourceActionDestroyBeforeCreate),
				}},
				Check: func(*terraform.State) error {
					rec, _ := fake.stored(flowCreateTestID)
					if rec["aiDescription"] != "Routes balance questions" ||
						!reflect.DeepEqual(rec["languageCodes"], []any{"en-US", "fr-CA"}) {
						return fmt.Errorf("a declared flow lost its values to the trigger: %#v", rec)
					}
					return nil
				},
			},
			{
				Config: config("", "three"),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("acxd_flow.t", plancheck.ResourceActionDestroyBeforeCreate),
					plancheck.ExpectKnownValue("acxd_flow.t", tfjsonpath.New("ai_description"), knownvalue.Null()),
					plancheck.ExpectKnownValue("acxd_flow.t", tfjsonpath.New("language_codes"),
						knownvalue.ListExact([]knownvalue.Check{knownvalue.StringExact("en-US")})),
				}},
				Check: func(*terraform.State) error {
					rec, _ := fake.stored(flowCreateTestID)
					if _, ok := rec["aiDescription"]; ok || !reflect.DeepEqual(rec["languageCodes"], []any{"en-US"}) {
						return fmt.Errorf("the documented limit no longer holds: %#v", rec)
					}
					return nil
				},
			},
		},
	})
}

// An import whose configuration lists the flow's languages in another order than the service plans
// nothing and sends nothing. Import adopts the service's order, and the plan used to treat the
// configured order as a change, so the first plan after an import was an update and the apply sent
// a PATCH only to reorder the list.
func TestFlowImportLanguageOrder_EndToEnd(t *testing.T) {
	requireTerraformBinary(t)
	shortenFlowRecheck(t)
	fake := newFakeFlows()
	srv := httptest.NewServer(fake)
	defer srv.Close()
	// The nodes are exactly what e2eNodes encodes, so nodes_json compares equal after the import
	// and the only difference left is the order of the languages.
	fake.seed("zzprobeConsole", map[string]any{
		"untrained":        false,
		"mainLanguageCode": "en-US",
		"languageCodes":    []any{"fr-CA", "en-US"},
		"slotTypes":        []any{},
		"nodes": map[string]any{e2eStartNode: map[string]any{
			"nodeId": e2eStartNode, "type": "start", "childNodes": []any{map[string]any{"conditions": []any{}}},
		}},
	})
	config := flowE2EConfig(srv.URL, "zzprobeConsole", e2eNodes, `
  language_codes = ["en-US", "fr-CA"]`) + `

import {
  to = acxd_flow.t
  id = "zzprobeConsole"
}`

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: config,
			ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction("acxd_flow.t", plancheck.ResourceActionNoop),
			}},
			Check: func(*terraform.State) error {
				if n := fake.count("PATCH /sdk/flows/zzprobeConsole"); n != 0 {
					return fmt.Errorf("%d PATCHes for a reorder alone", n)
				}
				return nil
			},
		}},
	})
}

// A slot's AI description is sent on create, survives an unrelated in-place edit when the
// configuration omits it, and cannot be lost by a silent replacement.
func TestFlowSlotAIDescription_EndToEnd(t *testing.T) {
	requireTerraformBinary(t)
	shortenFlowRecheck(t)
	fake := newFakeFlows()
	srv := httptest.NewServer(fake)
	defer srv.Close()
	declared := `
  slot_types = [{ name = "customerId", type = "NLX.AlphaNumeric", ai_description = "The customer ID." }]`
	omitted := `
  slot_types = [{ name = "customerId", type = "NLX.AlphaNumeric" }]`
	storedDescription := func(want string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			rec, ok := fake.stored(flowCreateTestID)
			if !ok {
				return fmt.Errorf("no flow")
			}
			slot := rec["slotTypes"].([]any)[0].(map[string]any)
			if slot["aiDescription"] != want {
				return fmt.Errorf("slot aiDescription = %#v, want %q", slot["aiDescription"], want)
			}
			return nil
		}
	}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: flowE2EConfig(srv.URL, flowCreateTestID, e2eNodes, declared), Check: storedDescription("The customer ID.")},
			{Config: flowE2EConfig(srv.URL, flowCreateTestID, e2eNodes, omitted), PlanOnly: true},
			{
				Config: flowE2EConfig(srv.URL, flowCreateTestID, e2eNodes, `
  description = "after"`+omitted),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("acxd_flow.t", plancheck.ResourceActionUpdate),
				}},
			},
			{
				Config:      flowE2EConfig(srv.URL, flowCreateTestID, e2eNodesEdited, omitted),
				ExpectError: regexp.MustCompile(`(?s)Replacing\s+flow\s+"zzprobeFlow"\s+would\s+reset.*ai_description.*on\s+the\s+.slot_types.\s+entries\s+named\s+"customerId"\s+to\s+create\s+those\s+slots\s+without\s+one`),
			},
			{Config: flowE2EConfig(srv.URL, flowCreateTestID, e2eNodesEdited, declared), Check: storedDescription("The customer ID.")},
		},
	})
}

// Omitted descriptions follow the slot's name, not its position in the list.
func TestFlowSlotAIDescriptionFollowsName(t *testing.T) {
	slots := []slotTypeModel{
		{Name: types.StringValue("firstName"), AIDescription: types.StringValue("first")},
		{Name: types.StringValue("lastName"), AIDescription: types.StringValue("last")},
	}
	if got := slotAIDescription(slots, "lastName").ValueString(); got != "last" {
		t.Errorf("lastName = %q", got)
	}
	if !slotAIDescription(slots, "other").IsNull() {
		t.Error("an unknown slot name must give null")
	}
	if got := refreshSlotAIDescription(types.StringValue(""), nil); !got.Equal(types.StringValue("")) {
		t.Errorf("a configured empty description must be kept, got %v", got)
	}
}
