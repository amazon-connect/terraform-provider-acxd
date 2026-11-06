// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Serialization and retry for creates that fail only because other creates are running.
//
// Terraform creates independent resources concurrently (10-wide by default). Doing that here makes
// some creates of flows and slot types fail with an answer that says nothing is wrong with the
// request itself:
//
//	429 {"message":"Too Many Requests"}
//	409 {"__type":"ConflictException","message":"The item was modified concurrently; please retry."}
//	500 {"message":"exceeded the limit of conversationTrees items"}   (also intents, slots)
//
// Measured in a sandbox workspace with 20 or more flows and slot types created at once: after every
// 429 and every concurrent-modification 409 the id read 404, so the failed create left nothing, and
// that is what the retry rests on. Few retries were measured: of the three concurrent-modification
// 409s retried with the same body, two got a 201 and the third a 429, and no 429 was retried. The
// 500 reads like a resource-count cap but is not one: the same resources create fine when issued one
// at a time, 28 flows created sequentially without complaint. Those sandbox runs did not reproduce
// it, so it is retried on the record of the applies that did.
//
// We used to tell users to pass `terraform apply -parallelism=1`, which is a bad deal: it serializes
// their entire apply including everything that has no such failure, and it only works if they
// remember it. Doing it here narrows the serialization to the affected creates and makes it
// automatic.
//
// It is deliberately ONE mutex shared across resource types, not one per type. The failure is not
// per-collection: an apply that creates flows and slot types concurrently trips it on `slots` even
// when flows are already serialized among themselves. That was found the hard way — a flow-only
// mutex produced exactly that failure on the first run without the flag.
//
// Not a distributed lock: two people applying different configurations simultaneously can still
// collide, which is what the retry covers. Nor does it span one apply's provider configurations:
// Terraform runs each provider configuration (every `alias`, every module-local provider block) as
// its own plugin process, each with its own copy of this mutex.
var createRateMu sync.Mutex

const createRateAttempts = 4

// createRateBackoff is the base wait between attempts, multiplied by the attempt number. It is a var
// only so unit tests can shorten it.
var createRateBackoff = 3 * time.Second

