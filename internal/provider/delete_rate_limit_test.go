// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// scriptedDelete is a delete callback answering with statuses in order, recording how often it ran.
// Status 0 stands for no response at all, a network error.
func scriptedDelete(t *testing.T, statuses ...int) (func() (*client.Response, error), *int) {
	t.Helper()
	calls := 0
	return func() (*client.Response, error) {
		if calls >= len(statuses) {
			t.Fatalf("delete ran %d times, the script has %d answers", calls+1, len(statuses))
		}
		st := statuses[calls]
		calls++
		switch {
		case st == 0:
			return nil, errors.New("DELETE /sdk/flows/zzprobeFlow: connection reset")
		case st >= 400:
			return &client.Response{Status: st}, fmt.Errorf("DELETE /sdk/flows/zzprobeFlow → %d", st)
		default:
			return &client.Response{Status: st}, nil
		}
	}, &calls
}

func TestSerializedDelete_TransientFailureIsRunAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		statuses []int
		waits    []time.Duration
	}{
		"500 then 204":       {[]int{500, 204}, []time.Duration{createRateBackoff}},
		"429 twice then 204": {[]int{429, 429, 204}, []time.Duration{createRateBackoff, 2 * createRateBackoff}},
		"503 then 204":       {[]int{503, 204}, []time.Duration{createRateBackoff}},
		// The 500 that deleted anyway: its retry reads 404, and the item is gone.
		"500 then 404": {[]int{500, 404}, []time.Duration{createRateBackoff}},
	} {
		t.Run(name, func(t *testing.T) {
			waits := recordCreateWaits(t)
			del, calls := scriptedDelete(t, tc.statuses...)
			if err := serializedDelete(t.Context(), "acxd_flow.zzprobeFlow", del); err != nil {
				t.Fatalf("err = %v", err)
			}
			if *calls != len(tc.statuses) {
				t.Errorf("ran %d times, want %d", *calls, len(tc.statuses))
			}
			if !slices.Equal(*waits, tc.waits) {
				t.Errorf("waits = %v, want %v", *waits, tc.waits)
			}
		})
	}
}

// A 404 on the first attempt is a delete of something already gone, which succeeds.
func TestSerializedDelete_AlreadyGoneSucceeds(t *testing.T) {
	waits := recordCreateWaits(t)
	del, calls := scriptedDelete(t, 404)
	if err := serializedDelete(t.Context(), "acxd_flow.zzprobeFlow", del); err != nil {
		t.Fatalf("err = %v", err)
	}
	if *calls != 1 || len(*waits) != 0 {
		t.Errorf("ran %d times with waits %v, want once with none", *calls, *waits)
	}
}

// Anything but a 429 or a 5xx stops at once with the attempt's own error: a 4xx will not change,
// and a missing response has already been retried by the client.
func TestSerializedDelete_OtherFailureIsNotRunAgain(t *testing.T) {
	for name, st := range map[string]int{"400": 400, "403": 403, "409": 409, "no response": 0} {
		t.Run(name, func(t *testing.T) {
			waits := recordCreateWaits(t)
			del, calls := scriptedDelete(t, st)
			err := serializedDelete(t.Context(), "acxd_flow.zzprobeFlow", del)
			if err == nil {
				t.Fatal("err = nil, want the attempt's error")
			}
			if *calls != 1 || len(*waits) != 0 {
				t.Errorf("ran %d times with waits %v, want once with none", *calls, *waits)
			}
			wantContains(t, err.Error(), "DELETE /sdk/flows/zzprobeFlow")
			if st != 0 {
				wantContains(t, err.Error(), fmt.Sprintf("→ %d", st))
			}
		})
	}
}

// Attempts used up: the error is the last attempt's, says the provider retried, and still unwraps
// to that attempt's error.
func TestSerializedDelete_ExhaustedReportsTheLast(t *testing.T) {
	waits := recordCreateWaits(t)
	statuses := make([]int, createRateAttempts)
	for i := range statuses {
		statuses[i] = 500
	}
	statuses[len(statuses)-1] = 429
	del, calls := scriptedDelete(t, statuses...)
	err := serializedDelete(t.Context(), "acxd_flow.zzprobeFlow", del)
	if err == nil {
		t.Fatal("err = nil, want the last attempt's error")
	}
	if *calls != createRateAttempts {
		t.Errorf("ran %d times, want %d", *calls, createRateAttempts)
	}
	var want []time.Duration
	for i := 1; i < createRateAttempts; i++ {
		want = append(want, time.Duration(i)*createRateBackoff)
	}
	if !slices.Equal(*waits, want) {
		t.Errorf("waits = %v, want %v", *waits, want)
	}
	wantContains(t, err.Error(), "→ 429", fmt.Sprintf("ran this delete %d times", createRateAttempts),
		"the last attempt's")
}

