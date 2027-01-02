// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

// One attempt at creating a flow, and the only place this provider ever deletes a flow it was not
// asked to destroy.
//
// WHY A FAILED CREATE HAS TO CLEAN UP AT ALL. A `POST /sdk/flows` can fail and still leave a partial
// flow holding the id. The 500 "exceeded the limit of conversationTrees items" that concurrent creates
// produce (see isLimitExceeded500) does it, and so, per the NormalizeNodes note in the client, does a
// validation 400 ("nodes is not in the expected format"). The partial flow then turns the retry, or
// the next apply, into a 409 that names the wrong problem. That cleanup is the reason serializedCreate
// can retry that 500 at all, and it has to survive.
//
// THE DEFECT IT USED TO BE. The cleanup ran after every failed attempt, whatever the error, as an
// unconditional `DELETE /sdk/flows/{flow_id}`. A 409 ConflictException means a flow with that id
// ALREADY EXISTS, so the cleanup deleted somebody's live flow. Verified live, twice over: a
// replacement under `create_before_destroy` got `409 Flow already exists` because the old flow still
// held the id, and the cleanup deleted the old flow; and a second configuration declaring a
// `flow_id` another configuration manages got the same 409 and deleted that flow.
//
// THE RULE. The provider sends DELETE for a flow id only when all four hold:
//
//  1. This provider's own POST for that id failed.
//  2. A GET of that id, made under createRateMu immediately before that same POST, answered 404.
//  3. The failure is one that can leave a partial flow: a 400 (validation; see the NormalizeNodes
//     note), any 5xx, the "exceeded the limit" 500 among them, or no response at all, because the POST
//     may have landed.
//  4. A second GET, after the failure, finds a flow that can only be what that POST left: it holds at
//     least one node, and every node id it holds is one the POST sent. A flow with no nodes is never
//     deleted, because nothing in it shows whose it is; the apply stops and names it instead.
//
// It never deletes after a 409, after any other status, when either check was inconclusive, or when
// the flow under the id holds a node this request did not send, and it never POSTs into an id that is
// held. A held id is reported as `Flow "<id>" already exists`, with
// the remedies, and the flow that holds it is left exactly as it was.
//
// WHAT A 409 ON THE POST MEANS. The status alone does not say. The service answers a create on a held
// id with a 409 ConflictException ("Flow already exists"), and it answers a create that collides with
// other concurrent creates with a 409 ConflictException too, "The item was modified concurrently;
// please retry.", while nothing holds the id: in every such case measured the id read 404 straight
// afterwards, so the failed create left nothing. Of the three such 409s a sandbox test retried, two
// got a 201 for the same body and the third got a 429, which is retried in turn. Reporting every 409
// as a held id told users a transient conflict was somebody else's flow and sent them to import it.
// So a 409 is followed by a GET of the id, whatever its message. A 404 is retried by
// serializedCreate, which starts again by proving the id free; a 200 is reported as held; anything
// else stops the apply. None of the three sends a DELETE.
//
// A held id found after the provider had found it free gets the import remedy only when the flow
// holding it holds nodes and every one of them is a node this create sends, the fingerprint condition
// 4 uses. That flow was made from this configuration, so importing it is the likely fix. Any other
// holder was made by something else, and importing it would put that flow under this configuration.
//
// WHY THE GET RUNS UNDER THE MUTEX. Two acxd_flow resources declaring the same flow_id under one
// provider configuration would otherwise both see 404 before either POSTs, and the loser's 409 would
// arrive on an id it had "proven" free. Holding createRateMu across the check and the POST makes the
// second resource's check see the first one's flow. That holds within ONE PROVIDER CONFIGURATION
// only. createRateMu is a package variable, and Terraform starts a separate plugin process for each
// provider configuration (every `alias`, and every provider block a module declares for itself), so
// two configurations never share it.
//
// WHY AN INCONCLUSIVE CHECK FAILS CLOSED. A GET that answers anything but 200 or 404 (a 403, a 401, a
// network failure after the client's own retries) tells us nothing about the id, and POSTing anyway
// would bring back exactly the guess the old cleanup made. Failing closed costs nothing real: Read
// makes the same GET, so a principal that cannot make it cannot manage the flow anyway.
//
// THE RACE CONDITION 4 CLOSES, stated so nobody mistakes the mutex for a distributed lock. Something
// outside this process can create the same id between our 404 and a POST of ours that then fails with
// a 400, a 5xx or no response. Without condition 4 the cleanup would delete that flow, and a retry
// would re-create the id from this resource's body. The outside creator can be another apply, the
// console, or a second provider configuration in the SAME apply. Two acxd_flow resources that declare
// one flow_id in one workspace under different provider configurations run in different processes, so
// the mutex does not order them, and Terraform's parallel walk sends both creates at once. There the
// simultaneity is the normal case rather than a coincidence, concurrent creates are what produce the
// failures serializedCreate retries, and only the collision, a misconfiguration, stands in the way.
// Whether the service answers a create on a just-taken id with a 409 or with a 500 is unprobed. createRateMu
// serializes this process only, which is all it can do, so condition 4 reads the flow before the
// cleanup DELETE and deletes only one whose node ids all came from this request. That is close to a
// fingerprint: body() runs NormalizeNodes once per Create, and NormalizeNodes gives every non-UUID node
// key and every message without a messageId a fresh random id, so another create's flow holds other
// node ids. What is left is a flow built from a configuration with the same UUID node keys and message
// ids (the same configuration applied twice), which the provider deletes as it would its own leftover.
// A flow holding any node this request did not send, or no node at all, is left alone, and the apply
// stops and names it. The cost is a leftover shell with no nodes, which now needs deleting by hand
// rather than being removed for a retry: positive proof, or no DELETE.