// createWait sleeps between attempts unless ctx ends first. A var only so unit tests can record the
// waits it is asked for.
var createWait = func(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// createStop marks a create failure serializedCreate must not retry even when it would otherwise
// match: a terminal outcome that wraps a retryable error (a failed cleanup, an id found held on a
// retry) still carries that error's status and text.
type createStop struct{ err error }

func (s *createStop) Error() string { return s.err.Error() }
func (s *createStop) Unwrap() error { return s.err }

// createRetry marks a create failure the caller has proven safe to retry although serializedCreate
// would not retry it on its own: acxd_flow after a POST 409 when a GET then finds the id free. It is
// retried within the same attempt and backoff limits.
type createRetry struct{ err error }

func (r *createRetry) Error() string { return r.err.Error() }
func (r *createRetry) Unwrap() error { return r.err }

// createFailure is a failed create request together with the response it got, so serializedCreate
// can classify it by status and honour its Retry-After instead of parsing error text. res is nil when
// no response arrived.
type createFailure struct {
	res *client.Response
	err error
}

func (f *createFailure) Error() string { return f.err.Error() }
func (f *createFailure) Unwrap() error { return f.err }

// createFailed wraps the result of a create request for serializedCreate, and is nil when the request
// succeeded. A caller that returns a POST's error unwrapped gets no retry on a 429 or a 409.
func createFailed(res *client.Response, err error) error {
	if err == nil {
		return nil
	}
	return &createFailure{res: res, err: err}
}

// serializedCreate runs create under the shared mutex and retries it on the failures listed in the
// header, and on an error the caller wrapped in *createRetry, never on one wrapped in *createStop.
//
// It makes no destructive decision of its own, and that is a data-loss fix. It used to take a
// cleanup callback and run it after EVERY failed attempt, whatever the error, and acxd_flow passed
// `DELETE /sdk/flows/{flow_id}`. A 409 can mean a flow already holds that id, so the cleanup deleted
// it. Verified live: under `create_before_destroy` the replacement's create got
// `409 Flow already exists` and the cleanup deleted the flow being replaced, and a second
// configuration declaring a `flow_id` another configuration manages deleted that flow. A helper that
// sees only an error cannot know whether what holds an id is its own, so the caller that can find out
// decides: createFlowOnce proves the id free before each POST, reads the id after a 409, and deletes
// only what its own failed POST may have left.
//
// The generic client retry cannot do this job: these are failures of a POST, and POSTs are excluded
// from retry there because `CreateApplication` has a history of returning 5xx *after* succeeding, so
// blind POST retries create duplicates. Retrying is safe here because the match is narrow and every
// 429 and concurrent-modification 409 it matches was observed to leave nothing behind, and for
// acxd_flow because the caller proves the id free again before every attempt and removes only its
// own leftover after the 500. acxd_slot_type has no such check. What a slot-type
// create on a held id gets is unprobed; if it is a 409, it is not retried, since only the
// concurrent-modification 409 is.
func serializedCreate(ctx context.Context, label string, create func() error) error {
	createRateMu.Lock()
	defer createRateMu.Unlock()

	for attempt := 1; ; attempt++ {
		err := create()
		if err == nil {
			return nil
		}
		retry, after := retryableCreate(err)
		if !retry {
			return err
		}
		if attempt == createRateAttempts {
			return fmt.Errorf("%w\n\n%s", err, fmt.Sprintf("The provider sent this create %d times, "+
				"waiting longer before each retry, and the error above is the last attempt's.",
				createRateAttempts))
		}
		wait := time.Duration(attempt) * createRateBackoff
		if after > wait {
			wait = after
		}
		tflog.Debug(ctx, "create failed while other creates were running; backing off", map[string]any{
			"resource": label, "attempt": attempt, "wait_ms": wait.Milliseconds(),
		})
		if werr := createWait(ctx, wait); werr != nil {
			return werr
		}
	}
}

// retryableCreate reports whether serializedCreate retries err, with the Retry-After the failed
// response asked for (zero when it named none).
//
// A 409 is retried on its message alone. The service answers a create on a held id with a 409
// ConflictException too ("Flow already exists"), and retrying that only repeats it, so any 409 not
// saying the item was modified concurrently is left to the caller, which can read the id.
func retryableCreate(err error) (bool, time.Duration) {
	var stop *createStop
	if errors.As(err, &stop) {
		return false, 0
	}
	var after time.Duration
	var f *createFailure
	if errors.As(err, &f) && f.res != nil {
		after, _ = f.res.RetryAfter()
		switch {
		case f.res.Status == http.StatusTooManyRequests:
			return true, after
		case f.res.Status == http.StatusConflict && isModifiedConcurrently(f.res):
			return true, after
		}
	}
	var retry *createRetry
	if errors.As(err, &retry) {
		return true, after
	}
	return isLimitExceeded500(err), after
}

// isModifiedConcurrently matches the 409 whose message reads "The item was modified concurrently;
// please retry.", and no other 409.
func isModifiedConcurrently(res *client.Response) bool {
	msg, _ := res.Body["message"].(string)
	if msg == "" {
		msg = string(res.Raw)
	}
	return strings.Contains(strings.ToLower(msg), "modified concurrently")
}

// isLimitExceeded500 matches the "exceeded the limit of" 500 that concurrent creates of flows and
// slot types produce, and nothing else.
//
// Narrow on purpose, in both directions. A genuine validation failure (a bad flowId, a non-UUID node
// key) must fail fast rather than retry four times. And "exceeded the limit of deployments items" is
// a DIFFERENT thing — a genuine capacity error rather than a concurrency one, and NOT the
// per-environment cap of one it was long assumed to be (the service holds two `production` records for
// example-insurance, measured) — where retrying cannot
// possibly help and would just delay a clear error.
func isLimitExceeded500(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	if !strings.Contains(msg, "exceeded the limit of") {
		return false
	}
	for _, family := range []string{"conversationTrees", "intents", "slots"} {
		if strings.Contains(msg, family) {
			return true
		}
	}
	return false
}
