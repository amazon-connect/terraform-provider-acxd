// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"reflect"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// programmaticUserResource manages a machine identity.
//
// IDENTITY, NOT CREDENTIAL — the distinction is the whole design. A programmatic user is the IAM-user
// equivalent; an API token is the access-key equivalent and hangs off it at
// `/sdk/programmatic-users/{userId}/api-tokens`. One user can hold several tokens (the service caps it
// at 2 per user, confirmed upstream). Deleting a token revokes one credential; deleting the user takes
// all of them.
//
// THERE IS DELIBERATELY NO acxd_api_token RESOURCE. `CreateApiToken` returns the secret exactly once,
// so a conventional resource would persist a live, long-lived credential into Terraform state — and
// state usually lives in a shared S3 bucket readable by anyone who can run the pipeline. That turns one
// bootstrap secret into N sprayed across state files, which is worse than the problem it solves. If it
// is ever needed the only defensible shape is a write-only attribute or an ephemeral resource, so the
// secret never persists.
//
// EPHEMERAL RESOURCES ARE AVAILABLE AND STILL DO NOT FIT, which is a better reason than the one this
// comment used to give. Terraform has had them since 1.10 — they surface external data to an apply
// without writing it to plan or state, which is exactly the property a token secret needs — and the
// framework version pinned here supports them. So "state would leak the secret" is no longer the
// obstacle. The LIFECYCLE is:
//
// - An ephemeral resource is opened afresh on EVERY plan and apply. For a resource that MINTS
// something, that means a new token per run.
// - `CreateApiToken` returns its secret exactly once and the service caps tokens at 2 per identity
// (confirmed upstream). So an ephemeral `acxd_api_token` would exhaust the cap on the second apply and
// fail on the third, having littered the identity with credentials nobody can retrieve again.
// - There is no read-a-secret operation to make it idempotent: the secret exists only in the create
// response.
//
// So the mismatch is minting-versus-referencing, not persistence. An ephemeral resource is right for
// FETCHING a secret that already exists elsewhere; it is wrong for issuing a capped, once-readable one.
// Revisit if the service ever adds a way to re-read a token, or a higher cap with explicit revocation.
//
// `role_config` IS A UNION, and both variants are in real use (13 `accountRole` and 2
// `workspaceRoles` among the 15 users on the account we tested, measured):
//
// - `account_role = "administrator"` — full access to every workspace plus the account administration operations (users, roles, programmatic users, API tokens and workspaces).
// - `workspace_roles = [...]` — per-workspace assignment, each naming either a predefined `role` or a
// custom `role_id`. This is the least-privilege path, and `role_id` takes an `acxd_role` id, so a
// config can express "this machine identity has exactly this custom role in exactly that
// workspace" as a dependency edge.
//
// Typed rather than left as JSON, unlike `guardrail.behavior_json`: that union's members are complex,
// whereas these two are simple and finite, so exactly-one-of validation at plan time is both possible
// and far more useful than a blob.
type programmaticUserResource struct{ c *client.Client }

// NewProgrammaticUserResource returns the acxd_programmatic_user factory.
func NewProgrammaticUserResource() resource.Resource { return &programmaticUserResource{} }

type workspaceRoleAssignmentModel struct {
	WorkspaceID types.String `tfsdk:"workspace_id"`
	Role        types.String `tfsdk:"role"`
	RoleID      types.String `tfsdk:"role_id"`
}

type programmaticUserModel struct {
	ID          types.String `tfsdk:"id"`
	WorkspaceID types.String `tfsdk:"workspace_id"`

	Name        types.String `tfsdk:"name"`
	AccountRole types.String `tfsdk:"account_role"`

	WorkspaceRoles []workspaceRoleAssignmentModel `tfsdk:"workspace_roles"`

	TeamID    types.String `tfsdk:"team_id"`
	CreatedAt types.String `tfsdk:"created_at"`
	UpdatedAt types.String `tfsdk:"updated_at"`
}

func (r *programmaticUserResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_programmatic_user"
}

var programmaticUserAccountRoles = []string{"administrator"}
var predefinedRoleNames = []string{"administrator", "analyst", "content_manager", "developer", "read-only"}