import (
	"context"
	"fmt"
	"time"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

var (
	flowRecheckDelay   = time.Second // vars only so unit tests can shorten them
	flowCleanupTimeout = 30 * time.Second
)

// flowRecheckAttempts is how many times a held id is read again before it is reported as held.
const flowRecheckAttempts = 2

// flowAttempts is what the attempts of one Create know about each other.
type flowAttempts struct {
	n       int  // the attempt being made, from 1
	deleted bool // an earlier attempt sent the cleanup DELETE
}

// flowIDState reports whether a flow holds id, using the same GET Read makes, with the record when
// one does. Anything but a 200 or a 404 is existsUnknown, with the error: a refusal is not evidence
// that the id is free.
func flowIDState(ctx context.Context, c *client.Client, id string) (existence, map[string]any, error) {
	res, err := c.Do(ctx, "GET", "/sdk/flows/"+id, nil)
	if err == nil {
		return existsYes, res.Body, nil
	}
	if res != nil && res.Status == 404 {
		return existsNo, nil, nil
	}
	return existsUnknown, nil, err
}

// createFlowOnce is one create attempt: prove the id free, POST, read the id after a 409, and on a
// failure that can leave a partial flow behind, delete what this POST may have left. Every outcome
// that must end the apply rather than be retried comes back wrapped in *createStop. The rule it
// implements is the file header's.
func createFlowOnce(ctx context.Context, c *client.Client, id string, body map[string]any, at *flowAttempts) error {
	// 1. Prove the id free.
	state, held, gerr := flowIDState(ctx, c, id)
	// A held id is read again before it is believed: right after Terraform's destroy half of a
	// replacement, the delete may not be visible to a GET yet.
	for reread := 0; state == existsYes && reread < flowRecheckAttempts; reread++ {
		select {
		case <-ctx.Done():
			state, gerr = existsUnknown, ctx.Err()
		case <-time.After(flowRecheckDelay):
			state, held, gerr = flowIDState(ctx, c, id)
		}
	}
	switch state {
	case existsYes:
		return &createStop{err: at.held(id, held, body, nil)}
	case existsUnknown:
		if at.deleted {
			// An earlier attempt sent the cleanup DELETE before it returned, so "nothing was
			// deleted" would be false here.
			return &createStop{err: fmt.Errorf("could not check whether flow_id %q is free before "+
				"retrying, so the retry created nothing and deleted nothing further: %w\n\n%s", id, gerr,
				flowRetryCleanupNote)}
		}
		return &createStop{err: fmt.Errorf("could not check whether flow_id %q is free, so nothing "+
			"was created and nothing was deleted: %w", id, gerr)}
	}

	// 2. POST into an id just found free.
	// Without the client's own retry: step 3 reads the id after every 409, and serializedCreate
	// starts again from step 1.
	res, err := c.DoOnce(ctx, "POST", "/sdk/flows", body)
	if err == nil {
		return nil
	}
	err = createFailed(res, err)
	// 3. A 409 does not say whether a flow holds the id (the file header), so read it. Never a DELETE.
	if res != nil && res.Status == 409 {
		return flowConflict(ctx, c, id, body, at, err)
	}
	// 4. Refused before any handler that writes: 401, 403, 404, 429 and the rest of the 4xx range
	// other than 400. Nothing can have been left behind, so there is nothing to delete. A 429 is
	// retried by serializedCreate, and the next attempt proves the id free again before it POSTs.
	if res != nil && res.Status != 400 && res.Status < 500 {
		return err
	}

	// 5. A 400, a 5xx, or no response at all: the POST may have left a partial flow under an id
	// this attempt had just proven free, so the partial flow is ours.
	status := 0
	if res != nil {
		status = res.Status
	}
	tflog.Warn(ctx, "flow create failed after its id was found free; deleting what the failed request may have left", map[string]any{
		"flow_id": id, "attempt": at.n, "status": status,
	})
	// WithoutCancel so an interrupt during the POST still removes the shell; the timeout bounds it.
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flowCleanupTimeout)
	defer cancel()
	// 6. Read what holds the id now, and delete it only if this POST can be all that made it (the file
	// header's condition 4).
	switch left, lerr := flowLeftByPOST(dctx, c, id, body); left {
	case leftNothing:
		// Nothing was left behind, so there is nothing to delete; the "exceeded the limit" 500 is
		// still retried.
		return err
	case leftUnknown:
		return &createStop{err: fmt.Errorf("%w\n\n%s", err, fmt.Sprintf("That failure can leave a "+
			"partial flow holding flow_id %q, and reading what holds the id now also failed, so the "+
			"provider deleted nothing: %v. Check the flow in the console: delete it if it has no steps, "+
			"or import it.", id, lerr))}
	case leftShell:
		return &createStop{err: fmt.Errorf("%w\n\n%s", err, fmt.Sprintf("That failure left a flow "+
			"with no nodes holding flow_id %q. It is most likely this request's own partial flow, but "+
			"nothing in it shows whose it is, so the provider deleted nothing. Check flow %q in the "+
			"console: delete it if it has no steps and apply again, or import it.", id, id))}
	case leftForeign:
		return &createStop{err: fmt.Errorf("%w\n\n%s", err, fmt.Sprintf("A flow holding nodes this "+
			"request did not send now holds flow_id %q. It was created after the provider found the id "+
			"free, by another apply, another provider configuration in this apply, or the console, so "+
			"the provider did not delete it. Import it if this resource should manage it, or give this "+
			"resource a different `flow_id`.", id))}
	}
	dres, derr := c.Do(dctx, "DELETE", "/sdk/flows/"+id, nil)
	at.deleted = true
	if derr != nil && (dres == nil || dres.Status != 404) {
		// The advice goes in as an argument: an error format string ending in punctuation is what
		// staticcheck's ST1005 rejects, and this one is a sentence.
		return &createStop{err: fmt.Errorf("%w\n\n%s", err, fmt.Sprintf("That failure can leave a "+
			"partial flow holding flow_id %q, and deleting it also failed: %v. Check the flow in the "+
			"console: delete it if it has no steps, or import it.", id, derr))}
	}
	// Retried by serializedCreate only if it is the "exceeded the limit" 500, and the next attempt
	// proves the id free again before it POSTs.
	return err
}

