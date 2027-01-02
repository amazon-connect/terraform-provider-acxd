// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// Locks on the rule that a failed acxd_flow create never deletes a flow it did not create.
//
// The defect, verified live: the cleanup a failed create runs (DELETE /sdk/flows/{flow_id}) used to
// run after EVERY failure, a 409 ConflictException included. A 409 means a flow already holds the
// id, so a replacement under `create_before_destroy` deleted the flow it was replacing, and a second
// configuration declaring a managed flow_id deleted that flow. These tests script the service's
// answers request by request and assert the exact requests the provider made, because the property
// under test is a request that must never be sent.
//
// None of them calls t.Parallel(): createRateMu is global, and so are the waits they shorten.

const (
	flowCreateTestID    = "zzprobeFlow"
	flowCreateTestNodes = `{"1b9d1f2e-3a4b-4c5d-8e9f-0a1b2c3d4e5f":{"nodeId":"1b9d1f2e-3a4b-4c5d-8e9f-0a1b2c3d4e5f","type":"start","childNodes":[{"conditions":[]}]}}`
	rateLimitBody       = `{"message":"exceeded the limit of conversationTrees items"}`
	concurrentBody      = `{"__type":"ConflictException","message":"The item was modified concurrently; please retry."}`
	flowExistsBody      = `{"__type":"ConflictException","message":"Flow already exists"}`
	flowItemPath        = "/sdk/flows/" + flowCreateTestID
)

// flowStep is one scripted answer. A hijack step closes the connection without a response, which
// is how a POST that may have landed looks from the client.
type flowStep struct {
	method, path string
	status       int
	body         string
	hijack       bool
	retryAfter   string // the Retry-After header, when set
}

func getStep(status int, body string) flowStep {
	return flowStep{method: http.MethodGet, path: flowItemPath, status: status, body: body}
}
func postStep(status int, body string) flowStep {
	return flowStep{method: http.MethodPost, path: "/sdk/flows", status: status, body: body}
}
func deleteStep(status int) flowStep {
	return flowStep{method: http.MethodDelete, path: flowItemPath, status: status}
}

// scriptedFlows answers requests in a fixed order and records each as "METHOD path". Any request
// the script does not expect fails the test and gets a 418, which the client does not retry.
// leftoverStep is the read after a failed POST finding a partial flow that holds the nodes that POST
// sent, the only leftover the cleanup deletes.
func leftoverStep() flowStep {
	return getStep(200, `{"flowId":"zzprobeFlow","nodes":`+flowCreateTestNodes+`}`)
}

type scriptedFlows struct {
	t     *testing.T
	mu    sync.Mutex
	steps []flowStep
	next  int
	log   []string
}

func (s *scriptedFlows) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.ReadAll(r.Body)
	s.mu.Lock()
	s.log = append(s.log, r.Method+" "+r.URL.Path)
	var st flowStep
	ok := s.next < len(s.steps)
	if ok {
		st = s.steps[s.next]
		s.next++
	}
	s.mu.Unlock()
	if !ok {
		s.t.Errorf("unexpected request %s %s: the script is exhausted", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
		return
	}
	if st.method != r.Method || st.path != r.URL.Path {
		s.t.Errorf("request %s %s, but the script expected %s %s", r.Method, r.URL.Path, st.method, st.path)
		w.WriteHeader(http.StatusTeapot)
		return
	}
	if st.hijack {
		hj, ok := w.(http.Hijacker)
		if !ok {
			s.t.Fatal("the test server cannot hijack a connection")
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			s.t.Errorf("hijack: %v", err)
			return
		}
		_ = conn.Close()
		return
	}
	w.Header().Set("content-type", "application/json")
	if st.retryAfter != "" {
		w.Header().Set("Retry-After", st.retryAfter)
	}
	w.WriteHeader(st.status)
	if st.body != "" {
		_, _ = w.Write([]byte(st.body))
	}
}

func (s *scriptedFlows) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.log...)
}

func scriptedFlowServer(t *testing.T, steps ...flowStep) (*client.Client, *scriptedFlows) {
	t.Helper()
	s := &scriptedFlows{t: t, steps: steps}
	return newTestClient(t, s), s
}

// flowCreateRequest is a Create request for zzprobeFlow in test-workspace, with set overriding or
// adding plan values.
func flowCreateRequest(t *testing.T, set map[string]tftypes.Value) (resource.CreateRequest, *resource.CreateResponse) {
	t.Helper()
	s := schemaOf(t, NewFlowResource())
	vals := map[string]tftypes.Value{
		"flow_id":      tfString(flowCreateTestID),
		"workspace_id": tfString("test-workspace"),
		"nodes_json":   tfString(flowCreateTestNodes),
	}
	for k, v := range set {
		vals[k] = v
	}
	req := resource.CreateRequest{Plan: tfsdk.Plan{Schema: s, Raw: objectOf(t, s, vals)}}
	resp := &resource.CreateResponse{State: tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(t.Context()), nil)}}
	return req, resp
}