func (r *programmaticUserResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A **machine identity** for calling the ACXD SDK — the IAM-user equivalent.\n\n" +
			"API tokens are separate objects that hang off this one, and this provider deliberately does " +
			"**not** manage them: `CreateApiToken` returns its secret once, so a Terraform resource would " +
			"persist a live long-lived credential into state. Mint tokens out of band.\n\n" +
			"Set **exactly one** of `account_role` or `workspace_roles` — the underlying field is a union.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": teamLevelWorkspaceIDAttribute("programmatic user"),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Server-assigned identity id, returned as `userId`.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Identity name, 1-128 characters. Not unique server-side.",
				Validators:          []validator.String{stringMaxLen(128)},
			},
			"account_role": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "Account-level role: `administrator` — **full access to every workspace " +
					"plus the account administration operations (users, roles, programmatic users, API tokens and workspaces)**. The only accepted value, and the blunt option: prefer " +
					"`workspace_roles` unless the identity genuinely needs account-wide reach. Mutually " +
					"exclusive with `workspace_roles`.",
				Validators: []validator.String{stringOneOf(programmaticUserAccountRoles...)},
			},
			"workspace_roles": schema.ListNestedAttribute{
				Optional: true,
				MarkdownDescription: "Per-workspace role assignments — the least-privilege alternative to " +
					"`account_role`. Mutually exclusive with it.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"workspace_id": schema.StringAttribute{
							Required: true,
							MarkdownDescription: "The workspace this assignment applies to. **Note this is not " +
								"the resource's own top-level `workspace_id`**, which only says which workspace " +
								"context the API request is made in — this one is the subject of the grant.",
						},
						"role": schema.StringAttribute{
							Optional: true,
							MarkdownDescription: "A predefined role: `administrator`, `analyst`, `content_manager`, " +
								"`developer` or `read-only`. Mutually exclusive with `role_id`.",
							Validators: []validator.String{stringOneOf(predefinedRoleNames...)},
						},
						"role_id": schema.StringAttribute{
							Optional: true,
							MarkdownDescription: "A custom role id — take it from `acxd_role.<name>.id` to get a " +
								"real dependency edge. Mutually exclusive with `role`.",
						},
					},
				},
			},
			"team_id": schema.StringAttribute{
				Computed: true,
				// Same story as data.acxd_team: the model says String here but it carries the Connect
				// instance ARN, and a "team" IS a Connect instance.
				MarkdownDescription: "The Connect instance ARN this identity belongs to. A \"team\" is a " +
					"Connect instance — see `data.acxd_team`.",
			},
			"created_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Service-assigned creation timestamp."},
			"updated_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Service-assigned last-modification timestamp."},
		},
	}
}

func (r *programmaticUserResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

// ValidateConfig enforces the union at PLAN time rather than letting the service reject it mid-apply.
//
// `roleConfig` is `union { accountRole, workspaceRoles }` and the model says "exactly one variant must
// be set", so both-or-neither is a config error. Catching it here means a typo fails before anything is
// created, which matters more than usual for an identity: a half-made machine account with the wrong
// reach is a security problem, not an inconvenience.
func (r *programmaticUserResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	// `workspace_roles` as a list, not into []workspaceRoleAssignmentModel: a list from a variable, a
	// module input or another resource is unknown during validate and plan, which a Go slice cannot
	// hold ("Value Conversion Error").
	var accountRole types.String
	var roles types.List
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("account_role"), &accountRole)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("workspace_roles"), &roles)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// UNKNOWN COUNTS AS SET, and getting this wrong made the validator reject valid configs.
	//
	// The first version tested `!IsNull() && !IsUnknown()`. But a value derived from a resource being
	// created in the same apply — `role_id = acxd_role.ci.id`, the whole point of the dependency edge —
	// is UNKNOWN at plan time. Treating that as absent produced "role or role_id is required" for a
	// config that was completely correct, and no unit test with literal values could have caught it:
	// the failure needs a value that comes from another resource. Found by a live apply.
	//
	// So: only a definitively NULL value is missing. Unknown is "not decided yet", which is not the
	// validator's business.
	//
	// The union rule itself is judged only once both variants are known (see anyUnknown): with
	// `account_role = x ? "administrator" : null` from a module input, either may turn out null.
	hasAccount := !accountRole.IsNull()
	hasWorkspace := !roles.IsNull() && len(roles.Elements()) > 0

	switch {
	case anyUnknown(accountRole, roles):
	case hasAccount && hasWorkspace:
		resp.Diagnostics.AddError("account_role and workspace_roles are mutually exclusive",
			"`roleConfig` is a union: exactly one variant may be set. Remove whichever of "+
				"`account_role` or `workspace_roles` you did not mean.\n\n"+
				"If you want account-wide reach use `account_role`; if you want least privilege, list "+
				"`workspace_roles`.")
	case !hasAccount && !hasWorkspace:
		resp.Diagnostics.AddError("one of account_role or workspace_roles is required",
			"`roleConfig` is required and is a union, so an identity with neither variant cannot be "+
				"created. Set `account_role = \"administrator\"` for account-wide reach, or list "+
				"`workspace_roles` for per-workspace access.")
	}
	if !isKnown(roles) {
		return
	}

	// Each assignment names a predefined role OR a custom role id, never both — the model is explicit
	// about this, and sending both would be silently resolved one way or the other by the service.
	for i, el := range roles.Elements() {
		wr, ok := el.(types.Object)
		if !ok || !isKnown(wr) {
			continue
		}
		role, _ := wr.Attributes()["role"].(types.String)
		roleID, _ := wr.Attributes()["role_id"].(types.String)
		if anyUnknown(role, roleID) {
			continue
		}
		hasRole := !role.IsNull()
		hasRoleID := !roleID.IsNull()
		p := path.Root("workspace_roles").AtListIndex(i)
		if hasRole && hasRoleID {
			resp.Diagnostics.AddAttributeError(p, "role and role_id are mutually exclusive",
				"Provide either a predefined `role` or a custom `role_id`, not both.")
		}
		if !hasRole && !hasRoleID {
			resp.Diagnostics.AddAttributeError(p, "role or role_id is required",
				"Each workspace assignment must name a predefined `role` or a custom `role_id`.")
		}
	}
}

