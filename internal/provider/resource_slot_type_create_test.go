// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"net/http"
	"testing"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// acxd_slot_type goes through serializedCreate with no id check of its own, so these lock what
// serializedCreate decides for a resource that is not a flow: a 429 and a concurrent-modification 409
// are retried, and any other 409 is not.

func slotTypePost(status int, body string) flowStep {
	return flowStep{method: http.MethodPost, path: "/sdk/slot-types", status: status, body: body}
}

func runSlotTypeCreate(t *testing.T, c *client.Client) *resource.CreateResponse {
	t.Helper()
	s := schemaOf(t, NewSlotTypeResource())
	req := resource.CreateRequest{Plan: tfsdk.Plan{Schema: s, Raw: objectOf(t, s, map[string]tftypes.Value{
		"slot_type_id": tfString("zzprobeSlot"),
		"workspace_id": tfString("test-workspace"),
	})}}
	resp := &resource.CreateResponse{State: tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(t.Context()), nil)}}
	(&slotTypeResource{c: c}).Create(t.Context(), req, resp)
	return resp
}

func TestSlotTypeCreate_TransientFailureIsRetried(t *testing.T) {
	for name, first := range map[string]flowStep{
		"429":                   slotTypePost(429, `{"message":"Too Many Requests"}`),
		"modified concurrently": slotTypePost(409, concurrentBody),
	} {
		t.Run(name, func(t *testing.T) {
			shortenCreateWaits(t)
			c, s := scriptedFlowServer(t, first, slotTypePost(201, `{"slotTypeId":"zzprobeSlot"}`))
			resp := runSlotTypeCreate(t, c)
			if resp.Diagnostics.HasError() {
				t.Fatalf("diagnostics: %v", resp.Diagnostics)
			}
			wantRequests(t, s, "POST /sdk/slot-types", "POST /sdk/slot-types")
		})
	}
}

// A 409 that does not say the item was modified concurrently is not retried, so the apply stops on
// the first one. What a slot-type create on a held id gets is unprobed, so the message here is
// synthetic, not the service's text.
func TestSlotTypeCreate_OtherConflictIsNotRetried(t *testing.T) {
	shortenCreateWaits(t)
	c, s := scriptedFlowServer(t, slotTypePost(409, `{"__type":"ConflictException","message":"synthetic conflict"}`))
	resp := runSlotTypeCreate(t, c)
	wantRequests(t, s, "POST /sdk/slot-types")
	d := onlyError(t, resp.Diagnostics)
	if d.Summary() != "Create slot_type failed" {
		t.Errorf("summary = %q", d.Summary())
	}
	wantContains(t, d.Detail(), "→ 409", "synthetic conflict")
}

// Attempts exhausted: the apply stops with the last attempt's error and says it retried.
func TestSlotTypeCreate_ThrottledOnEveryAttemptReportsTheLast(t *testing.T) {
	shortenCreateWaits(t)
	var steps []flowStep
	for range createRateAttempts - 1 {
		steps = append(steps, slotTypePost(409, concurrentBody))
	}
	steps = append(steps, slotTypePost(429, `{"message":"Too Many Requests"}`))
	c, s := scriptedFlowServer(t, steps...)
	resp := runSlotTypeCreate(t, c)
	if n := countRequests(s, "POST /sdk/slot-types"); n != createRateAttempts {
		t.Errorf("%d POSTs, want %d", n, createRateAttempts)
	}
	wantContains(t, onlyError(t, resp.Diagnostics).Detail(), "→ 429", "Too Many Requests", "the last attempt's")
}