// runFlowCreate runs the real Create through tfsdk.
func runFlowCreate(t *testing.T, c *client.Client) *resource.CreateResponse {
	t.Helper()
	return runFlowCreateWith(t, c, nil)
}

func runFlowCreateWith(t *testing.T, c *client.Client, set map[string]tftypes.Value) *resource.CreateResponse {
	t.Helper()
	req, resp := flowCreateRequest(t, set)
	(&flowResource{c: c}).Create(t.Context(), req, resp)
	return resp
}

// recordCreateWaits replaces serializedCreate's sleep for one test with one that returns at once and
// records what it was asked to wait.
func recordCreateWaits(t *testing.T) *[]time.Duration {
	t.Helper()
	var waits []time.Duration
	prev := createWait
	createWait = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	t.Cleanup(func() { createWait = prev })
	return &waits
}

// shortenCreateWaits makes the retry backoff and the held-id re-read instant for one test.
func shortenCreateWaits(t *testing.T) {
	t.Helper()
	backoff, recheck := createRateBackoff, flowRecheckDelay
	createRateBackoff, flowRecheckDelay = time.Millisecond, time.Millisecond
	t.Cleanup(func() { createRateBackoff, flowRecheckDelay = backoff, recheck })
}

func wantRequests(t *testing.T, s *scriptedFlows, want ...string) {
	t.Helper()
	got := s.requests()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("requests:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func countRequests(s *scriptedFlows, req string) int {
	n := 0
	for _, r := range s.requests() {
		if r == req {
			n++
		}
	}
	return n
}

// onlyError returns the single error diagnostic, failing the test when there is not exactly one.
func onlyError(t *testing.T, d diag.Diagnostics) diag.Diagnostic {
	t.Helper()
	errs := d.Errors()
	if len(errs) != 1 {
		t.Fatalf("want exactly one error, got %d: %v", len(errs), d)
	}
	return errs[0]
}

func wantContains(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(text, p) {
			t.Errorf("text does not contain %q:\n%s", p, text)
		}
	}
}

const (
	reqGet    = "GET " + flowItemPath
	reqPost   = "POST /sdk/flows"
	reqDelete = "DELETE " + flowItemPath
)

// The live case: the id is held, so the provider must neither POST nor DELETE. Three GETs because a
// held id is read again before it is believed.
func TestFlowCreate_ExistingFlowIsNeverDeleted(t *testing.T) {
	shortenCreateWaits(t)
	c, s := scriptedFlowServer(t, getStep(200, `{"flowId":"zzprobeFlow"}`), getStep(200, `{"flowId":"zzprobeFlow"}`),
		getStep(200, `{"flowId":"zzprobeFlow"}`))
	resp := runFlowCreate(t, c)
	wantRequests(t, s, reqGet, reqGet, reqGet)
	d := onlyError(t, resp.Diagnostics)
	if d.Summary() != `Flow "zzprobeFlow" already exists` {
		t.Errorf("summary = %q", d.Summary())
	}
	if wp, ok := d.(diag.DiagnosticWithPath); !ok || !wp.Path().Equal(path.Root("flow_id")) {
		t.Errorf("the error is not on flow_id: %#v", d)
	}
	wantContains(t, d.Detail(), "did not send the create", "create_before_destroy", "terraform import", "test-workspace")
	// The flow may inherit create_before_destroy from a resource that depends on it, so the remedy
	// must not send the user to a lifecycle block this resource does not have.
	wantContains(t, d.Detail(), "The setting need not be on this resource", "the resource that depends on this flow")
}