// roleConfigBody renders the union. Exactly one key, guaranteed by ValidateConfig above.
func (m *programmaticUserModel) roleConfigBody() map[string]any {
	if v, ok := configuredString(m.AccountRole); ok {
		return map[string]any{"accountRole": v}
	}
	assigns := make([]any, 0, len(m.WorkspaceRoles))
	for _, wr := range m.WorkspaceRoles {
		one := map[string]any{"workspaceId": wr.WorkspaceID.ValueString()}
		if v, ok := configuredString(wr.Role); ok {
			one["role"] = v
		}
		if v, ok := configuredString(wr.RoleID); ok {
			one["roleId"] = v
		}
		assigns = append(assigns, one)
	}
	return map[string]any{"workspaceRoles": assigns}
}

func (m *programmaticUserModel) body() map[string]any {
	return map[string]any{
		"name":       m.Name.ValueString(),
		"roleConfig": m.roleConfigBody(),
	}
}

// hydrate applies a server response, shared by Create/Read/Update so the read paths cannot drift.
func (m *programmaticUserModel) hydrate(b map[string]any) {
	if v, ok := b["userId"].(string); ok && v != "" {
		m.ID = types.StringValue(v)
	}
	if v, ok := b["name"].(string); ok && v != "" {
		m.Name = types.StringValue(v)
	}
	m.TeamID = refreshOptionalString(m.TeamID, b["teamId"])
	m.CreatedAt = refreshOptionalString(m.CreatedAt, b["createdAt"])
	m.UpdatedAt = refreshOptionalString(m.UpdatedAt, b["updatedAt"])

	rc, _ := b["roleConfig"].(map[string]any)
	if rc == nil {
		return
	}

	// IMPORT EXCEPTION, and it is required rather than a nicety.
	//
	// The rule below is "refresh only the variant the CONFIG declared", which is right in steady state:
	// adopting the other would put a value in state the config can never produce. But on
	// `terraform import` there IS no config value yet, so that rule leaves state with NEITHER variant
	// and the very first plan reports a change to an identity nothing has touched — which for a machine
	// account reads as a privilege change. Caught by a live import round-trip; a unit test with a
	// pre-populated model could not have seen it.
	//
	// So when neither variant is present we are being read as part of an import: take whichever the
	// server reports. Same exception, for the same reason, as flow `nodes_json`.
	_, accountDeclared := configuredString(m.AccountRole)
	if !accountDeclared && m.WorkspaceRoles == nil {
		if v, ok := rc["accountRole"].(string); ok && v != "" {
			m.AccountRole = types.StringValue(v)
			return
		}
		if raw, ok := rc["workspaceRoles"].([]any); ok {
			m.WorkspaceRoles = hydrateWorkspaceRoles(raw)
		}
		return
	}

	// Steady state: refresh whichever variant the config declared, and only that one.
	if accountDeclared {
		if v, ok := rc["accountRole"].(string); ok && v != "" {
			m.AccountRole = types.StringValue(v)
		}
		return
	}
	if m.WorkspaceRoles != nil {
		if raw, ok := rc["workspaceRoles"].([]any); ok {
			m.WorkspaceRoles = hydrateWorkspaceRoles(raw)
		}
	}
}

