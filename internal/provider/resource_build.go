// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"time"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// buildResource models CreateApplicationBuild as state.
//
// It is keyed on a `triggers.content` string the caller wires to a content hash
// of the app's flows+config; when that changes, `triggers` change forces a new
// build (RequiresReplace). Create polls GetApplicationBuild to BUILT/FAILED.
type buildResource struct{ c *client.Client }

func NewBuildResource() resource.Resource { return &buildResource{} }

type buildModel struct {
	ID            types.String `tfsdk:"id"`
	WorkspaceID   types.String `tfsdk:"workspace_id"`
	ApplicationID types.String `tfsdk:"application_id"`
	Version       types.String `tfsdk:"version"`
	ContentHash   types.String `tfsdk:"content_hash"`
	BuildID       types.String `tfsdk:"build_id"`
	Status        types.String `tfsdk:"status"`

	// Added 2026-09-28. `description` was being sent, but hardcoded to "terraform" with no way to
	// override it; `languageSettings` was not sent at all, so a build always covered the
	// application's full configured language set and could not be narrowed.
	Description   types.String   `tfsdk:"description"`
	LanguageCodes []types.String `tfsdk:"language_codes"`

	// Added in v0.7.0: the SDK's full per-language shape. language_codes is the shorthand for codes only.
	LanguageSettings []buildLanguageSettingModel `tfsdk:"language_settings"`

	// Optional per-operation timeouts; the build poll used to be a hardcoded 5 minutes.
	SkipPreflight types.Bool `tfsdk:"skip_preflight"`

	Timeouts *timeoutsCreateModel `tfsdk:"timeouts"`
}

func (r *buildResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_application_build"
}

func (r *buildResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "An application build (action-as-state). Replaced when `content_hash` changes; Create polls to `BUILT`.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDAttribute(),
			"skip_preflight": schema.BoolAttribute{
				Optional: true,
				// AN ESCAPE HATCH IS NOT OPTIONAL HERE. The pre-flight's rules are inferred from an
				// untyped node graph, so a false positive is possible — and a gate that can block a
				// legitimate build with no way past it is a gate people work around by abandoning the
				// provider. This is the way past it.
				MarkdownDescription: "Skip the cross-resource pre-flight and build regardless.\n\n" +
					"The pre-flight checks the application's flows for references that resolve to nothing — a " +
					"context variable that was never created, a data-request field the request does not " +
					"declare, a knowledge base referenced by name instead of id, a redirect to an unattached " +
					"flow. **The service checks none of this**: it returns `BUILT` either way, and the " +
					"console's Publish action is what rejects the application later.\n\n" +
					"Set this only when the pre-flight is wrong. It reports what it skipped, so a skipped " +
					"build is visible rather than silent.",
			},
			"timeouts": timeoutsCreateSchema("5m"),
			"id":       schema.StringAttribute{Computed: true, MarkdownDescription: "Same as `build_id` — the UUID CreateApplicationBuild assigned.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"application_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Application this build is cut from (e.g. `acxd_application.assistant.id`). Changing it replaces the build: builds are addressed under one application and cannot be moved.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"version": schema.StringAttribute{
				Optional: true,
				Computed: true,
				// ForceNew: a build's version label is fixed at CreateApplicationBuild
				// time and there is no UpdateApplicationBuild op (applications.smithy
				// defines only List/Create/Get/GetDiff for builds). Without this, an
				// example that bumps `version = "v1.3.0"` planned an in-place update and
				// then hit Update's "builds are immutable" error mid-apply.
				//
				// And that is exactly why `v0.0.1` stays a Create-time fallback rather than a
				// schema default — a default re-asserts itself on every plan where the config
				// is silent, so an IMPORTED build labeled v1.3.0 would plan a replace — and
				// Delete cannot remove a build server-side, so it would orphan the old one.
				// Read's hydration below exists to prevent precisely that replace.
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				// @length(max: 16) BuildVersion (applications.smithy:188-189) is the type of
				// CreateApplicationBuildRequest.version (:272). Checked at plan time because the
				// label a caller naturally reaches for is a release string, and those run long
				// the moment they carry a pre-release or build suffix: "v1.3.0-rc1+build7" is 17
				// characters. Nothing in the HCL hints at a 16-character ceiling, so without this
				// the model is the only place that says so and the service is the first thing to
				// object — mid-apply, on a resource whose whole purpose is to be the slow step
				// every deployment waits on.
				Validators:          []validator.String{stringMaxLen(16)},
				MarkdownDescription: "Build version label (e.g. v0.1.0), max 16 characters, checked at plan time. Defaults to `v0.0.1` on create. Changing it replaces the build (builds are immutable).",
			},
			// Both ForceNew, for the same reason as `version`: the SDK defines only
			// List/Create/Get/GetDiff for builds, so there is no way to change either after the build
			// is cut. Without RequiresReplace a config edit would plan an in-place update that silently
			// does nothing.
			"description": schema.StringAttribute{
				Optional:            true,
				Validators:          []validator.String{stringMaxLen(200)},
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
				MarkdownDescription: "Free-text description recorded on the build, max 200 characters, checked at plan time. Defaults to `terraform` on create — which is what this provider always sent before the field was settable, so an existing build does not diff. Changing it replaces the build (builds are immutable).",
			},
			"language_codes": schema.ListAttribute{
				Optional:            true,
				ElementType:         types.StringType,
				Validators:          []validator.List{languageCodeMembers{}},
				PlanModifiers:       []planmodifier.List{listplanmodifier.RequiresReplace()},
				MarkdownDescription: "Languages to build, e.g. `[\"en-US\"]`. Each entry must be a member of the SDK's LanguageCode enum, checked at plan time. Sent as the SDK's `languageSettings`. Omit to build the application's full configured set, which is what happens today. Changing it replaces the build (builds are immutable). Mutually exclusive with `language_settings`, which is the form to use when a language needs a voice, a project id or the Lex 3P ASR switch.",
			},
			"language_settings": buildLanguageSettingsAttribute("Omit both this and `language_codes` to build the application's full configured set."),
			"content_hash": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "**Hash everything the application depends on, not just its flows.** The " +
					"pre-flight below only runs when a build is cut, so a change that breaks a reference " +
					"*without* changing a flow — renaming or deleting a context variable, a data request, a " +
					"knowledge base — cuts no build, runs no check, and silently invalidates the build that " +
					"is already deployed. Include the referenced resources in the hash and that becomes a " +
					"caught error instead.\n\n" +
					"Hash of the application's flows and config — the trigger that decides " +
					"when a new build is cut.\n\n" +
					"**Changing it replaces this resource**, which is the point rather than a side effect: a build " +
					"is immutable server-side, so a new one is the only way to pick up changed flows. Terraform " +
					"destroys the old build resource and creates a new one.\n\n" +
					"It is a Terraform-side value the service never stores, so it cannot be recovered by import.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"build_id": schema.StringAttribute{Computed: true, MarkdownDescription: "Server build id (UUID)."},
			"status":   schema.StringAttribute{Computed: true, MarkdownDescription: "Terminal build status: BUILT | FAILED."},
		},
	}
}

