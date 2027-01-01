// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"regexp"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// workspaceResource manages an ACXD workspace — the tenancy boundary every other resource in this
// provider lives inside.
//
// WHY A WORKSPACE IS A RESOURCE AND NOT JUST CONFIGURATION. One provider instance can target one
// workspace, which makes a workspace look like a setting. But it is created, renamed, tagged and
// destroyed like anything else, and leaving it out meant its id could only come from a console —
// which is how a value ends up pasted into version control by hand.
//
// NO WORKSPACE IS NEEDED TO CREATE A WORKSPACE. `POST /sdk/workspaces` succeeds with an API key
// alone. The service used to require `x-workspace-id` on every `/sdk/*` route, which made creating
// the first workspace impossible with a key; that has since been fixed.
// The team-scoped routes are now exempt:
//
//	no header needed : /sdk/workspaces, /sdk/team, /sdk/users, /sdk/programmatic-users, /sdk/roles
//	header required  : /sdk/flows, /sdk/applications, /sdk/secrets and the other workspace-scoped
//	                   collections, which is correct — a flow does live inside a workspace
//
// So `workspace_id` on THIS resource is vestigial and deprecated. It is still accepted and still
// sent, so existing configurations keep working, but it selects nothing: a workspace has no parent,
// workspaces are flat, and nothing about this resource depends on another workspace existing.
//
// POPULATING THE NEW WORKSPACE IN THE SAME APPLY WORKS, with one real restriction:
//
//   - a PROVIDER BLOCK cannot take `workspace_id` from this resource. Terraform forbids provider
//     configuration that depends on a managed resource's computed attribute, and referencing an
//     `acxd_*` resource from the `acxd` provider block is a graph cycle besides.
//   - so set `workspace_id = acxd_workspace.new.id` on the RESOURCES, which every resource in this
//     provider accepts. That is an ordinary dependency edge: Terraform creates the workspace first,
//     populates it, and on destroy removes it last. Verified with a 41-resource application in one apply.
//
// One naming note, since it cost hours. The SDK is consistent: the model declares `workspaceId` and
// `GET /sdk/workspaces/{id}` returns `workspaceId`. It is the CONSOLE's API that calls the same
// value `applicationId`, on a gateway this provider never touches — and the console is the only
// place a new user can find it. Do not "fix" this resource to read `applicationId`.
type workspaceResource struct{ c *client.Client }

func NewWorkspaceResource() resource.Resource { return &workspaceResource{} }

type workspaceModel struct {
	ID types.String `tfsdk:"id"`
	// WorkspaceID is NOT this workspace's own id — that is ID. Deprecated and vestigial: the service
	// no longer requires a workspace to create a workspace. Retained so existing configs keep working.
	WorkspaceID types.String   `tfsdk:"workspace_id"`
	Name        types.String   `tfsdk:"name"`
	Tags        []types.String `tfsdk:"tags"`

	CreatedAt types.String `tfsdk:"created_at"`
	UpdatedAt types.String `tfsdk:"updated_at"`
	UpdatedBy types.String `tfsdk:"updated_by"`
	Version   types.String `tfsdk:"version"`
}

func (r *workspaceResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workspace"
}

// workspaceNamePattern is the model's own constraint (workspaces.smithy CreateWorkspaceRequest).
// Note what it does NOT allow: underscores. `my_workspace` is rejected, and the service's error does
// not say which character was at fault — the same failure mode as the ASCII-only application
// description.
var workspaceNamePattern = regexp.MustCompile(`^[A-Za-z0-9 ,.'-]+$`)

