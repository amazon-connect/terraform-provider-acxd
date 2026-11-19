// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"net/url"
	"sort"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// buildDiffDataSource compares two application builds.
//
// WHY THIS IS THE ONLY PRE-PROMOTION CHECK LEFT. `ValidateFlow` used to exist and no longer does:
// `POST /sdk/flows/{id}/validation` answers with the unmatched-route 403, and `flows.smithy` upstream
// declares only List/Create/Get/Update/Delete; flow validation is not part of the SDK, and build and
// deploy do not fail on an unresolved reference. Nothing else fills the gap: validation,
// validate, publish and preflight on an application all answer 403 too.
//
// So a pipeline cannot gate on VALIDITY through the SDK at all, and that is the intended behavior
// rather than a bug awaiting a fix. `BUILT` does not mean servable, and only the console performs
// cross-resource validation — it shows a warning at build time that the SDK's build response does not
// carry. What a pipeline CAN gate on is CHANGE, which is what this returns.
//
// WHAT THE DIFF SPEAKS IS THE INTERNAL VOCABULARY, not this provider's. `intentId` is a flow id,
// `Trees` are the node graphs inside one, and `bot` is the application — the same facade that makes
// `ds:*` permissions read as Bot/Tree/Intent rather than application/flow. A caller reading
// `modifiedIntents` is reading the list of changed flows.
//
// JSON RATHER THAN A TYPED SCHEMA, deliberately, on the same rule the rest of this provider follows:
// type a contract, pass through a document. The response is a nested change set whose shape is not in
// the mirrored model, and the useful gate is usually "did anything change at all" plus a human
// reading the detail in a pipeline log. `has_changes` covers the first cheaply; the JSON is there for
// anything more specific.
//
// LIVE BEHAVIOR, PROBED RATHER THAN ASSUMED. Three findings shaped the schema:
//
//   - Comparing a build against itself returns every list empty — so `has_changes = false` is a real
//     answer from the service, not an inference of ours.
//   - Omitting or blanking `previousBuildIdentifier` is a 400, which is why it is Required.
//   - A build id that does not exist is a **500**, not a 404 — in either position. So the provider
//     cannot tell a typo from an outage, and the retry loop spends its attempts on a permanent
//     failure. The same service answers GET /builds/{nonexistent} with a proper 404
//     ResourceNotFoundException, so this endpoint is inconsistent with its own neighbors.
//   - The applicationId path parameter is NOT VALIDATED: a nonexistent one returns 200 with the same
//     bytes as the correct call, because the diff resolves from the build ids alone. Access is scoped
//     by x-workspace-id, which is enforced (401 on a bogus one), so nothing crosses a workspace
//     boundary — but a wrong application_id fails silently.
//
// One model defect visible in real output: a change entry can arrive as a bare `{}` — an
// `attachedSlots: [{}]` naming no slot. It counts as a change (it is one) but carries nothing to
// report, which is why `changed_flow_ids` skips entries with no id rather than emitting a blank.
type buildDiffDataSource struct{ c *client.Client }

// NewBuildDiffDataSource returns the data.acxd_application_build_diff factory.
func NewBuildDiffDataSource() datasource.DataSource { return &buildDiffDataSource{} }

type buildDiffDataSourceModel struct {
	WorkspaceID     types.String `tfsdk:"workspace_id"`
	ID              types.String `tfsdk:"id"`
	ApplicationID   types.String `tfsdk:"application_id"`
	BuildID         types.String `tfsdk:"build_id"`
	PreviousBuildID types.String `tfsdk:"previous_build_id"`
	DiffJSON        types.String `tfsdk:"diff_json"`
	HasChanges      types.Bool   `tfsdk:"has_changes"`
	ChangedFlowIDs  []string     `tfsdk:"changed_flow_ids"`
}

func (d *buildDiffDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_application_build_diff"
}

