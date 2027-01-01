// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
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

// roleResource manages an ACXD role: a named set of permissions, scoped to the team.
//
// WHY THIS IS WORTH HAVING. Access control is the archetypal thing to keep in version control — you
// want the diff, the review, and the ability to say what a role could do six months ago. Until now
// roles existed only in the console, so `Workspace administrator` and a hand-made
// `CustomTestRoleReecha` sat side by side with no record of who changed what.
//
// SCOPE: ROLES ARE TEAM-LEVEL, NOT WORKSPACE-LEVEL. `/sdk/roles` is not nested under a workspace, and
// the 7 roles on the account we tested are visible from any workspace. `workspace_id` is still
// accepted because every request carries the header, but changing it does not move a role to another
// workspace — there is nothing to move it to. Verified.
//
// TWO SHAPES, TWO TREATMENTS, following the convention the rest of this provider uses:
//
// - `permissions` is a flat list of three scalars, so it is a typed nested attribute and gets real
// plan-time validation and a readable diff.
// - `condition_catalog_json` stays JSON. `RoleConditionCatalogEntry` nests `RoleConditions` →
// `RoleCondition` → `RoleConditionOperand`, which Terraform's type system cannot express any
// better than `guardrail.behavior_json` (a union) or `modality.properties_json` (recursive).
// Accepted cost: no drift detection inside that subtree.
type roleResource struct{ c *client.Client }

// NewRoleResource returns the acxd_role factory.
func NewRoleResource() resource.Resource { return &roleResource{} }

type rolePermissionModel struct {
	PermissionID types.String `tfsdk:"permission_id"`
	Effect       types.String `tfsdk:"effect"`
	ConditionID  types.String `tfsdk:"condition_id"`
}

type roleModel struct {
	ID          types.String `tfsdk:"id"`
	WorkspaceID types.String `tfsdk:"workspace_id"`

	Name        types.String `tfsdk:"name"`
	Type        types.String `tfsdk:"type"`
	Description types.String `tfsdk:"description"`

	Permissions          []rolePermissionModel `tfsdk:"permissions"`
	ConditionCatalogJSON types.String          `tfsdk:"condition_catalog_json"`

	CreatedAt types.String `tfsdk:"created_at"`
	UpdatedAt types.String `tfsdk:"updated_at"`
	UpdatedBy types.String `tfsdk:"updated_by"`
}

func (r *roleResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_role"
}

// roleNamePattern is the model's own constraint (roles.smithy: @pattern + @length(3,36)).
// Note what it excludes: underscores and most punctuation. `read_only` is rejected; `read only` and
// `read-only` are not, and the service's error quotes the regex without naming the offending
// character — the same failure mode as the workspace name and the ASCII-only description.
var roleNamePattern = regexp.MustCompile(`^[A-Za-z0-9 -]+$`)

var roleTypes = []string{"studio", "voicecompass", "voiceinsights"}
var rolePermissionEffects = []string{"allow", "deny"}