func (r *workspaceResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "An ACXD workspace: the tenancy boundary every other `acxd_*` resource lives inside.\n\n" +
			"Needs nothing but an API token and a region — `POST /sdk/workspaces` is team-scoped, so no " +
			"existing workspace is required. (It used to be: the SDK front door demanded `x-workspace-id` on " +
			"every route, which made the first workspace impossible to create with a key. That is fixed.)\n\n" +
			"**Populating it in the same apply works.** Set `workspace_id = acxd_workspace.<name>.id` on the " +
			"resources themselves, not on the provider block: every `acxd_*` resource accepts its own " +
			"`workspace_id`, so this is an ordinary dependency edge. Terraform creates the workspace first, " +
			"populates it, and on destroy removes it last.\n\n" +
			"What does *not* work is pointing a **provider block** at this resource: Terraform forbids provider " +
			"configuration that depends on a managed resource's computed attribute, and it is a graph cycle " +
			"besides. That restriction is why the per-resource `workspace_id` exists.",
		Attributes: map[string]schema.Attribute{
			// VESTIGIAL, AND DEPRECATED RATHER THAN REMOVED. This used to name the workspace whose
			// authorization created this one, because the SDK front door required `x-workspace-id`
			// on `POST /sdk/workspaces`. The service now exempts its team-scoped routes, so nothing
			// is authorized by it and nothing depends on it. Removing the attribute would break
			// state for anyone on v0.1.0 or v0.1.1, so it stays: still accepted, still sent, inert.
			//
			// Never RequiresReplace. When it did mean something, a change to it meant a different
			// CREDENTIAL CONTEXT, not a different object — adding RequiresReplace by uniformity with
			// the other resources would have destroyed a workspace and everything inside it on a
			// change that altered nothing about it. Now that it means nothing at all, the argument
			// is only stronger.
			"workspace_id": schema.StringAttribute{
				Optional:           true,
				Computed:           true,
				DeprecationMessage: "workspace_id has no effect on acxd_workspace and will be removed in the next major version. Creating a workspace no longer requires an existing one.",
				MarkdownDescription: "**Deprecated and ignored.** Creating a workspace needs no other workspace — " +
					"`POST /sdk/workspaces` is team-scoped and answers with an API token alone.\n\n" +
					"It exists because the SDK front door once required `x-workspace-id` on every `/sdk/*` " +
					"route, including workspace creation. Retained so configurations written against that " +
					"behavior keep working; it selects nothing. It will be removed in the next major version.\n\n" +
					"This is not this workspace's own id — that is `id`.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"id": schema.StringAttribute{
				Computed: true,
				MarkdownDescription: "Server-assigned workspace UUID, returned as `workspaceId`. This is the value " +
					"the `x-workspace-id` header and the provider's `workspace_id` argument want. The console's own " +
					"API calls the same value `applicationId`; that is the console, not the SDK.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "Workspace name, 1-36 characters matching `^[A-Za-z0-9 ,.'-]+$`. " +
					"**Underscores are not allowed** — the service rejects them without naming the character. " +
					"Names are **unique per Amazon Connect instance**: creating a second workspace with a name " +
					"already in use fails with `409 ConflictException`.",
				Validators: []validator.String{
					stringMaxLen(36),
					stringMatchesPattern{re: workspaceNamePattern,
						hint: "1-36 characters, letters, digits, spaces and , . ' - only (no underscores)"},
				},
			},
			"tags": schema.ListAttribute{
				Optional:    true,
				ElementType: types.StringType,
				MarkdownDescription: "Free-form tags. A plain list of strings in this API, not key/value pairs " +
					"(`WorkspaceTagList` is `list<String>`). Omit it to leave tags set elsewhere alone; removing it " +
					"after setting it here clears them.",
			},
			// UseStateForUnknown because a creation timestamp cannot change. Without it, every
			// in-place update planned `created_at = "…" -> (known after apply)`, which is noise in
			// exactly the place a reader is scanning for the real diff.
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Service-assigned creation timestamp.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"updated_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Service-assigned last-modification timestamp."},
			"updated_by": schema.StringAttribute{Computed: true, MarkdownDescription: "Principal the service recorded for the last modification. Null when it reports none."},
			// ALWAYS NULL NOW. This was the service's internal record schema version (e.g.
			// "v2") — never customer-meaningful — and it was removed from both the model and the
			// handler. Verified: the record returns
			// only createdAt, name, tags, updatedAt and workspaceId.
			//
			// Left in place rather than removed because removing a Computed attribute from a
			// resource with existing state requires a schema-version bump and a state upgrader,
			// which is not worth it for a value nothing reads. `refreshOptionalString` already
			// tolerates its absence, so there is no drift either way.
			"version": schema.StringAttribute{
				Computed: true,
				DeprecationMessage: "version was an internal schema version, has been removed from the ACXD " +
					"API, and is now always null. Stop referencing it.",
				MarkdownDescription: "**Deprecated and always null.** Removed from the ACXD API on " +
					"it exposed an internal storage schema version that was never " +
					"customer-meaningful.",
			},
		},
	}
}

