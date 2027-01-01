// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

// liveSyncScriptDeploymentResource points a live sync script's build at an environment.
//
// The sibling of `acxd_application_deployment`, with the same two hard-won rules:
//
//  1. A `build_id` change PATCHES IN PLACE rather than replacing, so whatever is serving keeps serving
//     across a promotion. `live_sync_script_id` and `environment` are ForceNew, and Delete really
//     deletes.
//  2. The PATCH SENDS THE WHOLE BODY. A partial one is not a validation error, it is a 500 — measured:
//
//     PATCH {"buildIdentifier": "…"}                                      -> 500 "Failed to update Live Sync script deployment."
//     PATCH {"buildIdentifier", "environment", "languageCodes"}           -> 200
//
//     which is the third domain here to behave that way (slot types demand `values`, knowledge-base
//     articles answer 500 for a partial body). So deployBody always sends everything.
//
// AND ITS OWN TRAP, INHERITED FROM THE BUILD: the build must have been created with language settings.
// Deploying one that was not is refused with "This build has no language settings, so no language can
// be deployed from it" — an error that names the deployment while the mistake is one resource
// upstream, on `acxd_live_sync_script_build.language_codes` (or `.language_settings`).
//
// Drift on `build_id` is refreshed UNCONDITIONALLY, deliberately, and not by accident: this provider
// shipped the application deployment with that refresh guarded on null, which meant a deployment
// re-pointed outside Terraform produced no diff at all. That bug is not being recreated here.

import (
	"context"
	"fmt"
	"time"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"strings"
)

type liveSyncDeploymentModel struct {
	ID               types.String   `tfsdk:"id"`
	WorkspaceID      types.String   `tfsdk:"workspace_id"`
	LiveSyncScriptID types.String   `tfsdk:"live_sync_script_id"`
	BuildID          types.String   `tfsdk:"build_id"`
	Environment      types.String   `tfsdk:"environment"`
	Description      types.String   `tfsdk:"description"`
	LanguageCodes    []types.String `tfsdk:"language_codes"`
	AnalyticsTags    []types.String `tfsdk:"analytics_tags"`
	Status           types.String   `tfsdk:"status"`
}

type liveSyncScriptDeploymentResource struct{ c *client.Client }

// NewLiveSyncScriptDeploymentResource returns the acxd_live_sync_script_deployment factory.
func NewLiveSyncScriptDeploymentResource() resource.Resource {
	return &liveSyncScriptDeploymentResource{}
}

func (r *liveSyncScriptDeploymentResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_live_sync_script_deployment"
}

func (r *liveSyncScriptDeploymentResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Deploys an `acxd_live_sync_script_build` to an environment.\n\n" +
			"Changing `build_id` **patches the deployment in place**, so a promotion does not tear down " +
			"what is serving. `live_sync_script_id` and `environment` are ForceNew, and destroy really " +
			"deletes.\n\n" +
			"**The build must carry `language_codes` or `language_settings`.** Deploying one that does not is refused with " +
			"*\"This build has no language settings, so no language can be deployed from it\"* — an error " +
			"that names this resource while the fix belongs to `acxd_live_sync_script_build`.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Server deployment id (UUID). Import id is `liveSyncScriptId/deploymentId`.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"live_sync_script_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Script being deployed. ForceNew: the deployment lives under one script and its path needs both halves.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"build_id": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "Build to deploy (e.g. `acxd_live_sync_script_build.v.build_id`). " +
					"Changing it PATCHes the existing deployment in place.",
			},
			"environment": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "One of `development`, `qa`, `staging`, `production` — checked at plan " +
					"time. Note the spelling is `production`, not `prod`. ForceNew: a different environment is a " +
					"different deployment record.",
				Validators:    []validator.String{stringOneOf(deploymentEnvironments...)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"description": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Deployment description, up to 200 printable ASCII characters. Omit it to leave the current one alone. The API ignores a request to clear it, so `\"\"` on a deployment that has one fails at plan time.",
				Validators:          []validator.String{stringMaxLen(200)},
				PlanModifiers:       []planmodifier.String{nullOnCreate(), stringplanmodifier.UseStateForUnknown()},
			},
			"language_codes": schema.ListAttribute{
				Optional:    true,
				ElementType: types.StringType,
				MarkdownDescription: "Languages this deployment serves, e.g. `[\"en-US\"]`. Must be a subset of " +
					"the ones the build was created with.",
			},
			"analytics_tags": schema.ListAttribute{
				Optional:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "Analytics tag names to attach to traffic from this deployment.",
			},
			"status": schema.StringAttribute{
				Computed: true,
				MarkdownDescription: "Deployment status as reported by the service — `scheduled` on a fresh " +
					"deployment.",
			},
		},
	}
}

func (r *liveSyncScriptDeploymentResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

func (r *liveSyncScriptDeploymentResource) collection(m *liveSyncDeploymentModel) string {
	return "/sdk/live-sync-scripts/" + m.LiveSyncScriptID.ValueString() + "/deployments"
}

// deployBody always sends every field, because a partial PATCH is a 500 rather than a 400. Kept as one
// function so create and update cannot drift apart — which is the mistake that would reintroduce the
// 500 the hard way.
func (m *liveSyncDeploymentModel) deployBody() map[string]any {
	out := map[string]any{
		"buildIdentifier": m.BuildID.ValueString(),
		"environment":     m.Environment.ValueString(),
		"languageCodes":   m.langs(),
		// Sent even when empty: the probe that established the working PATCH shape included it, and an
		// omitted list is one more difference from a body known to return 200.
		"analyticsTags": tagLabelObjects(tfStringsOrEmpty(m.AnalyticsTags)), // AnalyticsTagReference objects, like step tags
	}
	putIfSet(out, "description", m.Description)
	return out
}

// langs defaults to en-US, matching what the API does when the list is absent. Made explicit so the
// body sent is the body meant, rather than relying on a server-side default that could change.
func (m *liveSyncDeploymentModel) langs() []any {
	if codes := tfStrings(m.LanguageCodes); len(codes) > 0 {
		return codes
	}
	return []any{"en-US"}
}

// tfStringsOrEmpty is tfStrings but returns an empty list rather than nil, so the key is present in
// the JSON body instead of being omitted.
func tfStringsOrEmpty(in []types.String) []any {
	if out := tfStrings(in); out != nil {
		return out
	}
	return []any{}
}

func (r *liveSyncScriptDeploymentResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m liveSyncDeploymentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "POST", r.collection(&m), m.deployBody())
	if err != nil {
		// The build-has-no-languages refusal names this resource while the fix is upstream, so say so
		// rather than passing the raw message through.
		if strings.Contains(err.Error(), "no language settings") {
			resp.Diagnostics.AddError("Create live_sync_script_deployment failed: the build has no languages",
				"The service refuses to deploy a build that was created without language settings:\n\n  "+
					err.Error()+"\n\nSet `language_codes` (or `language_settings`) on the `acxd_live_sync_script_build` this "+
					"deployment references, which cuts a new build, and deploy that one. The build's languages are "+
					"Optional at the API but effectively required to deploy.")
			return
		}
		resp.Diagnostics.AddError("Create live_sync_script_deployment failed", err.Error())
		return
	}
	id := firstString(res.Body, "deploymentId")
	if id == "" {
		resp.Diagnostics.AddError("Create live_sync_script_deployment failed",
			"the service returned no deploymentId, so there is nothing to track")
		return
	}
	m.ID = types.StringValue(id)
	m.Status = sdkString(firstStringAny(res.Body, "deploymentStatus", "status"))
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)

	// Poll to a terminal state, the same discipline acxd_live_sync_script_build applies and this
	// resource shipped without: a fresh deployment is `scheduled`, and the service can flip it to
	// `failed` seconds AFTER the apply has returned green — measured live (any script whose steps
	// carry a `trigger` does exactly that, silently). Returning at `scheduled` reports success for
	// a deployment that never happened.
	status := r.waitForTerminal(ctx, c, &m, liveSyncDeploymentWait)
	if status != "" {
		m.Status = types.StringValue(status)
	}
	// State is written even on failure so the resource is tracked (and replaced on the next
	// apply) rather than orphaned.
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	if status != "deployed" && status != "failed" {
		resp.Diagnostics.AddError("live_sync_script_deployment did not finish", liveSyncNotFinished(id, status))
		return
	}
	if status == "failed" {
		resp.Diagnostics.AddError("live_sync_script_deployment ended failed",
			"Deployment "+id+" reached deploymentStatus \"failed\". The deployment record carries "+
				"no failure reason (service limitation). A cause seen before: a script step with a "+
				"`trigger` block has failed at deploy time while trigger-less scripts deployed "+
				"fine. If this script's steps use triggers, check that first.")
	}
}

// liveSyncDeploymentWait is how long a create or update waits for the deployment to finish. A var
// only so unit tests can shorten it.
var liveSyncDeploymentWait = 5 * time.Minute

// liveSyncNotFinished explains a deployment that was still in a transitional status when the wait
// ran out. That used to be reported as success, so an apply could report a deployment that never
// happened. Found by the CSE security scan.
func liveSyncNotFinished(id, status string) string {
	return fmt.Sprintf("Deployment %s was still %q after %s, so the provider cannot report it deployed. "+
		"State records it, so the next apply sees it again. It may still finish, or fail: check it in "+
		"the console, then apply again.", id, status, liveSyncDeploymentWait)
}