func (r *roleResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "An ACXD role: a named set of permissions.\n\n" +
			"**Roles are team-level, not workspace-level.** `/sdk/roles` is not nested under a workspace, " +
			"and the same roles are visible from every workspace on the instance. `workspace_id` does not " +
			"scope the role; it only sets the `x-workspace-id` header its requests carry, and changing it " +
			"updates in place.\n\n" +
			"**Set `workspace_id` when plans run with a token scoped to one workspace,** such as a " +
			"least-privilege plan token, and the provider block sets none. With neither set, a role read " +
			"carries no `x-workspace-id`, and such a token is refused with `401`.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": teamLevelWorkspaceIDAttribute("role"),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Server-assigned role id, returned as `roleId`.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "Role name, 3-36 characters matching `^[A-Za-z0-9 -]+$`. " +
					"**Underscores are not allowed** — the service rejects them without naming the character.",
				Validators: []validator.String{
					stringMaxLen(36),
					stringMatchesPattern{re: roleNamePattern,
						hint: "3-36 characters, letters, digits, spaces and hyphens only (no underscores)"},
				},
			},
			"type": schema.StringAttribute{
				Optional: true,
				Computed: true, // the service fills in `studio`
				MarkdownDescription: "Product surface the role applies to: `studio`, `voicecompass` or " +
					"`voiceinsights`. The service assigns `studio` when it is omitted.",
				Validators:    []validator.String{stringOneOf(roleTypes...)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseNonNullStateForUnknown()},
			},
			"description": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Human description, max 200 characters. Omit it to leave the current one alone. The API ignores a request to clear it, so `\"\"` on a role that has one fails at plan time.",
				Validators:          []validator.String{stringMaxLen(200)},
				PlanModifiers:       []planmodifier.String{nullOnCreate(), stringplanmodifier.UseStateForUnknown()},
			},
			"permissions": schema.ListNestedAttribute{
				Optional: true,
				MarkdownDescription: "Permission grants. Omit for a role with none — the built-in " +
					"`ReadOnlyAnalyst` legitimately returns an empty list, so empty is a real state rather " +
					"than a read failure.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"permission_id": schema.StringAttribute{
							Required: true,
							MarkdownDescription: "Permission identifier, e.g. `ds:CreateFlow`. " +
								"`data.acxd_role_permissions` lists the catalog, about 200 values, all " +
								"`ds:`-prefixed.\n\n" +
								"**These are not IAM actions**; they are ACXD's own permission strings, evaluated " +
								"by ACXD, and nothing here reaches IAM or can be scoped by an IAM policy.\n\n" +
								"**Use the ids the role API returns.** They follow this provider's resource " +
								"names:\n\n" +
								"| resource | permissions |\n|---|---|\n" +
								"| `acxd_flow` | `ds:*Flow`, e.g. `ds:CreateFlow`, `ds:ListFlows` |\n" +
								"| `acxd_application`, its builds and deployments | `ds:*Application*` |\n" +
								"| `acxd_data_request` | `ds:*DataRequest` |\n" +
								"| `acxd_slot_type` | `ds:*SlotType` |\n" +
								"| `acxd_modality` | `ds:*Modality` |\n" +
								"| `acxd_live_sync_script` and its builds and deployments | `ds:*LiveSyncScript*` |\n\n" +
								"Knowledge bases, guardrails, secrets and analytics keep their names " +
								"(`ds:CreateKnowledgeBase`, `ds:ViewAnalytics`).\n\n" +
								"**Do not use the older ids** for those families (`ds:CreateTree`, `ds:CreateIntent`, " +
								"`ds:*Bot`, `ds:*Variable`, `ds:*Slot`, `ds:*Model`, `ds:*Journey`). The service " +
								"accepts them but reads them back under the new names, which Terraform reports as " +
								"an inconsistent result. As of 2026-10, `data.acxd_role_permissions` still lists " +
								"the older ids for those families.\n\n" +
								"**Permission dependencies are checked at use time, not when the role is " +
								"created.** The service accepts a role that grants a permission without one it " +
								"depends on, and the call that needs it later fails with " +
								"`403 \"… missing permission dependency.\"`.",
						},
						"effect": schema.StringAttribute{
							Required:            true,
							MarkdownDescription: "`allow` or `deny`.",
							Validators:          []validator.String{stringOneOf(rolePermissionEffects...)},
						},
						"condition_id": schema.StringAttribute{
							Optional: true,
							MarkdownDescription: "Optional condition from `condition_catalog_json` that narrows " +
								"this grant.",
						},
					},
				},
			},
			"condition_catalog_json": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "`conditionCatalog` as a JSON array string. Kept as JSON on purpose: " +
					"`RoleConditionCatalogEntry` nests `RoleConditions` → `RoleCondition` → " +
					"`RoleConditionOperand`, which Terraform's type system cannot express — the same reason " +
					"`acxd_guardrail.behavior_json` and `acxd_modality.properties_json` are JSON. Drift " +
					"inside this subtree is not detected.",
				// jsonSemanticEquality, as every other JSON attribute here uses: it stops a
				// re-serialization with different key order or whitespace from reading as a change.
				PlanModifiers: []planmodifier.String{jsonSemanticEquality{}},
			},
			"created_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Service-assigned creation timestamp."},
			"updated_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Service-assigned last-modification timestamp."},
			"updated_by": schema.StringAttribute{Computed: true, MarkdownDescription: "Principal the service recorded for the last modification."},
		},
	}
}