// The id was free when checked and taken by the time the POST landed: the read after the 409 finds
// it held. The holder is somebody else's flow, so nothing is deleted, and the diagnostic does not send
// the user to import it. Whatever the 409's message says, the read decides.
func TestFlowCreate_ConflictOnPostDeletesNothing(t *testing.T) {
	foreign := `{"flowId":"zzprobeFlow","nodes":{"9f8e7d6c-5b4a-4c3d-8e2f-1a0b9c8d7e6f":{"type":"start"}}}`
	for name, tc := range map[string]struct{ post, held string }{
		"already exists, a foreign flow":        {flowExistsBody, foreign},
		"already exists, a flow with no nodes":  {flowExistsBody, `{"flowId":"zzprobeFlow"}`},
		"modified concurrently, a foreign flow": {concurrentBody, foreign},
	} {
		t.Run(name, func(t *testing.T) {
			shortenCreateWaits(t)
			c, s := scriptedFlowServer(t, getStep(404, `{"message":"not found"}`), postStep(409, tc.post),
				getStep(200, tc.held))
			resp := runFlowCreate(t, c)
			wantRequests(t, s, reqGet, reqPost, reqGet)
			d := onlyError(t, resp.Diagnostics)
			if d.Summary() != `Flow "zzprobeFlow" already exists` {
				t.Errorf("summary = %q", d.Summary())
			}
			wantContains(t, d.Detail(), "ACXD refused the create", "appeared", "deleted nothing",
				"not this configuration's flow")
			if strings.Contains(d.Detail(), "import") {
				t.Errorf("the detail sends the user to import a flow this configuration did not make:\n%s", d.Detail())
			}
		})
	}
}

// The read after the 409 finds a flow holding exactly the nodes this create sends, so it was made
// from this configuration and importing it is the likely fix. Still nothing is deleted.
func TestFlowCreate_ConflictOnAnIDHeldByThisConfigurationAdvisesImport(t *testing.T) {
	shortenCreateWaits(t)
	c, s := scriptedFlowServer(t, getStep(404, ""), postStep(409, flowExistsBody), leftoverStep())
	resp := runFlowCreate(t, c)
	wantRequests(t, s, reqGet, reqPost, reqGet)
	d := onlyError(t, resp.Diagnostics)
	if d.Summary() != `Flow "zzprobeFlow" already exists` {
		t.Errorf("summary = %q", d.Summary())
	}
	wantContains(t, d.Detail(), "appeared", "made from this configuration", "deleted nothing",
		"terraform import <this resource's address> zzprobeFlow")
}

// A 409 on an id nobody holds is retried, whatever its message: the read after it answered 404, and
// the next attempt proves the id free again before it POSTs. Measured: every concurrent-modification
// 409 left nothing behind.
func TestFlowCreate_ConflictOnAFreeIDIsRetried(t *testing.T) {
	for name, post := range map[string]string{
		"modified concurrently": concurrentBody,
		"already exists":        flowExistsBody,
	} {
		t.Run(name, func(t *testing.T) {
			shortenCreateWaits(t)
			c, s := scriptedFlowServer(t, getStep(404, ""), postStep(409, post), getStep(404, ""),
				getStep(404, ""), postStep(201, `{"flowId":"zzprobeFlow"}`))
			resp := runFlowCreate(t, c)
			if resp.Diagnostics.HasError() {
				t.Fatalf("diagnostics: %v", resp.Diagnostics)
			}
			wantRequests(t, s, reqGet, reqPost, reqGet, reqGet, reqPost)
		})
	}
}

// The read after a 409 cannot answer, so the provider cannot tell a held id from a free one: it
// neither retries nor deletes.
func TestFlowCreate_UnreadableIDAfterAConflictStops(t *testing.T) {
	for name, get := range map[string]flowStep{
		"403": getStep(403, `{"message":"Forbidden"}`),
		"401": getStep(401, `{"message":"Unauthorized"}`),
	} {
		t.Run(name, func(t *testing.T) {
			shortenCreateWaits(t)
			c, s := scriptedFlowServer(t, getStep(404, ""), postStep(409, concurrentBody), get)
			resp := runFlowCreate(t, c)
			wantRequests(t, s, reqGet, reqPost, reqGet)
			d := onlyError(t, resp.Diagnostics)
			if d.Summary() != "Create flow failed" {
				t.Errorf("summary = %q", d.Summary())
			}
			wantContains(t, d.Detail(), "→ 409", "modified concurrently", "also failed",
				"stopped without retrying and deleted nothing")
		})
	}
}

// A 429 is refused before anything is written, so it is retried without a cleanup, and the retry
// proves the id free again first.
func TestFlowCreate_TooManyRequestsIsRetried(t *testing.T) {
	shortenCreateWaits(t)
	c, s := scriptedFlowServer(t, getStep(404, ""), postStep(429, `{"message":"Too Many Requests"}`),
		getStep(404, ""), postStep(201, `{"flowId":"zzprobeFlow"}`))
	resp := runFlowCreate(t, c)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	wantRequests(t, s, reqGet, reqPost, reqGet, reqPost)
}

// A retry waits at least as long as the failed response's Retry-After asks.
func TestFlowCreate_RetryHonorsRetryAfter(t *testing.T) {
	shortenCreateWaits(t)
	waits := recordCreateWaits(t)
	c, _ := scriptedFlowServer(t, getStep(404, ""),
		flowStep{method: http.MethodPost, path: "/sdk/flows", status: 429, body: `{"message":"Too Many Requests"}`, retryAfter: "2"},
		getStep(404, ""), postStep(201, `{"flowId":"zzprobeFlow"}`))
	resp := runFlowCreate(t, c)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	if len(*waits) != 1 || (*waits)[0] != 2*time.Second {
		t.Errorf("waits = %v, want one of 2s from Retry-After", *waits)
	}
}

