// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"reflect"

	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// jsonSemanticEquality suppresses a diff on a JSON-string attribute when the prior
// state and the planned config are *semantically* equal — same data, different key
// order or whitespace.
//
// Why this matters here: the SDK returns flow `nodes` with its own key ordering, so an
// imported flow's `nodes_json` is byte-different from the equivalent config even when
// the graph is identical. Because `nodes_json` is ForceNew, that byte diff would make
// Terraform destroy and recreate a LIVE flow purely over formatting (verified on the
// imported example-insurance: all 10 flows semantically identical, all 10 planned for
// replacement). Comparing parsed JSON instead keeps the plan clean.
//
// It only ever *removes* spurious diffs: if the JSON differs semantically, the normal
// (ForceNew) path still runs.
type jsonSemanticEquality struct{}

func (jsonSemanticEquality) Description(_ context.Context) string {
	return "Suppresses the diff when the JSON is semantically equal to the prior state (key order / whitespace insensitive)."
}

func (j jsonSemanticEquality) MarkdownDescription(ctx context.Context) string {
	return j.Description(ctx)
}

func (jsonSemanticEquality) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	// create (no prior state) or value not yet known → leave alone
	if req.StateValue.IsNull() || req.StateValue.ValueString() == "" ||
		req.PlanValue.IsUnknown() || req.PlanValue.IsNull() {
		return
	}
	if req.StateValue.Equal(req.PlanValue) {
		return // already identical
	}
	var a, b any
	if err := json.Unmarshal([]byte(req.StateValue.ValueString()), &a); err != nil {
		return // not parseable JSON → fall through to normal comparison
	}
	if err := json.Unmarshal([]byte(req.PlanValue.ValueString()), &b); err != nil {
		return
	}
	if reflect.DeepEqual(a, b) {
		// semantically the same: keep the state value so no diff (and no ForceNew) is produced
		resp.PlanValue = types.StringValue(req.StateValue.ValueString())
	}
}

// languageCodesSameMembers plans the prior state's list when the configured language_codes holds the
// same codes in another order, so a reorder alone is no change.
//
// Why: Read already treats it as none. resolveFlowLanguageCodes keeps the prior order whenever the
// service's list has the same members, because the service's ordering of languageCodes is unverified,
// and the main language travels in its own field, so the order carries nothing the flow uses. Without
// this modifier the plan disagreed with that. Import adopts the service's order (there is no prior to
// keep), so a configuration listing the same codes in another order planned an in-place update on
// the first plan after the import, and the apply sent a languages PATCH that re-asserted an unchanged
// main language only to reorder the list. Observed through the CLI on loopback.
//
// Planning the prior value here is the same move jsonSemanticEquality makes for nodes_json, and
// Terraform core accepts it: a planned value equal to a non-null prior is valid against a non-null
// config, which is how a provider says the two are equivalent. It only ever removes an order-only
// diff; any change of membership plans as configured.
type languageCodesSameMembers struct{}

func (languageCodesSameMembers) Description(_ context.Context) string {
	return "Suppresses the diff when the list holds the same language codes as the prior state in another order."
}

func (m languageCodesSameMembers) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (languageCodesSameMembers) PlanModifyList(_ context.Context, req planmodifier.ListRequest, resp *planmodifier.ListResponse) {
	// The planned value is the configured one whenever the configuration sets the list; a null or
	// unknown configuration is not a reorder, and is left to UseStateForUnknown and ModifyPlan.
	cfg, ok := knownListStrings(req.ConfigValue)
	if !ok {
		return
	}
	prior, ok := knownListStrings(req.StateValue)
	if !ok || req.PlanValue.Equal(req.StateValue) {
		return
	}
	if sameMembers(cfg, prior) {
		resp.PlanValue = req.StateValue
	}
}

// listRequiresReplace forces resource replacement when a list attribute changes.
// The framework ships RequiresReplace for String but the List helper lives in a
// separate import path across versions; this tiny modifier avoids the churn and
// makes the ForceNew intent explicit for `slot_types`.
type listRequiresReplace struct{}

func (l listRequiresReplace) Description(_ context.Context) string {
	return "Changing this attribute requires the resource to be replaced."
}

func (l listRequiresReplace) MarkdownDescription(ctx context.Context) string {
	return l.Description(ctx)
}

func (l listRequiresReplace) PlanModifyList(_ context.Context, req planmodifier.ListRequest, resp *planmodifier.ListResponse) {
	// CREATE is `req.State.Raw.IsNull()` — the whole prior state object — NOT
	// `req.StateValue.IsNull()`, which this used to test.
	//
	// That distinction was a silent data-loss bug, found by using the provider rather than by
	// reading it. An EXISTING resource whose list attribute was never set also has a null
	// StateValue. So adding `slot_types` to a flow that had none skipped RequiresReplace and
	// planned an in-place update — and flowResource.Update deliberately never sends slot_types,
	// because sending nodes corrupts the build tree. The result: `terraform apply` reported
	// "Modifications complete", wrote the new slots into state, and sent the service nothing.
	// Verified: the flow read back `"slotTypes": null` while state claimed two
	// declarations, and the elicitation that needed them silently escalated every conversation.
	if req.State.Raw.IsNull() {
		return // create: nothing to replace
	}
	if req.Plan.Raw.IsNull() {
		return // destroy: likewise
	}
	if req.PlanValue.IsUnknown() {
		return
	}
	if !req.StateValue.Equal(req.PlanValue) {
		resp.RequiresReplace = true
	}
}