var _ resource.ResourceWithValidateConfig = &buildResource{}

// ValidateConfig refuses `language_codes` and `language_settings` together.
func (r *buildResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	validateBuildLanguageSpelling(ctx, req.Config, &resp.Diagnostics)
}

func (r *buildResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

func (r *buildResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m buildModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	version := m.Version.ValueString()
	if version == "" {
		version = "v0.0.1"
	}
	appID := m.ApplicationID.ValueString()

	// PRE-FLIGHT BEFORE THE BUILD, because after it there is nothing to learn: CreateApplicationBuild
	// reports BUILT for an application the console's Publish then rejects, and the build response
	// carries no warning at all. This is the gate the SDK removed. It never blocks on its own failure
	// to run, and `skip_preflight` turns it off.
	if !runBuildPreflight(ctx, c, appID, m.SkipPreflight.ValueBool(), &resp.Diagnostics) {
		return
	}

	// "terraform" stays the fallback deliberately: it is the literal this provider has always sent, so
	// a config that does not set `description` produces the same request body as before.
	description := "terraform"
	if !m.Description.IsNull() && m.Description.ValueString() != "" {
		description = m.Description.ValueString()
	}
	body := map[string]any{"version": version, "description": description}
	if settings := buildLanguageSettingsBody(m.LanguageCodes, m.LanguageSettings); settings != nil {
		body["languageSettings"] = settings
	}
	res, err := c.Do(ctx, "POST", "/sdk/applications/"+appID+"/builds", body)
	if err != nil {
		resp.Diagnostics.AddError("Create build failed", err.Error())
		return
	}
	buildID, _ := res.Body["buildId"].(string)
	if buildID == "" {
		resp.Diagnostics.AddError("Create build failed", "response had no buildId")
		return
	}
	status, err := r.poll(ctx, c, appID, buildID, timeoutCreate(m.Timeouts, 5*time.Minute))
	if err != nil {
		resp.Diagnostics.AddError("Build did not reach a terminal state", err.Error())
		return
	}
	if status != "BUILT" {
		resp.Diagnostics.AddError("Build failed", "build "+buildID+" ended in status "+status)
		return
	}
	m.ID = types.StringValue(buildID)
	m.BuildID = types.StringValue(buildID)
	m.Version = types.StringValue(version)
	m.Status = types.StringValue(status)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// poll GETs the build until it reaches BUILT/FAILED or times out.
func (r *buildResource) poll(ctx context.Context, c *client.Client, appID, buildID string, wait time.Duration) (string, error) {
	deadline := time.Now().Add(wait)
	for {
		res, err := c.Do(ctx, "GET", "/sdk/applications/"+appID+"/builds/"+buildID, nil)
		if err != nil {
			return "", err
		}
		status, _ := res.Body["status"].(string)
		if status == "" {
			status, _ = res.Body["buildStatus"].(string)
		}
		if status == "BUILT" || status == "FAILED" {
			return status, nil
		}
		if time.Now().After(deadline) {
			return status, context.DeadlineExceeded
		}
		select {
		case <-ctx.Done():
			return status, ctx.Err()
		case <-time.After(4 * time.Second):
		}
	}
}

func (r *buildResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m buildModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", "/sdk/applications/"+m.ApplicationID.ValueString()+"/builds/"+m.BuildID.ValueString(), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.State.RemoveResource(ctx)
			return
		}
		if isAuthDenial(res, err) {
			authDenialError(&resp.Diagnostics, "build "+m.ID.ValueString(), err)
			return
		}
		resp.Diagnostics.AddError("Read build failed", err.Error())
		return
	}
	// Accept either key, same as poll(): a Computed `status` left NULL in state gets
	// marked "known after apply" on the next plan, and that lone Computed diff routes
	// the apply into Update — which hard-errors. Never leave it null if the server said
	// anything.
	if status := firstString(res.Body, "status", "buildStatus"); status != "" {
		m.Status = types.StringValue(status)
	}
	// EXCEPTION — import: with no prior state `version` is null, and because it is now
	// ForceNew a config that declares `version = "v1.3.0"` would plan to REPLACE a live
	// build. Hydrate from the API so an imported build is a faithful snapshot (steady
	// state leaves config authoritative, as in flow/data_request).
	if m.Version.IsNull() || m.Version.ValueString() == "" {
		if v := firstString(res.Body, "version"); v != "" {
			m.Version = types.StringValue(v)
		}
	}
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// Update is defensive only: every settable attribute (application_id, version,
// content_hash) is ForceNew, so a change plans as a replace and never lands here.
// It stays as a loud failure in case a future attribute is added without one.
func (r *buildResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Unexpected build update",
		"builds are immutable; every mutable attribute is ForceNew, so reaching Update is a provider bug. "+
			"Change content_hash or version to create a new build.")
}