// Every attempt ends in a 409 on a free id. The apply stops with the last attempt's error, says how
// many attempts there were, and never sent a DELETE.
func TestFlowCreate_ConflictOnEveryAttemptReportsTheLast(t *testing.T) {
	shortenCreateWaits(t)
	var steps []flowStep
	for i := range createRateAttempts {
		post := concurrentBody
		if i == createRateAttempts-1 {
			post = flowExistsBody
		}
		steps = append(steps, getStep(404, ""), postStep(409, post), getStep(404, ""))
	}
	c, s := scriptedFlowServer(t, steps...)
	resp := runFlowCreate(t, c)
	if n := countRequests(s, reqDelete); n != 0 {
		t.Errorf("%d DELETEs, want none after a 409", n)
	}
	if n := countRequests(s, reqPost); n != createRateAttempts {
		t.Errorf("%d POSTs, want %d", n, createRateAttempts)
	}
	d := onlyError(t, resp.Diagnostics)
	if d.Summary() != "Create flow failed" {
		t.Errorf("summary = %q", d.Summary())
	}
	wantContains(t, d.Detail(), "Flow already exists", "sent this create "+strconv.Itoa(createRateAttempts)+" times",
		"the last attempt's", "No flow held flow_id")
	if strings.Contains(d.Detail(), "modified concurrently") {
		t.Errorf("the detail reports an earlier attempt's error, not the last one:\n%s", d.Detail())
	}
}

// A request refused before any handler that writes leaves nothing behind, so it is not cleaned up.
// A 429 is refused the same way but is retried (TestFlowCreate_TooManyRequestsIsRetried).
func TestFlowCreate_RefusedCreateDeletesNothing(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{
		{401, `{"message":"Unauthorized"}`},
		{403, `{"message":"Missing Authentication Token"}`},
		{404, `{"message":"not found"}`},
		{422, `{"message":"unprocessable"}`},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			shortenCreateWaits(t)
			c, s := scriptedFlowServer(t, getStep(404, ""), postStep(tc.status, tc.body))
			resp := runFlowCreate(t, c)
			wantRequests(t, s, reqGet, reqPost)
			d := onlyError(t, resp.Diagnostics)
			if d.Summary() != "Create flow failed" {
				t.Errorf("summary = %q", d.Summary())
			}
			wantContains(t, d.Detail(), "→ "+strconv.Itoa(tc.status))
		})
	}
}

// A validation 400 can leave an empty shell (the NormalizeNodes note), so it is cleaned up, once,
// and not retried: it is not the rate limit.
func TestFlowCreate_ValidationFailureCleansUpAProvenFreeID(t *testing.T) {
	shortenCreateWaits(t)
	c, s := scriptedFlowServer(t, getStep(404, ""), postStep(400, `{"message":"nodes is not in the expected format."}`),
		leftoverStep(), deleteStep(404))
	resp := runFlowCreate(t, c)
	wantRequests(t, s, reqGet, reqPost, reqGet, reqDelete)
	if n := countRequests(s, reqPost); n != 1 {
		t.Errorf("%d POSTs, want 1", n)
	}
	wantContains(t, onlyError(t, resp.Diagnostics).Detail(), "nodes is not in the expected format.")
}

// The cleanup's original purpose: a rate-limit 500 can leave a shell holding the id, and the retry
// only succeeds because the shell is removed and the id proven free again.
func TestFlowCreate_RateLimitShellIsCleanedAndRetried(t *testing.T) {
	shortenCreateWaits(t)
	c, s := scriptedFlowServer(t, getStep(404, ""), postStep(500, rateLimitBody), leftoverStep(), deleteStep(204),
		getStep(404, ""), postStep(200, `{"flowId":"zzprobeFlow"}`))
	resp := runFlowCreate(t, c)
	wantRequests(t, s, reqGet, reqPost, reqGet, reqDelete, reqGet, reqPost)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	var id types.String
	resp.State.GetAttribute(t.Context(), path.Root("id"), &id)
	if id.ValueString() != flowCreateTestID {
		t.Errorf("state id = %v, want %s", id, flowCreateTestID)
	}
}