// hydrateWorkspaceRoles converts the wire form of a workspaceRoles list. Shared by the import path and
// the steady-state path so the two cannot disagree — the same single-hydrator discipline the rest of
// this provider uses.
func hydrateWorkspaceRoles(raw []any) []workspaceRoleAssignmentModel {
	out := make([]workspaceRoleAssignmentModel, 0, len(raw))
	for _, it := range raw {
		am, ok := it.(map[string]any)
		if !ok {
			continue
		}
		wsID, _ := am["workspaceId"].(string)
		one := workspaceRoleAssignmentModel{
			WorkspaceID: types.StringValue(wsID),
			Role:        types.StringNull(),
			RoleID:      types.StringNull(),
		}
		if v, ok := am["role"].(string); ok && v != "" {
			one.Role = types.StringValue(v)
		}
		if v, ok := am["roleId"].(string); ok && v != "" {
			one.RoleID = types.StringValue(v)
		}
		out = append(out, one)
	}
	return out
}

func (m *programmaticUserModel) settleComputed() {
	for _, f := range []*types.String{&m.TeamID, &m.CreatedAt, &m.UpdatedAt} {
		if f.IsUnknown() {
			*f = types.StringNull()
		}
	}
}

func (r *programmaticUserResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m programmaticUserModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "POST", "/sdk/programmatic-users", m.body())
	if err != nil {
		resp.Diagnostics.AddError("Create programmatic_user failed", err.Error())
		return
	}
	if res != nil {
		m.hydrate(res.Body)
	}
	if m.ID.IsNull() || m.ID.IsUnknown() || m.ID.ValueString() == "" {
		resp.Diagnostics.AddError("Create programmatic_user returned no userId",
			"The identity may have been created. Check `GET /sdk/programmatic-users` before retrying: "+
				"names are not unique, so a second attempt would create a duplicate machine account.")
		return
	}
	m.settleComputed()
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *programmaticUserResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m programmaticUserModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", "/sdk/programmatic-users/"+m.ID.ValueString(), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.State.RemoveResource(ctx)
			return
		}
		if isAuthDenial(res, err) {
			authDenialErrorFor(&resp.Diagnostics, c, "programmatic_user "+m.ID.ValueString(), err)
			return
		}
		// Never infer deletion from a failed read. For an identity the consequence is sharper than
		// usual: concluding it is gone proposes creating a second machine account with the same reach.
		resp.Diagnostics.AddWarning("Could not verify programmatic_user "+m.ID.ValueString(),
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

func (r *programmaticUserResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m programmaticUserModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var prior programmaticUserModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	m.ID = prior.ID
	// A change to workspace_id alone selects a different request header and changes nothing on the
	// user, so it is recorded without a PATCH.
	if reflect.DeepEqual(m.body(), prior.body()) {
		m.settleComputed()
		m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
		return
	}
	res, err := c.Do(ctx, "PATCH", "/sdk/programmatic-users/"+m.ID.ValueString(), m.body())
	if err != nil {
		resp.Diagnostics.AddError("Update programmatic_user failed", err.Error())
		return
	}
	if res != nil {
		m.hydrate(res.Body)
	}
	m.settleComputed()
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *programmaticUserResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m programmaticUserModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "DELETE", "/sdk/programmatic-users/"+m.ID.ValueString(), nil)
	if err == nil {
		return
	}
	if res != nil && res.Status == 404 {
		return // already gone — the state we wanted
	}
	programmaticUserDeleteError(&resp.Diagnostics, m.ID.ValueString(), res, err)
}

// programmaticUserDeleteError translates the one failure a caller can act on.
//
// A user holding API tokens cannot be deleted: the service answers
// `409 "Cannot delete programmatic user with active API keys. Delete all API keys first."`
// (confirmed upstream). This provider does not manage tokens by design, so it cannot clear them itself, and a
// bare 409 would leave the reader guessing. Naming the cause and the fix is the whole value here.
func programmaticUserDeleteError(diags *diag.Diagnostics, id string, res *client.Response, err error) {
	if res != nil && res.Status == 409 {
		diags.AddError("Delete programmatic_user failed: it still has API tokens",
			fmt.Sprintf("The service refuses to delete an identity that holds active API tokens, and "+
				"this provider does not manage tokens (see the resource documentation for why).\n\n"+
				"Revoke them first, then re-run:\n\n"+
				"    GET    /sdk/programmatic-users/%s/api-tokens\n"+
				"    DELETE /sdk/programmatic-users/%s/api-tokens/{keyPrefix}\n\n"+
				"Underlying error: %v", id, id, err))
		return
	}
	diags.AddError("Delete programmatic_user failed", err.Error())
}

func (r *programmaticUserResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}
