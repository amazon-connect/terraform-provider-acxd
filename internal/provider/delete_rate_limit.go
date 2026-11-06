// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Serialization and retry for deletes that fail only because other deletes are running.
//
// Terraform destroys independent resources concurrently, 10-wide by default. Deleting flows and slot
// types that way makes some deletes fail with an answer that says nothing is wrong with the request:
//
//	500 {"__type":"InternalServerException","message":"Failed to delete conversation flow."}
//	500 {"__type":"InternalServerException","message":"Failed to delete slot."}
//	429 {"message":"Too Many Requests"}
//
// Measured in a sandbox workspace, deleting flows and slot types in equal numbers straight against
// the API. Sent 10 at a time, 7 of 60 deletes got a 500 first; 20 at a time, 12 of 60; 40 at a time,
// 27 of 80, and 6 more got a 429, which named no Retry-After. Sent one at a time, none of 60 failed,
// and two such streams at once had 2 failures in 120. After 41 of the 51 500s the item still read
// 200, so nothing had been deleted; after the other 10 it read 404. Every item was gone after at most
// three retries spaced 1, 2 and 4 seconds apart.
//
// The client already retries a DELETE on a 429 or a 5xx, but its four attempts are spaced for one
// passing failure: jittered backoff that adds up to between 0.35 and 3.5 seconds. Two `terraform
// destroy` runs against one workspace used them up, and one destroy ended on a slot type's
// `DELETE ... → 429`.
//
// So acxd_flow and acxd_slot_type delete under createRateMu, the mutex their creates already take,
// and this provider process sends one flow or slot-type write at a time. It is that mutex and not a
// second one because a create and a delete running together are two concurrent writes, and two
// streams measured worse than one. A 429 or a 5xx that outlasts the client's own attempts is run
// again with the create retry's longer waits.
//
// A 404 on any attempt means the item is gone, which is what a delete is for; that includes the 500
// that deleted anyway, whose retry reads 404. Retrying a delete is safe because it removes nothing
// the first attempt would not have. createFlowOnce's cleanup DELETE already runs under createRateMu,
// inside serializedCreate, and calls the client directly, so it never comes here: sync.Mutex is not
// reentrant.
func serializedDelete(ctx context.Context, label string, del func() (*client.Response, error)) error {
	createRateMu.Lock()
	defer createRateMu.Unlock()

	for attempt := 1; ; attempt++ {
		res, err := del()
		if err == nil || (res != nil && res.Status == http.StatusNotFound) {
			return nil
		}
		if !retryableDelete(res) {
			return err
		}
		if attempt == createRateAttempts {
			return fmt.Errorf("%w\n\n%s", err, fmt.Sprintf("The provider ran this delete %d times, each "+
				"with the client's own retries, waiting longer before each run, and the error above is "+
				"the last attempt's.", createRateAttempts))
		}
		wait := time.Duration(attempt) * createRateBackoff
		tflog.Debug(ctx, "delete failed while other writes were running; backing off", map[string]any{
			"resource": label, "attempt": attempt, "status": res.Status, "wait_ms": wait.Milliseconds(),
		})
		if werr := createWait(ctx, wait); werr != nil {
			return werr
		}
	}
}

// retryableDelete reports whether serializedDelete runs a failed delete again: on a 429 or a 5xx,
// and not when no response arrived, which the client has already retried on its own.
func retryableDelete(res *client.Response) bool {
	return res != nil && (res.Status == http.StatusTooManyRequests || res.Status >= 500)
}