// Every attempt cleans up after itself, the last one included, so an apply that runs out of
// retries leaves no shell behind to turn the next apply into a 409.
func TestFlowCreate_RateLimitOnEveryAttemptLeavesNoShell(t *testing.T) {
	shortenCreateWaits(t)
	var steps []flowStep
	for range createRateAttempts {
		steps = append(steps, getStep(404, ""), postStep(500, rateLimitBody), leftoverStep(), deleteStep(204))
	}
	c, s := scriptedFlowServer(t, steps...)
	resp := runFlowCreate(t, c)
	if n := countRequests(s, reqDelete); n != createRateAttempts {
		t.Errorf("%d DELETEs, want %d: an attempt left its shell behind", n, createRateAttempts)
	}
	wantContains(t, onlyError(t, resp.Diagnostics).Detail(), "exceeded the limit of conversationTrees items")
}

// A server error or a dropped connection may have landed, so each is cleaned up once, and neither is
// retried.
func TestFlowCreate_ServerErrorOrNoResponseCleansUpOnce(t *testing.T) {
	for name, post := range map[string]flowStep{
		"502":         postStep(502, `{"message":"Bad Gateway"}`),
		"no response": {method: http.MethodPost, path: "/sdk/flows", hijack: true},
	} {
		t.Run(name, func(t *testing.T) {
			shortenCreateWaits(t)
			c, s := scriptedFlowServer(t, getStep(404, ""), post, leftoverStep(), deleteStep(204))
			resp := runFlowCreate(t, c)
			wantRequests(t, s, reqGet, reqPost, reqGet, reqDelete)
			if onlyError(t, resp.Diagnostics).Summary() != "Create flow failed" {
				t.Errorf("diagnostics: %v", resp.Diagnostics)
			}
		})
	}
}

// After a failed POST the cleanup reads the id first, and deletes only what that POST can account
// for: a flow whose node ids all came from its body. This one holds the very nodes the POST sent.
func TestFlowCreate_LeftoverHoldingTheSentNodesIsCleanedUp(t *testing.T) {
	shortenCreateWaits(t)
	ours := `{"flowId":"zzprobeFlow","nodes":` + flowCreateTestNodes + `}`
	c, s := scriptedFlowServer(t, getStep(404, ""), postStep(502, `{"message":"Bad Gateway"}`),
		getStep(200, ours), deleteStep(204))
	runFlowCreate(t, c)
	wantRequests(t, s, reqGet, reqPost, reqGet, reqDelete)
}

// The race CSE flagged (CWE-367): between the provider's 404 and its failed POST, somebody else
// created a flow under the id. Its nodes are not the ones this POST sent, so it is not deleted, and a
// rate limit is not retried over it either.
func TestFlowCreate_ForeignFlowAfterAFailedPostIsNotDeleted(t *testing.T) {
	foreign := `{"flowId":"zzprobeFlow","nodes":{"9f8e7d6c-5b4a-4c3d-8e2f-1a0b9c8d7e6f":{"type":"start"}}}`
	for name, post := range map[string]flowStep{
		"rate limit": postStep(500, rateLimitBody),
		"502":        postStep(502, `{"message":"Bad Gateway"}`),
		"400":        postStep(400, `{"message":"nodes is not in the expected format."}`),
	} {
		t.Run(name, func(t *testing.T) {
			shortenCreateWaits(t)
			c, s := scriptedFlowServer(t, getStep(404, ""), post, getStep(200, foreign))
			resp := runFlowCreate(t, c)
			wantRequests(t, s, reqGet, reqPost, reqGet)
			wantContains(t, onlyError(t, resp.Diagnostics).Detail(), "nodes this request did not send",
				"the provider did not delete it")
		})
	}
}

// A flow with no nodes holds the id after the failure. It is most likely this POST's own shell, but
// nothing in it shows whose it is, so it is not deleted: the cleanup deletes only on positive proof.
// Found by the CSE security scan, which flagged an earlier version that deleted it.
func TestFlowCreate_ShellWithNoNodesIsNotDeleted(t *testing.T) {
	for name, held := range map[string]string{
		"nodes absent": `{"flowId":"zzprobeFlow"}`,
		"nodes empty":  `{"flowId":"zzprobeFlow","nodes":{}}`,
	} {
		t.Run(name, func(t *testing.T) {
			shortenCreateWaits(t)
			c, s := scriptedFlowServer(t, getStep(404, ""), postStep(500, rateLimitBody), getStep(200, held))
			resp := runFlowCreate(t, c)
			wantRequests(t, s, reqGet, reqPost, reqGet)
			wantContains(t, onlyError(t, resp.Diagnostics).Detail(), "a flow with no nodes",
				"the provider deleted nothing", "delete it if it has no steps")
		})
	}
}

