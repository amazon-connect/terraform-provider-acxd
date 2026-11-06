// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

// liveSyncScriptBuildResource cuts an immutable build of a live sync script.
//
// The same shape as `acxd_application_build`, and for the same reasons: a build is an ACTION modelled
// as a resource, keyed on a `content_hash` the caller computes, because Terraform has no first-class
// way to say "run this again when that changed". Every attribute is ForceNew — there is no
// UpdateLiveSyncScriptBuild, so a change means a new build.
//
// `language_codes` or `language_settings` (the API's `languageSettings`, in its shorthand and full
// spellings) IS EFFECTIVELY REQUIRED, and this is the finding that matters most here. The
// model marks it Optional, and a build without it is created happily — then the deployment fails:
//
//	POST …/deployments -> 400 "This build has no language settings, so no language can be deployed
//	                      from it. Supply languageSettings when creating the build and deploy that
//	                      build instead."
//
// So an Optional attribute silently produces an undeployable artifact, and the error arrives one
// resource later. It stays Optional here because the service accepts its absence and a build may be
// cut for its own sake, but the schema says plainly what omitting it costs, and
// `acxd_live_sync_script_deployment` repeats the warning where the failure actually lands.
//
// Builds reach a terminal state fast — PENDING to BUILT inside a few seconds when measured, far
// quicker than an application build, which scales with flow count. It is still polled, because "fast
// today" is not a contract.

import (
	"context"
	"time"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type liveSyncBuildModel struct {
	ID               types.String   `tfsdk:"id"`
	WorkspaceID      types.String   `tfsdk:"workspace_id"`
	LiveSyncScriptID types.String   `tfsdk:"live_sync_script_id"`
	BuildID          types.String   `tfsdk:"build_id"`
	ContentHash      types.String   `tfsdk:"content_hash"`
	Description      types.String   `tfsdk:"description"`
	LanguageCodes    []types.String `tfsdk:"language_codes"`
	// Added in v0.7.0: the SDK's full per-language shape. language_codes is the shorthand for codes only.
	LanguageSettings []buildLanguageSettingModel `tfsdk:"language_settings"`
	Status           types.String                `tfsdk:"status"`
	CreatedAt        types.String                `tfsdk:"created_at"`

	Timeouts *timeoutsCreateModel `tfsdk:"timeouts"`
}

type liveSyncScriptBuildResource struct{ c *client.Client }

// NewLiveSyncScriptBuildResource returns the acxd_live_sync_script_build factory.
func NewLiveSyncScriptBuildResource() resource.Resource { return &liveSyncScriptBuildResource{} }

func (r *liveSyncScriptBuildResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_live_sync_script_build"
}

func (r *liveSyncScriptBuildResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "An immutable build of an `acxd_live_sync_script`. Keyed on `content_hash`: " +
			"change it to cut a new build.\n\n" +
			"**Set `language_codes` or `language_settings`.** Both are Optional at the API and a build without " +
			"either is created happily — but it cannot then be deployed: `acxd_live_sync_script_deployment` " +
			"fails with *\"This build has no language settings, so no language can be deployed from it.\"* An " +
			"omitted value therefore produces an undeployable build and an error one resource later.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Same as `build_id`.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"live_sync_script_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Script this build is cut from (e.g. `acxd_live_sync_script.tour.id`). ForceNew.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"content_hash": schema.StringAttribute{
				Required: true,
				// The same trigger acxd_application_build uses. Hash the STEPS, not just the name:
				// hashing metadata alone means editing the script cuts no build, and the deployment
				// keeps serving the old one — the self-inflicted version of the staleness hazard this
				// provider warns about elsewhere.
				MarkdownDescription: "Hash of whatever should trigger a rebuild. Include the script's " +
					"`steps`: hashing only its name or description means editing a step cuts no new build, " +
					"and the deployment goes on serving the old one. ForceNew.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"description": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Build description, up to 200 printable ASCII characters. ForceNew.",
				Validators:          []validator.String{stringMaxLen(200)},
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"language_codes": schema.ListAttribute{
				Optional:    true,
				ElementType: types.StringType,
				// THE SHORTHAND. The API member is `languageSettings`, a list of objects, and what it decides for
				// a build is which languages can be deployed from it, which is what a list of codes says. It is
				// kept for exactly that case. A language that needs a voice, a project id or the Lex 3P ASR switch
				// uses `language_settings` below, which carries the whole object (added in v0.7.0 after the same
				// gap was found in the CloudFormation resource, where a flat code list could not carry them).
				MarkdownDescription: "Languages this build can serve, e.g. `[\"en-US\"]`. Sent as the API's " +
					"`languageSettings`. **Effectively required** (this or `language_settings`): a build without " +
					"either cannot be deployed. Mutually exclusive with `language_settings`, which is the form to " +
					"use when a language needs a voice, a project id or the Lex 3P ASR switch. ForceNew.",
				PlanModifiers: []planmodifier.List{listRequiresReplace{}},
			},
			"language_settings": buildLanguageSettingsAttribute("**Effectively required** (this or `language_codes`): a build without either cannot be deployed."),
			"status": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Terminal build status, normally `BUILT`.",
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Server creation timestamp.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"build_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Server build id (UUID). Pass this to `acxd_live_sync_script_deployment.build_id`.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"timeouts": timeoutsCreateSchema("5m"),
		},
	}
}

var _ resource.ResourceWithValidateConfig = &liveSyncScriptBuildResource{}

// ValidateConfig refuses `language_codes` and `language_settings` together.
func (r *liveSyncScriptBuildResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	validateBuildLanguageSpelling(ctx, req.Config, &resp.Diagnostics)
}