func (d *buildDiffDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The change set between two application builds — an approval gate and " +
			"release-note source for a pipeline.\n\n" +
			"**This is the only pre-promotion check the SDK offers.** A build reaching `BUILT` does not " +
			"mean the application can serve traffic: in the current SDK, reference validation happens at " +
			"the console's **Publish** action rather than at build time, and the SDK does not expose a " +
			"flow-validation operation. So this gates on *what changed*, not on validity — validity is " +
			"what the provider's own plan-time and build-time checks cover.\n\n" +
			"Note the response speaks the service's internal vocabulary: `modifiedIntents` are **flows**, " +
			"`Trees` are the node graphs inside them, and `bot` is the **application**. `changed_flow_ids` " +
			"is provided so the common case needs no JSON parsing.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "`<previous_build_id>..<build_id>`. Present because Terraform expects data sources to have an `id`.",
			},
			"application_id": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "Application that owns both builds (e.g. `acxd_application.assistant.id`).\n\n" +
					"**The service does not validate this value.** A nonexistent application id returns `200` " +
					"with the diff of the two builds anyway — verified byte-identical to the correct call — " +
					"because the diff resolves from the build ids alone. So a typo here is not caught, and " +
					"this attribute should be read as addressing rather than as a guarantee that both builds " +
					"belong to one application. Access is scoped by `workspace_id`, which *is* enforced.",
			},
			"build_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The **candidate** build — usually `acxd_application_build.v.build_id`.",
			},
			"previous_build_id": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "The build to compare against, usually whatever is currently deployed. " +
					"Sent as `previousBuildIdentifier`; omitting or blanking it is a " +
					"`400 ValidationException`, so it is Required rather than defaulted — there is no " +
					"safe guess about which build a reviewer means.\n\n" +
					"**Order matters.** The diff is directional, not symmetric: swapping the two ids " +
					"reports the inverse change set (an attached flow becomes a detached one). Put the " +
					"candidate in `build_id` and the deployed build here.\n\n" +
					"**A build id that does not exist answers `500 InternalServerException`, not `404`** — " +
					"so a typo here surfaces as `failed to create a diff for the application` rather than " +
					"as a not-found. The provider also retries it, because a 5xx is normally transient.",
			},
			"diff_json": schema.StringAttribute{
				Computed: true,
				MarkdownDescription: "The full change set as JSON, shaped " +
					"`{application:{bot:{modifiedIntents:[…], attachedIntents:[…], detachedIntents:[…], " +
					"modifiedSlots:[…], modifiedVariables:[…], modifiedActions:[…], properties:[…], " +
					"settings:[…]}}}`. Kept as a document because this shape is not in the published model.",
			},
			"has_changes": schema.BoolAttribute{
				Computed: true,
				MarkdownDescription: "Whether the diff reports any change at all. The cheap gate: " +
					"`count = data.acxd_application_build_diff.candidate.has_changes ? 1 : 0` on a " +
					"deployment, or a `precondition` that refuses to promote an identical build.",
			},
			"changed_flow_ids": schema.ListAttribute{
				Computed:    true,
				ElementType: types.StringType,
				MarkdownDescription: "Flow ids the diff reports as attached, detached or modified — the " +
					"`intentId` values, de-duplicated and sorted. Enough to drive a review " +
					"comment or a `precondition` without parsing `diff_json`.",
			},
		},
	}
}

func (d *buildDiffDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

func (d *buildDiffDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m buildDiffDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	// Escaped because this one is a QUERY parameter rather than a path segment: a build id that
	// contained an `&` would otherwise silently truncate the value and compare against the wrong
	// build, which is worse than an error.
	// The ids are path segments, escaped so a character in one cannot change which route is called.
	path := "/sdk/applications/" + url.PathEscape(m.ApplicationID.ValueString()) +
		"/builds/" + url.PathEscape(m.BuildID.ValueString()) +
		"/diff?previousBuildIdentifier=" + url.QueryEscape(m.PreviousBuildID.ValueString())

	res, err := c.Do(ctx, "GET", path, nil)
	if err != nil {
		// A data source errors rather than degrading: it has no prior state to protect, and
		// interpolating nulls into a configuration is worse than failing the plan.
		resp.Diagnostics.AddError("Read acxd_application_build_diff data source failed", err.Error())
		return
	}
	if res == nil {
		resp.Diagnostics.AddError("Read acxd_application_build_diff data source failed",
			"GET "+path+" returned neither a response nor an error")
		return
	}

	raw, err := json.Marshal(res.Body)
	if err != nil {
		resp.Diagnostics.AddError("Could not encode the build diff",
			"the service returned a body this provider could not re-encode as JSON: "+err.Error())
		return
	}
	m.ID = types.StringValue(m.PreviousBuildID.ValueString() + ".." + m.BuildID.ValueString())
	m.DiffJSON = types.StringValue(string(raw))
	m.ChangedFlowIDs = changedFlowIDs(res.Body)
	m.HasChanges = types.BoolValue(diffHasChanges(res.Body))
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// diffBot digs out the one object every change list hangs off, or nil.
func diffBot(body map[string]any) map[string]any {
	app, ok := body["application"].(map[string]any)
	if !ok {
		return nil
	}
	bot, _ := app["bot"].(map[string]any)
	return bot
}

// diffHasChanges reports whether ANY change list under `bot` is non-empty.
//
// Written over whatever keys are present rather than over a fixed list of them, because the service
// adds change categories as it grows: a hardcoded list would silently report "no changes" for a
// category added later, which is the one failure a promotion gate must not have. An unrecognized
// non-empty list counts as a change.
func diffHasChanges(body map[string]any) bool {
	for _, v := range diffBot(body) {
		if l, ok := v.([]any); ok && len(l) > 0 {
			return true
		}
	}
	return false
}

// changedFlowIDs collects the flow ids named anywhere in the diff, de-duplicated and SORTED.
//
// Sorted rather than in encounter order, and the distinction is not cosmetic: the walk recurses
// through Go maps, whose iteration order is randomized per run, so encounter order is not an order at
// all. Returning it would hand Terraform a different list on every refresh and churn the plan
// forever. A unit test pins this — it caught exactly that bug here.
//
// `intentId` is the flow id — the internal vocabulary again. Walks the whole document rather than the
// three lists we know about today, for the same reason as diffHasChanges.
func changedFlowIDs(body map[string]any) []string {
	seen := map[string]bool{}
	out := []string{}
	var walk func(any)
	walk = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			if id, ok := t["intentId"].(string); ok && id != "" && !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
			for _, sub := range t {
				walk(sub)
			}
		case []any:
			for _, sub := range t {
				walk(sub)
			}
		}
	}
	walk(body)
	sort.Strings(out)
	return out
}