// Nothing holds the id after the failure: no DELETE is sent, and the rate limit is still retried.
func TestFlowCreate_NothingLeftAfterAFailedPostSendsNoDelete(t *testing.T) {
	shortenCreateWaits(t)
	c, s := scriptedFlowServer(t, getStep(404, ""), postStep(500, rateLimitBody), getStep(404, ""),
		getStep(404, ""), postStep(200, `{"flowId":"zzprobeFlow"}`))
	resp := runFlowCreate(t, c)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	wantRequests(t, s, reqGet, reqPost, reqGet, reqGet, reqPost)
}

// The read after the failure cannot answer, so the provider cannot tell whose flow holds the id: it
// deletes nothing and stops.
func TestFlowCreate_UnreadableLeftoverIsNotDeleted(t *testing.T) {
	shortenCreateWaits(t)
	c, s := scriptedFlowServer(t, getStep(404, ""), postStep(500, rateLimitBody), getStep(403, `{"message":"Forbidden"}`))
	resp := runFlowCreate(t, c)
	wantRequests(t, s, reqGet, reqPost, reqGet)
	wantContains(t, onlyError(t, resp.Diagnostics).Detail(), "reading what holds the id now also failed",
		"the provider deleted nothing")
}

// A check that cannot answer is not a free id: no POST, and so nothing to delete.
func TestFlowCreate_CheckFailureFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{
		{403, `{"message":"Forbidden"}`},
		{401, `{"message":"Unauthorized"}`},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			shortenCreateWaits(t)
			c, s := scriptedFlowServer(t, getStep(tc.status, tc.body))
			resp := runFlowCreate(t, c)
			wantRequests(t, s, reqGet)
			wantContains(t, onlyError(t, resp.Diagnostics).Detail(), "could not check whether flow_id",
				"nothing was created and nothing was deleted")
		})
	}
}

// A shell that could not be removed ends the apply: retrying would only turn the next attempt's
// check into a held id.
func TestFlowCreate_FailedCleanupStopsTheRetry(t *testing.T) {
	shortenCreateWaits(t)
	c, s := scriptedFlowServer(t, getStep(404, ""), postStep(500, rateLimitBody), leftoverStep(), deleteStep(400))
	resp := runFlowCreate(t, c)
	wantRequests(t, s, reqGet, reqPost, reqGet, reqDelete)
	if n := countRequests(s, reqPost); n != 1 {
		t.Errorf("%d POSTs, want 1", n)
	}
	wantContains(t, onlyError(t, resp.Diagnostics).Detail(), "deleting it also failed",
		"exceeded the limit of conversationTrees items")
}

// An earlier attempt's failure left nothing, so no DELETE was sent, and the retry's check finds the id
// held. The message must not claim a removal that never happened.
func TestFlowCreate_HeldOnARetryWithNoCleanupClaimsNoDelete(t *testing.T) {
	shortenCreateWaits(t)
	held := `{"flowId":"zzprobeFlow"}`
	c, s := scriptedFlowServer(t, getStep(404, ""), postStep(500, rateLimitBody), getStep(404, ""),
		getStep(200, held), getStep(200, held), getStep(200, held))
	resp := runFlowCreate(t, c)
	wantRequests(t, s, reqGet, reqPost, reqGet, reqGet, reqGet, reqGet)
	d := onlyError(t, resp.Diagnostics)
	if d.Summary() != `Flow "zzprobeFlow" already exists` {
		t.Errorf("summary = %q", d.Summary())
	}
	wantContains(t, d.Detail(), "appeared", "after the provider had found the id free", "deleted nothing")
	if strings.Contains(d.Detail(), "removed") {
		t.Errorf("the detail claims a removal no attempt made:\n%s", d.Detail())
	}
}

// After this apply's own cleanup the id is held again. It is not ours to delete a second time.
func TestFlowCreate_StillHeldAfterCleanup(t *testing.T) {
	shortenCreateWaits(t)
	held := `{"flowId":"zzprobeFlow"}`
	c, s := scriptedFlowServer(t, getStep(404, ""), postStep(500, rateLimitBody), leftoverStep(), deleteStep(204),
		getStep(200, held), getStep(200, held), getStep(200, held))
	resp := runFlowCreate(t, c)
	wantRequests(t, s, reqGet, reqPost, reqGet, reqDelete, reqGet, reqGet, reqGet)
	d := onlyError(t, resp.Diagnostics)
	if d.Summary() != `Flow "zzprobeFlow" already exists` {
		t.Errorf("summary = %q", d.Summary())
	}
	wantContains(t, d.Detail(), "An earlier attempt in this apply failed in a way that can leave a partial flow",
		"deleted nothing further")
}