// flowConflict decides what a POST's 409 means by reading the id: a 404 is retried, a 200 is a held
// id, and a GET that answers neither stops the apply. It never deletes anything.
func flowConflict(ctx context.Context, c *client.Client, id string, body map[string]any, at *flowAttempts, err error) error {
	res, gerr := c.Do(ctx, "GET", "/sdk/flows/"+id, nil)
	switch {
	case gerr == nil:
		return &createStop{err: at.held(id, res.Body, body, err)}
	case res != nil && res.Status == 404:
		tflog.Debug(ctx, "flow create got a 409, but no flow holds the id; retrying", map[string]any{
			"flow_id": id, "attempt": at.n,
		})
		msg := fmt.Sprintf("No flow held flow_id %q when the provider read it straight after that "+
			"conflict, so it sent no DELETE.", id)
		if at.deleted {
			// An exhausted retry ends on this text, and an earlier attempt sent the cleanup DELETE.
			msg = fmt.Sprintf("No flow held flow_id %q when the provider read it straight after that "+
				"conflict, so it sent no further DELETE. %s", id, flowRetryCleanupNote)
		}
		return &createRetry{err: fmt.Errorf("%w\n\n%s", err, msg)}
	}
	msg := fmt.Sprintf("Reading flow_id %q to tell whether a flow holds it also failed (%v), so the "+
		"provider stopped without retrying and deleted nothing.", id, gerr)
	if at.deleted {
		msg = fmt.Sprintf("Reading flow_id %q to tell whether a flow holds it also failed (%v), so the "+
			"provider stopped without retrying and deleted nothing further. %s", id, gerr, flowRetryCleanupNote)
	}
	return &createStop{err: fmt.Errorf("%w\n\n%s", err, msg)}
}