func (r *workspaceResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

func (m *workspaceModel) body() map[string]any {
	out := map[string]any{"name": m.Name.ValueString()}
	// Omitted rather than sent empty when unset: an empty list would clear tags set elsewhere,
	// and null means "not managed here".
	if m.Tags != nil {
		out["tags"] = tfStrings(m.Tags)
	}
	return out
}

// hydrate applies a server response. Shared by Create, Read and Update so no path can drift from
// another — the bug class that made analytics_tag import return only its name.
func (m *workspaceModel) hydrate(b map[string]any) {
	if v, ok := b["workspaceId"].(string); ok && v != "" {
		m.ID = types.StringValue(v)
	}
	if v, ok := b["name"].(string); ok && v != "" {
		m.Name = types.StringValue(v)
	}
	// Only refresh tags when the caller manages them, for the same reason body() omits them.
	if m.Tags != nil {
		if raw, ok := b["tags"].([]any); ok {
			out := make([]types.String, 0, len(raw))
			for _, t := range raw {
				if s, ok := t.(string); ok {
					out = append(out, types.StringValue(s))
				}
			}
			m.Tags = out
		}
	}
	m.CreatedAt = refreshOptionalString(m.CreatedAt, b["createdAt"])
	m.UpdatedAt = refreshOptionalString(m.UpdatedAt, b["updatedAt"])
	m.UpdatedBy = refreshOptionalString(m.UpdatedBy, b["updatedBy"])
	m.Version = refreshOptionalString(m.Version, b["version"])
}

// settleComputed makes sure no Computed attribute reaches the state write unknown. The framework
// rejects an unknown value after apply, and `version`/`updated_by` are absent from real responses
// (verified against a live workspace, whose GET returned only createdAt, name, updatedAt,
// workspaceId), so they must be nulled explicitly rather than left as the plan left them.
func (m *workspaceModel) settleComputed() {
	for _, f := range []*types.String{&m.CreatedAt, &m.UpdatedAt, &m.UpdatedBy, &m.Version} {
		if f.IsUnknown() {
			*f = types.StringNull()
		}
	}
}

func (r *workspaceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m workspaceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "POST", "/sdk/workspaces", m.body())
	if err != nil {
		resp.Diagnostics.AddError("Create workspace failed", err.Error())
		return
	}
	if res != nil {
		m.hydrate(res.Body)
	}
	if m.ID.IsNull() || m.ID.IsUnknown() || m.ID.ValueString() == "" {
		// Without an id there is nothing to manage, and writing state anyway would strand the
		// workspace outside Terraform with no way to import it.
		resp.Diagnostics.AddError("Create workspace returned no workspaceId",
			"The workspace may have been created. Check `GET /sdk/workspaces` before retrying: names "+
				"are unique per instance, so a retry with the same name fails with 409 if it was.")
		return
	}
	m.settleComputed()
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *workspaceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m workspaceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	// SCOPED TO ITSELF WHEN NOTHING ELSE NAMES A WORKSPACE. A configuration that creates its own
	// workspace cannot set the provider's workspace_id (Terraform forbids provider configuration that
	// depends on a managed resource), so this Read used to go out with no x-workspace-id at all. An
	// administrator token reads a workspace either way (verified live: 200 with and without the
	// header), but a workspace-scoped token, the kind a merge-request plan refreshes with, needs it.
	// Read only: creating, renaming and deleting a workspace are administrator operations, which
	// already work without the header. resolveWorkspaceID below still uses c, so state keeps
	// recording only the workspace the configuration or provider named.
	rc := c
	if rc != nil && rc.WorkspaceID() == "" && !m.ID.IsNull() && !m.ID.IsUnknown() && m.ID.ValueString() != "" {
		rc = rc.ForWorkspace(m.ID.ValueString())
	}
	res, err := rc.Do(ctx, "GET", "/sdk/workspaces/"+m.ID.ValueString(), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.State.RemoveResource(ctx)
			return
		}
		// Never infer deletion from a failed read — the tri-state discipline used throughout this
		// provider. A workspace is the container for everything else, so wrongly concluding it is
		// gone would propose recreating an entire tenancy.
		if isAuthDenial(res, err) {
			authDenialError(&resp.Diagnostics, "workspace "+m.ID.ValueString(), err)
			return
		}
		resp.Diagnostics.AddWarning("Could not verify workspace "+m.ID.ValueString(),
			fmt.Sprintf("Leaving state as-is rather than assuming deletion: %v", err))
		return
	}
	if res != nil {
		m.hydrate(res.Body)
	}
	m.settleComputed()
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *workspaceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m workspaceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	var prior workspaceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	m.ID = prior.ID // Computed, and not part of the PATCH body
	body := map[string]any{}
	if !m.Name.Equal(prior.Name) {
		body["name"] = m.Name.ValueString()
	}
	// Removing `tags` from a configuration that managed them clears them, as the plan shows. State
	// holds tags only when a configuration set them, so tags set elsewhere are never touched.
	if !tagsEqual(m.Tags, prior.Tags) {
		body["tags"] = tfStringsOrEmpty(m.Tags)
	}
	if len(body) > 0 {
		res, err := c.Do(ctx, "PATCH", "/sdk/workspaces/"+m.ID.ValueString(), body)
		if err != nil {
			resp.Diagnostics.AddError("Update workspace failed", err.Error())
			return
		}
		if res != nil {
			m.hydrate(res.Body)
		}
	}
	m.settleComputed()
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *workspaceResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m workspaceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	if res, err := c.Do(ctx, "DELETE", "/sdk/workspaces/"+m.ID.ValueString(), nil); err != nil {
		// 404 means someone else already removed it, which is the state we wanted.
		if res == nil || res.Status != 404 {
			resp.Diagnostics.AddError("Delete workspace failed", err.Error())
			return
		}
	}
}

func (r *workspaceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// tagsEqual compares tag lists order-sensitively, treating null and empty as equal — both mean
// "no tags", and flip-flopping between them is pure churn. Mirrors slotSynonymsEqual.
func tagsEqual(a, b []types.String) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !a[i].Equal(b[i]) {
			return false
		}
	}
	return true
}

// stringMatchesPattern validates against a regexp at plan time, so a bad name is a config error
// rather than a mid-apply 400 whose message does not name the offending character.
type stringMatchesPattern struct {
	re   *regexp.Regexp
	hint string
}

func (v stringMatchesPattern) Description(context.Context) string { return v.hint }
func (v stringMatchesPattern) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v stringMatchesPattern) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if s := req.ConfigValue.ValueString(); !v.re.MatchString(s) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid value",
			fmt.Sprintf("%q does not match the service's constraint: %s.", s, v.hint))
	}
}