// A retry's POST gets a 409 after this apply's own cleanup. The message must not say the provider
// deleted nothing, because attempt one sent a DELETE, and it must name the attempt's own leftover as a
// likely holder rather than send the user to import what may be an empty shell.
func TestFlowCreate_ConflictOnRetryOwnsTheEarlierCleanup(t *testing.T) {
	shortenCreateWaits(t)
	c, s := scriptedFlowServer(t, getStep(404, ""), postStep(500, rateLimitBody), leftoverStep(), deleteStep(204),
		getStep(404, ""), postStep(409, flowExistsBody), getStep(200, `{"flowId":"zzprobeFlow"}`))
	resp := runFlowCreate(t, c)
	wantRequests(t, s, reqGet, reqPost, reqGet, reqDelete, reqGet, reqPost, reqGet)
	if n := countRequests(s, reqDelete); n != 1 {
		t.Errorf("%d DELETEs, want only the first attempt's cleanup", n)
	}
	d := onlyError(t, resp.Diagnostics)
	if d.Summary() != `Flow "zzprobeFlow" already exists` {
		t.Errorf("summary = %q", d.Summary())
	}
	wantContains(t, d.Detail(), "ACXD refused the create", "Flow already exists",
		"An earlier attempt in this apply failed in a way that can leave a partial flow", "deleted nothing further",
		"if it is an empty leftover, delete it")
	if strings.Contains(d.Detail(), "The provider deleted nothing.") {
		t.Errorf("the detail denies the DELETE this apply sent:\n%s", d.Detail())
	}
}

// Attempt one cleans up after a 500, and every later attempt gets a 409 on an id that then reads 404,
// so the retry runs out on a conflict. The last attempt's text must own attempt one's DELETE rather
// than say the provider sent none.
func TestFlowCreate_ExhaustedConflictAfterCleanupOwnsTheEarlierDelete(t *testing.T) {
	shortenCreateWaits(t)
	steps := []flowStep{getStep(404, ""), postStep(500, rateLimitBody), leftoverStep(), deleteStep(204)}
	for range createRateAttempts - 1 {
		steps = append(steps, getStep(404, ""), postStep(409, flowExistsBody), getStep(404, ""))
	}
	c, s := scriptedFlowServer(t, steps...)
	resp := runFlowCreate(t, c)
	if n := countRequests(s, reqDelete); n != 1 {
		t.Errorf("%d DELETEs, want only the first attempt's cleanup", n)
	}
	if n := countRequests(s, reqPost); n != createRateAttempts {
		t.Errorf("%d POSTs, want %d", n, createRateAttempts)
	}
	d := onlyError(t, resp.Diagnostics)
	wantContains(t, d.Detail(), "Flow already exists", "sent no further DELETE", flowRetryCleanupNote,
		"sent this create "+strconv.Itoa(createRateAttempts)+" times")
	if strings.Contains(d.Detail(), "sent no DELETE") {
		t.Errorf("the detail denies the DELETE this apply sent:\n%s", d.Detail())
	}
}

// A retry whose check cannot answer. Nothing more is sent, and the message says what attempt one
// already deleted instead of claiming nothing was.
func TestFlowCreate_CheckFailureOnRetryOwnsTheEarlierCleanup(t *testing.T) {
	shortenCreateWaits(t)
	c, s := scriptedFlowServer(t, getStep(404, ""), postStep(500, rateLimitBody), leftoverStep(), deleteStep(204),
		getStep(403, `{"message":"Forbidden"}`))
	resp := runFlowCreate(t, c)
	wantRequests(t, s, reqGet, reqPost, reqGet, reqDelete, reqGet)
	d := onlyError(t, resp.Diagnostics)
	wantContains(t, d.Detail(), "could not check whether flow_id", "deleted nothing further",
		"deleted what that attempt may have left")
	if strings.Contains(d.Detail(), "nothing was deleted") {
		t.Errorf("the detail denies the DELETE this apply sent:\n%s", d.Detail())
	}
}