// held is the error for flow_id found held, by the check before a POST (cause nil) or by the read
// after a POST's 409 (cause that 409). record is what the GET returned, and body what this Create
// sends.
func (at *flowAttempts) held(id string, record, body map[string]any, cause error) *flowExistsError {
	e := &flowExistsError{id: id, cause: cause, deleted: at.deleted, sawFree: cause != nil || at.n > 1}
	if e.sawFree {
		left, _ := flowHeldBy(record, body)
		e.own = left == leftOurs
	}
	return e
}

// flowLeftover is what holds a flow id after a failed POST, as flowLeftByPOST reads it.
type flowLeftover int

const (
	leftUnknown flowLeftover = iota // the read failed, or the record is not a flow it can judge
	leftNothing                     // no flow holds the id
	leftOurs                        // the flow holds nodes, and every node id is one the POST sent
	leftShell                       // the flow holds no nodes, so nothing shows whose it is
	leftForeign                     // the flow holds a node the POST did not send
)

// flowLeftByPOST reads the flow holding id after a failed POST and reports what holds it, with the
// error when the GET does not answer 200 or 404 or the record's nodes are not a node map.
func flowLeftByPOST(ctx context.Context, c *client.Client, id string, body map[string]any) (flowLeftover, error) {
	res, err := c.Do(ctx, "GET", "/sdk/flows/"+id, nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			return leftNothing, nil
		}
		return leftUnknown, err
	}
	return flowHeldBy(res.Body, body)
}

// flowHeldBy judges a flow record that holds the id against the body this Create sends.
func flowHeldBy(record, body map[string]any) (flowLeftover, error) {
	sent, _ := body["nodes"].(map[string]any)
	var held map[string]any
	switch v := record["nodes"].(type) {
	case nil:
		return leftShell, nil
	case map[string]any:
		held = v
	default:
		return leftUnknown, fmt.Errorf("the flow record's nodes are a %T, not a node map", v)
	}
	if len(held) == 0 {
		return leftShell, nil
	}
	for nodeID := range held {
		if _, ok := sent[nodeID]; !ok {
			return leftForeign, nil
		}
	}
	return leftOurs, nil
}

// flowExistsError is a create that found its flow_id held, either by the check before the POST or
// by the read after the POST's 409.
type flowExistsError struct {
	id      string
	cause   error // the POST's 409, when the read after it found the id held
	sawFree bool  // the provider had found the id free earlier in this Create, so the holder is new
	deleted bool  // an earlier attempt in this Create sent the cleanup DELETE
	own     bool  // the holder holds nodes, and every one of them is a node this Create sends
}

func (e *flowExistsError) Error() string {
	if e.cause != nil {
		return e.cause.Error()
	}
	return fmt.Sprintf("a flow with flow_id %q already exists", e.id)
}

func (e *flowExistsError) Unwrap() error { return e.cause }

// flowRetryCleanupNote is what a diagnostic from a retried create says about the earlier attempt.
// That attempt sent a DELETE, so no message on this path may claim that nothing was deleted.
const flowRetryCleanupNote = "An earlier attempt in this apply failed in a way that can leave a " +
	"partial flow, and the provider deleted what that attempt may have left under this id before " +
	"retrying."