// A context that ends while waiting stops the retry with the context's error.
func TestSerializedDelete_StopsWhenTheContextEnds(t *testing.T) {
	prev := createWait
	createWait = func(context.Context, time.Duration) error { return context.Canceled }
	t.Cleanup(func() { createWait = prev })
	del, calls := scriptedDelete(t, 500, 204)
	if err := serializedDelete(t.Context(), "acxd_flow.zzprobeFlow", del); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if *calls != 1 {
		t.Errorf("ran %d times, want 1", *calls)
	}
}

// A delete waits for a create holding createRateMu, so one provider process never sends a flow or
// slot-type create and delete at the same time.
func TestSerializedDelete_WaitsForTheCreateMutex(t *testing.T) {
	createRateMu.Lock()
	ran := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- serializedDelete(t.Context(), "acxd_flow.zzprobeFlow", func() (*client.Response, error) {
			close(ran)
			return &client.Response{Status: http.StatusNoContent}, nil
		})
	}()
	select {
	case <-ran:
		createRateMu.Unlock()
		t.Fatal("the delete ran while the create mutex was held")
	case <-time.After(100 * time.Millisecond):
	}
	createRateMu.Unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the delete did not run after the mutex was released")
	}
}

// Through the real client and resources: the client runs each DELETE up to four times itself, and
// serializedDelete runs it again after that. These tests sleep for the client's own jittered backoff,
// up to 3.5 seconds each, because the client has no test hook for it.

func runFlowDelete(t *testing.T, c *client.Client) *resource.DeleteResponse {
	t.Helper()
	s := schemaOf(t, NewFlowResource())
	req := resource.DeleteRequest{State: tfsdk.State{Schema: s, Raw: objectOf(t, s, map[string]tftypes.Value{
		"flow_id":      tfString(flowCreateTestID),
		"workspace_id": tfString("test-workspace"),
	})}}
	resp := &resource.DeleteResponse{}
	(&flowResource{c: c}).Delete(t.Context(), req, resp)
	return resp
}

func runSlotTypeDelete(t *testing.T, c *client.Client) *resource.DeleteResponse {
	t.Helper()
	s := schemaOf(t, NewSlotTypeResource())
	req := resource.DeleteRequest{State: tfsdk.State{Schema: s, Raw: objectOf(t, s, map[string]tftypes.Value{
		"slot_type_id": tfString("zzprobeSlot"),
		"workspace_id": tfString("test-workspace"),
	})}}
	resp := &resource.DeleteResponse{}
	(&slotTypeResource{c: c}).Delete(t.Context(), req, resp)
	return resp
}

func slotTypeDeleteStep(status int, body string) flowStep {
	return flowStep{method: http.MethodDelete, path: "/sdk/slot-types/zzprobeSlot", status: status, body: body}
}

const (
	flowDelete500 = `{"__type":"InternalServerException","message":"Failed to delete conversation flow."}`
	slotDelete500 = `{"__type":"InternalServerException","message":"Failed to delete slot."}`
)

// Four 500s use up the client's attempts; the provider waits and runs the delete again, which
// deletes.
func TestFlowDelete_RetriesPastTheClientsAttempts(t *testing.T) {
	shortenCreateWaits(t)
	var steps []flowStep
	for range 4 {
		steps = append(steps, flowStep{method: http.MethodDelete, path: flowItemPath, status: 500, body: flowDelete500})
	}
	steps = append(steps, deleteStep(204))
	c, s := scriptedFlowServer(t, steps...)
	resp := runFlowDelete(t, c)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	if n := countRequests(s, reqDelete); n != 5 {
		t.Errorf("%d DELETEs, want 5", n)
	}
}

// The same for a slot type, ending on the 404 a delete that went through anyway leaves.
func TestSlotTypeDelete_RetriesPastTheClientsAttempts(t *testing.T) {
	shortenCreateWaits(t)
	// One 429, first, where the client's throttle backoff is shortest, so the test stays quick.
	steps := []flowStep{
		slotTypeDeleteStep(429, `{"message":"Too Many Requests"}`),
		slotTypeDeleteStep(500, slotDelete500),
		slotTypeDeleteStep(500, slotDelete500),
		slotTypeDeleteStep(500, slotDelete500),
		slotTypeDeleteStep(404, `{"message":"Not found"}`),
	}
	c, s := scriptedFlowServer(t, steps...)
	resp := runSlotTypeDelete(t, c)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	if n := countRequests(s, "DELETE /sdk/slot-types/zzprobeSlot"); n != 5 {
		t.Errorf("%d DELETEs, want 5", n)
	}
}

// A failure that is not contention stops the destroy on the first answer.
func TestFlowDelete_OtherFailureIsNotRetried(t *testing.T) {
	shortenCreateWaits(t)
	c, s := scriptedFlowServer(t, flowStep{method: http.MethodDelete, path: flowItemPath, status: 400,
		body: `{"__type":"ValidationException","message":"synthetic validation error"}`})
	resp := runFlowDelete(t, c)
	wantRequests(t, s, reqDelete)
	d := onlyError(t, resp.Diagnostics)
	if d.Summary() != "Delete flow failed" {
		t.Errorf("summary = %q", d.Summary())
	}
	wantContains(t, d.Detail(), "→ 400", "synthetic validation error")
}