// THIS RESOURCE IS ACTION-SHAPED, AND STAYS A RESOURCE ON PURPOSE. Recorded here because this is
// where someone would come to change it.
//
// A build cannot be updated (Update below errors on principle), cannot be deleted server-side (no
// DeleteApplicationBuild exists), and its only input that matters is `content_hash` — a Terraform-side
// trigger the service never stores. So it is not a managed object at all; it is an operation performed
// when a hash changes. Terraform 1.14 has a first-class shape for exactly that: an `action`, invoked
// from a resource's `lifecycle { action_trigger { … } }`.
//
// It is FEASIBLE TODAY, not blocked: terraform-plugin-framework v1.15.0 ships the `action` package and
// the CLI in use is 1.14.1. Three reasons not to move anyway:
//
// 1. Actions are still EXPERIMENTAL. Rebuilding the deploy path on an experimental protocol, for a
// provider whose service has not reached GA either, stacks two moving targets.
// 2. `before_destroy` / `after_destroy` DO NOT EXIST in 1.14 — only the create/update events. Teardown
// ordering is something this provider had to get right (deployment before build before application),
// and an action cannot participate in destroy at all.
// 3. IT WOULD DELETE THE STATE RECORD of which build a deployment points at. That binding is already
// the weakest thing here — the alias→deployment link is invisible to the SDK and re-pointed only in
// the console — and an action leaves nothing in state to inspect. Losing the little
// visibility we have, to fix a modeling awkwardness, is the wrong trade.
//
// REVISIT WHEN: actions leave experimental, or destroy-time events land. Decide before a v1.0 tag,
// because the resource-vs-action choice is a breaking change afterwards and free before.
//
// Delete removes the build from state only: applications.smithy defines just
// ListApplicationBuilds / CreateApplicationBuild / GetApplicationBuild /
// GetApplicationBuildDiff — there is NO DeleteApplicationBuild operation, so the
// server-side build record genuinely cannot be removed via the SDK. (Unlike
// deployments, builds have no per-environment cap, so leaving them is benign.)
func (r *buildResource) Delete(ctx context.Context, _ resource.DeleteRequest, resp *resource.DeleteResponse) {
	resp.State.RemoveResource(ctx)
}

// ImportState takes a COMPOSITE id "applicationId/buildId": a build lives under an
// application and its GET path needs both halves. Passing through only the build id
// left application_id null, so Read hit /sdk/applications//builds/<id> and the
// Required application_id showed up as a spurious replace on the very first plan.
//
//	terraform import acxd_application_build.v <appUuid>/<buildUuid>
func (r *buildResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	appID, buildID, err := splitTwoPartID(req.ID, "applicationId", "buildId")
	if err != nil {
		resp.Diagnostics.AddError("Invalid build import id", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("application_id"), appID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("build_id"), buildID)...)
	// `id` mirrors build_id (Create sets both). Leaving the Computed id null makes the
	// next plan mark it "known after apply", which is itself a diff.
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), buildID)...)
}