func (r *liveSyncScriptBuildResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

func (r *liveSyncScriptBuildResource) collection(m *liveSyncBuildModel) string {
	return "/sdk/live-sync-scripts/" + m.LiveSyncScriptID.ValueString() + "/builds"
}

func (r *liveSyncScriptBuildResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m liveSyncBuildModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body := map[string]any{}
	putIfSet(body, "description", m.Description)
	if ls := buildLanguageSettingsBody(m.LanguageCodes, m.LanguageSettings); ls != nil {
		body["languageSettings"] = ls
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "POST", r.collection(&m), body)
	if err != nil {
		resp.Diagnostics.AddError("Create live_sync_script_build failed", err.Error())
		return
	}
	id := firstString(res.Body, "buildId")
	if id == "" {
		resp.Diagnostics.AddError("Create live_sync_script_build failed",
			"the service returned no buildId, so there is nothing to track")
		return
	}
	m.BuildID = types.StringValue(id)
	m.ID = m.BuildID
	m.Status = sdkString(res.Body["status"])
	m.CreatedAt = sdkTimestampToString(res.Body["createdAt"])

	// Poll to a terminal state. A build that is still PENDING when the apply returns would let a
	// deployment reference an artifact that does not exist yet.
	status, err := r.waitForTerminal(ctx, c, &m, timeoutCreate(m.Timeouts, 5*time.Minute))
	if err != nil {
		resp.Diagnostics.AddError("live_sync_script_build did not reach a terminal state", err.Error())
		return
	}
	if status != "" {
		m.Status = types.StringValue(status)
	}
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	// State is written even when the build did not succeed, so the record is tracked rather than
	// orphaned: Terraform marks a resource whose create returned an error as tainted, and the next
	// apply replaces it.
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	// waitForTerminal returns any non-PENDING status with a nil error, and after its budget it
	// returns the last status (still PENDING) with a nil error too. Only BUILT is success, the same
	// rule acxd_build applies; anything else used to be written to state while the apply reported
	// success, letting a deployment reference an artifact that failed or does not exist yet. Found by
	// the CSE security scan (SEC-54BADE3FBF0A465DAE6052AE82CCEBC5).
	if status != "BUILT" {
		shown := status
		if shown == "" {
			shown = "(no status reported)"
		}
		resp.Diagnostics.AddError("live_sync_script_build did not succeed",
			"Build "+id+" ended in status "+shown+", not BUILT. A still-PENDING build means it did not "+
				"finish within the create timeout; raise `timeouts.create` if builds are slow. The next "+
				"apply replaces it.")
	}
}

// waitForTerminal polls GetLiveSyncScriptBuild until the status stops being PENDING.
func (r *liveSyncScriptBuildResource) waitForTerminal(ctx context.Context, c *client.Client, m *liveSyncBuildModel, budget time.Duration) (string, error) {
	deadline := time.Now().Add(budget)
	last := m.Status.ValueString()
	for {
		res, err := c.Do(ctx, "GET", r.collection(m)+"/"+m.BuildID.ValueString(), nil)
		if err == nil && res != nil {
			if s := firstString(res.Body, "status"); s != "" {
				last = s
				if s != "PENDING" {
					return s, nil
				}
			}
		}
		if time.Now().After(deadline) {
			// Returning the last status rather than nothing: "still PENDING after 5m" is actionable
			// where a bare timeout is not.
			return last, nil
		}
		select {
		case <-ctx.Done():
			return last, ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

func (r *liveSyncScriptBuildResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m liveSyncBuildModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", r.collection(&m)+"/"+m.BuildID.ValueString(), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.State.RemoveResource(ctx)
			return
		}
		if isAuthDenial(res, err) {
			authDenialError(&resp.Diagnostics, "live_sync_script_build "+m.BuildID.ValueString(), err)
			return
		}
		resp.Diagnostics.AddError("Read live_sync_script_build failed", err.Error())
		return
	}
	m.ID = m.BuildID
	m.Status = refreshOptionalString(m.Status, res.Body["status"])
	if ts := sdkTimestampToString(res.Body["createdAt"]); !ts.IsNull() {
		m.CreatedAt = ts
	}
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// Update is unreachable: every attribute is ForceNew because there is no UpdateLiveSyncScriptBuild.
// Kept explicit so a schema change that drops a RequiresReplace fails loudly instead of silently
// doing nothing, which is what acxd_application_build does.
func (r *liveSyncScriptBuildResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Unexpected live sync script build update",
		"builds are immutable and every attribute is ForceNew, so reaching Update is a provider bug. "+
			"Change content_hash to cut a new build.")
}

// ImportState accepts `liveSyncScriptId/buildId`, mirroring acxd_application_build. Added for
// consistency: every other resource in this provider is importable, and a build that could not be
// adopted would be the only one a caller had to recreate to bring under management.
func (r *liveSyncScriptBuildResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	scriptID, buildID, err := splitTwoPartID(req.ID, "liveSyncScriptId", "buildId")
	if err != nil {
		resp.Diagnostics.AddError("Invalid live sync script build import id", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("live_sync_script_id"), scriptID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("build_id"), buildID)...)
	// `id` mirrors build_id, as Create sets both. A null Computed id makes the next plan say
	// "known after apply", which is itself a diff.
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), buildID)...)
}

// Delete forgets the build. There is no DeleteLiveSyncScriptBuild in the model, so nothing is called:
// the record stays server-side and only leaves Terraform's state. Said out loud because a silent
// no-op delete is otherwise indistinguishable from one that worked.
func (r *liveSyncScriptBuildResource) Delete(_ context.Context, _ resource.DeleteRequest, _ *resource.DeleteResponse) {
}