// waitForTerminal polls the deployment until deploymentStatus leaves `scheduled` (or any other
// transitional value), returning the last status seen when the budget runs out — "still scheduled
// after 5m" is actionable where a bare timeout is not.
func (r *liveSyncScriptDeploymentResource) waitForTerminal(ctx context.Context, c *client.Client, m *liveSyncDeploymentModel, budget time.Duration) string {
	deadline := time.Now().Add(budget)
	last := m.Status.ValueString()
	for {
		if last == "deployed" || last == "failed" {
			return last
		}
		if time.Now().After(deadline) {
			return last
		}
		select {
		case <-ctx.Done():
			return last
		case <-time.After(3 * time.Second):
		}
		if res, err := c.Do(ctx, "GET", r.collection(m)+"/"+m.ID.ValueString(), nil); err == nil && res != nil {
			if s := sdkString(firstStringAny(res.Body, "deploymentStatus", "status")); !s.IsNull() && s.ValueString() != "" {
				last = s.ValueString()
			}
		}
	}
}

// firstStringAny returns the first present value among keys, as an `any`, for feeding sdkString.
func firstStringAny(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return v
		}
	}
	return nil
}

func (r *liveSyncScriptDeploymentResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m liveSyncDeploymentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", r.collection(&m)+"/"+m.ID.ValueString(), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.State.RemoveResource(ctx)
			return
		}
		if isAuthDenial(res, err) {
			authDenialError(&resp.Diagnostics, "live_sync_script_deployment "+m.ID.ValueString(), err)
			return
		}
		resp.Diagnostics.AddError("Read live_sync_script_deployment failed", err.Error())
		return
	}
	// UNCONDITIONAL, and the comment matters more than the line: the application deployment guarded
	// this on null and so never noticed a deployment re-pointed outside Terraform. `build_id` is
	// Required, so a config always supplies one and a differing server value is drift by definition.
	if v := firstString(res.Body, "buildId", "buildIdentifier"); v != "" {
		m.BuildID = types.StringValue(v)
	}
	m.Status = refreshOptionalString(m.Status, firstStringAny(res.Body, "deploymentStatus", "status"))
	// `environment` is ForceNew, so an out-of-band change is not something to quietly adopt into
	// state — hydrated only when absent, which is the import case.
	if m.Environment.IsNull() || m.Environment.ValueString() == "" {
		if v := firstString(res.Body, "environment"); v != "" {
			m.Environment = types.StringValue(v)
		}
	}
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// ModifyPlan refuses the one change the service would acknowledge and ignore.
func (r *liveSyncScriptDeploymentResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	refuseIgnoredClear(ctx, req, &resp.Diagnostics, "description", "deployment", "", "live_sync_script_id", "environment", "workspace_id")
}

func (r *liveSyncScriptDeploymentResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m liveSyncDeploymentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var prior liveSyncDeploymentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "PATCH", r.collection(&m)+"/"+prior.ID.ValueString(), m.deployBody())
	if err != nil {
		resp.Diagnostics.AddError("Update live_sync_script_deployment failed", err.Error())
		return
	}
	m.ID = prior.ID
	m.Status = sdkString(firstStringAny(res.Body, "deploymentStatus", "status"))
	if m.Status.IsNull() {
		m.Status = prior.Status
	}
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	// A PATCH re-deploys, so the update passes through `scheduled` exactly like a create and can
	// fail just as silently after returning. Same poll, same reason.
	status := r.waitForTerminal(ctx, c, &m, liveSyncDeploymentWait)
	if status != "" {
		m.Status = types.StringValue(status)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	if status != "deployed" && status != "failed" {
		resp.Diagnostics.AddError("live_sync_script_deployment update did not finish",
			liveSyncNotFinished(prior.ID.ValueString(), status))
		return
	}
	if status == "failed" {
		resp.Diagnostics.AddError("live_sync_script_deployment update ended failed",
			"Deployment "+prior.ID.ValueString()+" reached deploymentStatus \"failed\" after the "+
				"PATCH. The record carries no failure reason (service limitation); the previously "+
				"serving build may have been disrupted — verify and re-deploy a known-good build.")
	}
}

func (r *liveSyncScriptDeploymentResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m liveSyncDeploymentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	if res, err := c.Do(ctx, "DELETE", r.collection(&m)+"/"+m.ID.ValueString(), nil); err != nil {
		if res == nil || res.Status != 404 {
			resp.Diagnostics.AddError("Delete live_sync_script_deployment failed", err.Error())
		}
	}
}

// ImportState accepts `liveSyncScriptId/deploymentId`. Both halves are UUIDs, so a plain split is
// safe here — unlike the knowledge-base document, whose id is an S3 key and may contain slashes.
func (r *liveSyncScriptDeploymentResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	scriptID, depID, ok := strings.Cut(req.ID, "/")
	if !ok || scriptID == "" || depID == "" {
		resp.Diagnostics.AddError("Invalid import id",
			"Expected \"liveSyncScriptId/deploymentId\", got "+req.ID)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("live_sync_script_id"), scriptID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), depID)...)
}