func (r *roleResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

// body builds a Create/Update payload. Only fields the config actually set are sent, so a null
// stays absent rather than being sent as an empty value that would clear a console-side edit.
func (m *roleModel) body() (map[string]any, error) {
	out := map[string]any{"name": m.Name.ValueString()}
	if v, ok := configuredString(m.Type); ok {
		out["type"] = v
	}
	if v, ok := configuredString(m.Description); ok {
		out["description"] = v
	}
	if m.Permissions != nil {
		perms := make([]any, 0, len(m.Permissions))
		for _, p := range m.Permissions {
			one := map[string]any{
				"permissionId": p.PermissionID.ValueString(),
				"effect":       p.Effect.ValueString(),
			}
			if v, ok := configuredString(p.ConditionID); ok {
				one["conditionId"] = v
			}
			perms = append(perms, one)
		}
		out["permissions"] = perms
	}
	if v, ok := configuredString(m.ConditionCatalogJSON); ok && v != "" {
		var cat any
		if err := json.Unmarshal([]byte(v), &cat); err != nil {
			return nil, fmt.Errorf("condition_catalog_json is not valid JSON: %w", err)
		}
		out["conditionCatalog"] = cat
	}
	return out, nil
}

// hydrate applies a server response. Shared by Create, Read and Update so the read paths cannot
// drift from one another — the bug class that made analytics_tag import return only its name.
func (m *roleModel) hydrate(b map[string]any) {
	// CAPTURED FIRST, BEFORE ANYTHING IS OVERWRITTEN. The import signal is "prior state carried no
	// name", and hydrate sets `name` a few lines below — so reading it later always says "not an
	// import". The first version of this fix tested it after, and TestAccRole failed identically,
	// which is the ordering bug this comment exists to prevent recurring.
	isImport := m.Name.IsNull() && m.Permissions == nil

	if v, ok := b["roleId"].(string); ok && v != "" {
		m.ID = types.StringValue(v)
	}
	if v, ok := b["name"].(string); ok && v != "" {
		m.Name = types.StringValue(v)
	}
	m.Type = refreshOptionalString(m.Type, b["type"])
	m.Description = refreshOptionalString(m.Description, b["description"])
	m.CreatedAt = refreshOptionalString(m.CreatedAt, b["createdAt"])
	m.UpdatedAt = refreshOptionalString(m.UpdatedAt, b["updatedAt"])
	m.UpdatedBy = refreshOptionalString(m.UpdatedBy, b["updatedBy"])

	// IMPORT EXCEPTION, and it is required rather than a nicety.
	//
	// The rule below is "refresh permissions only when the config manages them", which is right in
	// steady state: adopting a server value into an unmanaged attribute opens a diff no apply can
	// settle. But on `terraform import` there IS no config, so that rule left `permissions` empty and
	// the first plan after importing a role showed a spurious diff listing every grant as new.
	//
	// NOT privilege loss: `body()` omits `permissions` when nil, so an apply would not have sent an
	// empty list. The harm is state that disagrees with the service, which is what ImportStateVerify
	// catches. An earlier draft of this comment claimed grants would be removed; that was overstated.
	//
	// Detected the same way flow detects it for `nodes_json`: on an import read there is no prior
	// state, so `name` is still null. A steady-state read always has it.
	//
	// Found by TestAccRole's ImportStateVerify step, which is precisely the bug that step exists to
	// catch. It is the SAME defect `acxd_programmatic_user` shipped with and had fixed — the pattern
	// repeated here and nothing noticed until there was an acceptance test.
	if isImport {
		if raw, ok := b["permissions"].([]any); ok {
			m.Permissions = hydrateRolePermissions(raw)
		}
	}

	// Only refresh permissions when the config manages them, for the same reason body() omits a
	// null: adopting a server value into an unmanaged attribute opens a diff no apply can settle.
	if m.Permissions != nil {
		if raw, ok := b["permissions"].([]any); ok {
			m.Permissions = hydrateRolePermissions(raw)
		}
	}
	// condition_catalog_json is deliberately NOT refreshed from the server, so it is
	// config-authoritative in steady state — the same call as flow `nodes_json`.
	//
	// The reason is concrete rather than lazy: `refreshDeclaredJSON` projects a server object
	// against the declared one, and it returns the prior value untouched for anything that is not a
	// `map[string]any`. `conditionCatalog` is an ARRAY, so calling it here would look like drift
	// detection and quietly do nothing. Better to not claim it: an out-of-band edit to the
	// condition catalog is invisible to `plan`, which is stated in the attribute description.
}

// hydrateRolePermissions converts the wire form of a permission list. Shared by the import path and
// the steady-state path so the two cannot disagree — the same single-hydrator discipline that stops
// read paths drifting apart elsewhere in this provider.
func hydrateRolePermissions(raw []any) []rolePermissionModel {
	out := make([]rolePermissionModel, 0, len(raw))
	for _, it := range raw {
		pm, ok := it.(map[string]any)
		if !ok {
			continue
		}
		id, _ := pm["permissionId"].(string)
		eff, _ := pm["effect"].(string)
		one := rolePermissionModel{
			PermissionID: types.StringValue(id),
			Effect:       types.StringValue(eff),
			ConditionID:  types.StringNull(),
		}
		if cid, ok := pm["conditionId"].(string); ok && cid != "" {
			one.ConditionID = types.StringValue(cid)
		}
		out = append(out, one)
	}
	return out
}

// settleComputed nulls any Computed attribute the service did not report, because the framework
// rejects an unknown value after apply.
func (m *roleModel) settleComputed() {
	for _, f := range []*types.String{&m.Type, &m.CreatedAt, &m.UpdatedAt, &m.UpdatedBy} {
		if f.IsUnknown() {
			*f = types.StringNull()
		}
	}
}

// ModifyPlan refuses the one change the service would acknowledge and ignore.
func (r *roleResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	refuseIgnoredClear(ctx, req, &resp.Diagnostics, "description", "role", "")
}

func (r *roleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m roleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	body, err := m.body()
	if err != nil {
		resp.Diagnostics.AddError("Invalid role", err.Error())
		return
	}
	res, err := c.Do(ctx, "POST", "/sdk/roles", body)
	if err != nil {
		resp.Diagnostics.AddError("Create role failed", err.Error())
		return
	}
	if res != nil {
		m.hydrate(res.Body)
	}
	if m.ID.IsNull() || m.ID.IsUnknown() || m.ID.ValueString() == "" {
		// Without an id there is nothing to manage, and writing state anyway would strand the role
		// outside Terraform. Names are not unique, so a blind retry would create a duplicate.
		resp.Diagnostics.AddError("Create role returned no roleId",
			"The role may have been created. Check `GET /sdk/roles` before retrying, since a second "+
				"attempt would create a duplicate: role names are not unique server-side.")
		return
	}
	m.settleComputed()
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *roleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m roleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", "/sdk/roles/"+m.ID.ValueString(), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.State.RemoveResource(ctx)
			return
		}
		if isAuthDenial(res, err) {
			authDenialErrorFor(&resp.Diagnostics, c, "role "+m.ID.ValueString(), err)
			return
		}
		// A valid token that is not an account administrator, such as a least-privilege plan token, is
		// refused with the administrator-only 403 (measured 2026-12-19 by the accelerator's CI plan, with
		// x-workspace-id present). The read is no evidence either way, so state is kept, and the warning
		// says why rather than quoting a bare error.
		if requiresAdministrator(res) {
			resp.Diagnostics.AddWarning("Could not read role "+m.ID.ValueString()+" with this token",
				"Roles are account-level, and the service lets only an account administrator read one. "+
					"State is left as-is, so this plan cannot detect drift on the role. Run a plan with an "+
					"administrator token to check it.\n\nResponse: "+err.Error())
			return
		}
		// Tri-state discipline: a failed check is not a deletion. Wrongly concluding a role is gone
		// would propose recreating it, and a duplicate role is an access-control problem.
		resp.Diagnostics.AddWarning("Could not verify role "+m.ID.ValueString(),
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

func (r *roleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m roleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var prior roleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	m.ID = prior.ID // Computed, and not part of the PATCH path body
	body, err := m.body()
	if err != nil {
		resp.Diagnostics.AddError("Invalid role", err.Error())
		return
	}
	// Removing `permissions` from a configuration that managed it revokes the grants. body() omits a
	// null so that an unmanaged list is never sent, but here the plan shows the grants going away,
	// and omitting the field would leave every one of them in force while state reported none.
	if m.Permissions == nil && prior.Permissions != nil {
		body["permissions"] = []any{}
	}
	// A change to workspace_id alone selects a different request header and changes nothing on the
	// role, so it is recorded without a PATCH.
	if priorBody, perr := prior.body(); perr == nil && reflect.DeepEqual(body, priorBody) {
		m.settleComputed()
		m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
		return
	}
	res, err := c.Do(ctx, "PATCH", "/sdk/roles/"+m.ID.ValueString(), body)
	if err != nil {
		resp.Diagnostics.AddError("Update role failed", err.Error())
		return
	}
	if res != nil {
		m.hydrate(res.Body)
	}
	m.settleComputed()
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *roleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m roleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	if res, err := c.Do(ctx, "DELETE", "/sdk/roles/"+m.ID.ValueString(), nil); err != nil {
		// 404 means someone else removed it, which is the state we wanted.
		if res == nil || res.Status != 404 {
			resp.Diagnostics.AddError("Delete role failed", err.Error())
			return
		}
	}
}

// ImportState takes the roleId. Note it is declared `String` in the model rather than a UUID, even
// though live ids look like UUIDs — so nothing here validates the shape.
func (r *roleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}