// Two resources with one flow_id under one provider configuration: the check runs under the mutex,
// so the second sees the first one's flow instead of a stale 404. Two provider configurations are
// two plugin processes, which this mutex cannot order (see the residual race in flow_create.go).
func TestFlowCreate_SameIDTwiceIsSerialized(t *testing.T) {
	shortenCreateWaits(t)
	var mu sync.Mutex
	stored := false
	posts, deletes := 0, 0
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("content-type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == flowItemPath:
			if stored {
				_, _ = w.Write([]byte(`{"flowId":"zzprobeFlow"}`))
				return
			}
			w.WriteHeader(404)
		case r.Method == http.MethodPost && r.URL.Path == "/sdk/flows":
			posts++
			if stored {
				w.WriteHeader(409)
				_, _ = w.Write([]byte(`{"__type":"ConflictException","message":"Flow already exists"}`))
				return
			}
			stored = true
			_, _ = w.Write([]byte(`{"flowId":"zzprobeFlow"}`))
		case r.Method == http.MethodDelete:
			deletes++
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	var resps [2]*resource.CreateResponse
	var reqs [2]resource.CreateRequest
	for i := range reqs {
		reqs[i], resps[i] = flowCreateRequest(t, nil)
	}
	var wg sync.WaitGroup
	for i := range reqs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			(&flowResource{c: c}).Create(context.Background(), reqs[i], resps[i])
		}()
	}
	wg.Wait()

	ok, refused := 0, 0
	for _, r := range resps {
		switch {
		case !r.Diagnostics.HasError():
			ok++
		case strings.Contains(r.Diagnostics.Errors()[0].Detail(), "did not send the create"):
			refused++
		default:
			t.Errorf("unexpected diagnostics: %v", r.Diagnostics)
		}
	}
	if ok != 1 || refused != 1 {
		t.Errorf("%d succeeded and %d were refused by the check, want one of each", ok, refused)
	}
	if posts != 1 || deletes != 0 {
		t.Errorf("%d POSTs and %d DELETEs, want 1 and 0", posts, deletes)
	}
}

// serializedCreate retries a 429, a concurrent-modification 409, the "exceeded the limit" 500 and an
// error its caller marked createRetry, and nothing else: never an error marked createStop, whatever
// it carries, and never any other 409.
func TestSerializedCreate_RetriesOnlyTransientFailures(t *testing.T) {
	shortenCreateWaits(t)
	rate := errTest(`POST /sdk/flows → 500: ` + rateLimitBody)
	throttled := scriptedFailure(t, 429, `{"message":"Too Many Requests"}`)
	concurrent := scriptedFailure(t, 409, concurrentBody)
	exists := scriptedFailure(t, 409, flowExistsBody)
	for _, tc := range []struct {
		name      string
		results   []error
		wantCalls int
		wantErr   error
	}{
		{"a 500 that exceeded the limit, then success", []error{rate, nil}, 2, nil},
		{"a 429, then success", []error{throttled, nil}, 2, nil},
		{"a concurrent-modification 409, then success", []error{concurrent, nil}, 2, nil},
		{"a retry the caller proved safe, then success", []error{&createRetry{err: exists}, nil}, 2, nil},
		{"a stop that carries the 500's text", []error{&createStop{err: rate}}, 1, nil},
		{"a stop that wraps a 429", []error{&createStop{err: throttled}}, 1, nil},
		{"a conflict that says the id is held", []error{exists}, 1, nil},
		{"a conflict known only by its text", []error{errTest(`POST /sdk/flows → 409: {"message":"Flow already exists"}`)}, 1, nil},
		{"the 500 on every attempt", []error{rate, rate, rate, rate}, createRateAttempts, rate},
		{"a different failure on each attempt", []error{rate, throttled, rate, concurrent}, createRateAttempts, concurrent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			err := serializedCreate(t.Context(), "test", func() error {
				r := tc.results[min(calls, len(tc.results)-1)]
				calls++
				return r
			})
			if calls != tc.wantCalls {
				t.Errorf("%d calls, want %d", calls, tc.wantCalls)
			}
			want := tc.results[len(tc.results)-1]
			if tc.wantErr != nil {
				want = tc.wantErr
			}
			if !errors.Is(err, want) && (err != nil || want != nil) {
				t.Errorf("err = %v, want %v", err, want)
			}
			if calls == createRateAttempts && !strings.Contains(err.Error(), "the last attempt's") {
				t.Errorf("an exhausted retry does not say so: %v", err)
			}
		})
	}
	t.Run("a context canceled during the backoff", func(t *testing.T) {
		prev := createRateBackoff
		createRateBackoff = time.Minute
		t.Cleanup(func() { createRateBackoff = prev })
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		calls := 0
		err := serializedCreate(ctx, "test", func() error {
			calls++
			cancel()
			return rate
		})
		if calls != 1 || !errors.Is(err, context.Canceled) {
			t.Errorf("calls = %d, err = %v; want one call and ctx.Err()", calls, err)
		}
	})
}

// scriptedFailure is the error a real POST returns for status and body, wrapped by createFailed the
// way every serializedCreate caller wraps it.
func scriptedFailure(t *testing.T, status int, body string) error {
	t.Helper()
	c, _ := scriptedFlowServer(t, postStep(status, body))
	res, err := c.DoOnce(t.Context(), http.MethodPost, "/sdk/flows", map[string]any{})
	if err == nil {
		t.Fatalf("a %d did not fail", status)
	}
	return createFailed(res, err)
}