// detail renders the diagnostic for the way the id was found held: on a retry after this apply's
// own cleanup, after the provider had found the id free (by a retry's check, or by the read after the
// POST's 409), or by the first check.
//
// The cleanup case is tested first, deliberately. The other texts say the provider deleted nothing,
// which stops being true once an earlier attempt has sent the cleanup DELETE, and then the likeliest
// holder of the id is that attempt's own leftover rather than another apply. Importing a leftover
// would adopt an empty shell into state, so that text says to look for one first.
//
// A holder that appeared after the id was found free gets the import remedy only when it is plausibly
// this configuration's own flow (the file header). Telling anyone else to import it is what made a
// 409 from concurrent creates read as advice to adopt somebody else's flow.
func (e *flowExistsError) detail(workspace string) string {
	lead := ""
	if e.cause != nil {
		lead = "ACXD refused the create: " + e.cause.Error() + "\n\n"
	}
	switch {
	case e.deleted:
		return lead + fmt.Sprintf("An earlier attempt in this apply failed in a way that can leave a "+
			"partial flow, and the provider removed what that attempt may have left under flow_id %q "+
			"before retrying. A flow holds the id again, either because that removal is not visible yet "+
			"or because another apply, another provider configuration in this apply, or the console "+
			"created a flow with this id meanwhile, so the provider deleted nothing further. Check flow "+
			"%q in workspace %q in the console: if it is an empty leftover, delete it and apply again; "+
			"otherwise import it, or give this resource a different `flow_id`.", e.id, e.id, workspace)
	case e.sawFree && e.own:
		return lead + fmt.Sprintf("A flow with flow_id %q appeared in workspace %q after the provider "+
			"had found the id free. Every node it holds is one this configuration sends, so it was most "+
			"likely made from this configuration, by another apply of it. The provider deleted nothing.\n\n",
			e.id, workspace) + flowImportRemedy(e.id)
	case e.sawFree:
		return lead + fmt.Sprintf("A flow with flow_id %q appeared in workspace %q after the provider "+
			"had found the id free, most likely created by another apply, by another provider "+
			"configuration in this apply, or in the console. It does not hold the nodes this "+
			"configuration sends, so it is not this configuration's flow, and the provider deleted "+
			"nothing. Give this resource a different `flow_id`, or remove that flow where it was made "+
			"and apply again.", e.id, workspace)
	default:
		return fmt.Sprintf("ACXD already has a flow with flow_id %q in workspace %q, so the provider "+
			"did not send the create. The existing flow was not changed and nothing was deleted.\n\n",
			e.id, workspace) + flowExistsRemedies(e.id)
	}
}

// flowExistsRemedies is the part of the first check's held-id diagnostic that says what to do about
// it.
//
// The first remedy names the dependent resource as well as this one, because `create_before_destroy`
// does not have to be written on the flow to apply to it. Terraform applies it to every resource that
// a `create_before_destroy` resource depends on, and records it in state, so an acxd_application
// carrying it passes it to every flow in its flow_ids. Verified with Terraform 1.15.6 on loopback: a
// flow with no lifecycle block, referenced by a flow that sets it, planned its nodes_json edit as
// create-before-destroy and was refused here. Removing the setting from the dependent made the same
// edit destroy first and succeed.
func flowExistsRemedies(id string) string {
	return "A flow's id is its key in the workspace, so a second flow cannot be created beside the " +
		"first. The usual causes:\n\n" +
		"  - This create is the first half of a replacement under `create_before_destroy`. The new flow " +
		"needs the id the old one still holds, so that ordering cannot work for acxd_flow unless the " +
		"replacement also changes `flow_id` or `workspace_id`. The setting need not be on this resource: " +
		"Terraform also applies `create_before_destroy` to every resource that a resource setting it " +
		"depends on, such as the flows an `acxd_application` with it lists. Remove " +
		"`create_before_destroy` from this resource, or from the resource that depends on this flow and " +
		"sets it: Terraform then destroys the old flow first, and the flow is absent until the new one is " +
		"created.\n" +
		"  - Another configuration, or the console, already has a flow with this id. " + flowImportRemedy(id)
}

// flowImportRemedy tells the user how to bring an existing flow under this resource instead.
func flowImportRemedy(id string) string {
	return "If this configuration should manage that flow, import it instead of creating it, with " +
		fmt.Sprintf("`terraform import <this resource's address> %s` or an `import` block with "+
			"`id = %s`. Otherwise give this resource a different `flow_id`.", id, hclQuote(id))
}
