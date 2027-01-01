// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// secretResource manages a workspace secret — referenced from flows and data-requests as
// `{name:NLX.Secret}` so a credential never has to appear in a flow definition.
//
// Modeled from secrets.smithy and exercised by the acceptance suite.
//
// This is the resource the typed migration mattered most for. On the old generic
// fields_json base, the docs told users to put `secretValue` inside a free-form blob — so
// the secret was one un-marked attribute away from being printed in plan output, and the
// provider could not treat it specially because it could not see it. Now `value` is its
// own attribute: Sensitive, and write-only at the API.
//
// KEEPING THE SECRET OUT OF STATE. Sensitive only redacts CLI output; `value` still lands in
// state in cleartext. `value_wo` is a Terraform write-only argument (Terraform 1.11+): Terraform
// never stores it in plan or state, and the provider reads it from config at apply time. Nothing
// is lost by that, because the provider never reads secretValue back (the service returns it in plaintext since
// 2026-12, which must not reach state), so drift on the value was never
// detectable. Changing a write-only value is invisible to plan, which is what `value_wo_version`
// is for: bump it to rotate. `value` stays for Terraform versions before 1.11; set exactly one.
type secretResource struct{ c *client.Client }

var _ resource.ResourceWithValidateConfig = &secretResource{}

func NewSecretResource() resource.Resource { return &secretResource{} }

type secretModel struct {
	ID             types.String `tfsdk:"id"`
	WorkspaceID    types.String `tfsdk:"workspace_id"`
	Name           types.String `tfsdk:"name"`
	Value          types.String `tfsdk:"value"`
	ValueWO        types.String `tfsdk:"value_wo"`
	ValueWOVersion types.Int64  `tfsdk:"value_wo_version"`
	Description    types.String `tfsdk:"description"`
	IsSensitive    types.Bool   `tfsdk:"is_sensitive"`
}

func (r *secretResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_secret"
}

func (r *secretResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A workspace secret, referenced from flows and data-requests as `{<name>:NLX.Secret}`. " +
			"**Keep the secret out of state:** with Terraform 1.11 or later, set `value_wo` (write-only: Terraform " +
			"never stores it in plan or state) and bump `value_wo_version` to rotate it. `value` is still " +
			"supported for older Terraform versions, but Terraform stores it in state in cleartext (it is only " +
			"redacted in CLI output), so use an encrypted remote backend if you use it.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Same as `name`.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Secret name, used in the `{<name>:NLX.Secret}` reference. Changing it replaces the secret.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			// Optional rather than Required now that `value_wo` is an alternative; ValidateConfig
			// requires exactly one of the two. State-compatible: existing state keeps its value.
			"value": schema.StringAttribute{
				Optional:  true,
				Sensitive: true,
				MarkdownDescription: "The secret value. Set exactly one of `value` and `value_wo`; prefer `value_wo`. " +
					"Sensitive, so redacted in CLI output, but **stored in state in cleartext**. The API never " +
					"returns it, so the provider cannot detect out-of-band changes to the value.",
			},
			"value_wo": schema.StringAttribute{
				Optional:  true,
				Sensitive: true,
				WriteOnly: true,
				MarkdownDescription: "The secret value, as a **write-only** argument (Terraform 1.11 or later): " +
					"Terraform never stores it in plan or state. Set exactly one of `value` and `value_wo`. " +
					"A change to it alone does not show in a plan; change `value_wo_version` to send a new value.",
			},
			"value_wo_version": schema.Int64Attribute{
				Optional: true,
				MarkdownDescription: "Change this (for example, increment it) to send a new `value_wo`. Terraform " +
					"cannot see changes to a write-only value, so this is how a rotation reaches the service. " +
					"Only valid with `value_wo`.",
			},
			"description": schema.StringAttribute{
				Optional: true,
				Computed: true,
				MarkdownDescription: "What the secret is for. Not sensitive and returned by the API, unlike `value` — " +
					"so describe the credential here, never restate it. Omit it to leave the current one alone. The API ignores a request to clear it, so `\"\"` on a secret that has one fails at plan time.",
				PlanModifiers: []planmodifier.String{nullOnCreate(), stringplanmodifier.UseStateForUnknown()},
			},
			// No framework Default: the write path OMITS isSensitive when the config does not
			// set it, so the value that lands is the service's, not ours. Declaring a default
			// would start sending one — a behavior change on a domain nothing has exercised
			// live yet.
			"is_sensitive": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				MarkdownDescription: "Service-side sensitivity flag (controls redaction in ACXD's own logs). " +
					"Assigned by the service when omitted, and read back from the write response rather than assumed. " +
					"Independent of Terraform's `Sensitive`, which only governs CLI output.",
			},
		},
	}
}

func (r *secretResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

// ValidateConfig requires exactly one of `value` and `value_wo` at plan time, once all three
// attributes are known: an unknown value can still turn out null (see anyUnknown).
func (r *secretResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m secretModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if anyUnknown(m.Value, m.ValueWO, m.ValueWOVersion) {
		return
	}
	if err := writeOnlyPairError("", !m.Value.IsNull(), !m.ValueWO.IsNull(), !m.ValueWOVersion.IsNull()); err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("value_wo"), "Invalid acxd_secret configuration", err.Error())
	}
}

// withWriteOnlyFromConfig copies `value_wo` from the config into the model. A write-only value is
// null in the plan by design; the config is the only place it exists during apply.
func (m *secretModel) withWriteOnlyFromConfig(ctx context.Context, cfg tfsdk.Config, diags *diag.Diagnostics) {
	var c secretModel
	diags.Append(cfg.Get(ctx, &c)...)
	m.ValueWO = c.ValueWO
}

// secretValue is what goes on the wire: the write-only value when it is set, else `value`.
func (m *secretModel) secretValue() string {
	if !m.ValueWO.IsNull() && !m.ValueWO.IsUnknown() {
		return m.ValueWO.ValueString()
	}
	return m.Value.ValueString()
}

func (m *secretModel) body() map[string]any {
	out := map[string]any{
		"name":        m.Name.ValueString(),
		"secretValue": m.secretValue(),
	}
	if m.Description.ValueString() != "" {
		out["description"] = m.Description.ValueString()
	}
	if !m.IsSensitive.IsNull() && !m.IsSensitive.IsUnknown() {
		out["isSensitive"] = m.IsSensitive.ValueBool()
	}
	return out
}

// resolveIsSensitive settles the Computed `is_sensitive` after a write, WITHOUT guessing.
//
// The defect this replaces: both write paths set `true` whenever the config was silent, while
// body() OMITS isSensitive from the request in exactly that case — so state asserted a value the
// service had never been told and might not hold. Nothing caught it, because the attribute is
// Optional+Computed, so an empty-plan check passes on whatever state says, and this resource has
// no import step to compare against (the provider never reads secretValue back, so ImportStateVerify
// cannot pass at all).
//
// Order matters. A config-supplied value is kept untouched, because it is the PLANNED value and
// the framework rejects post-apply state that differs from it ("Provider produced inconsistent
// result after apply"). Only when the config is silent does the service become the authority:
// take it from the write response, and ask if the response did not carry it.
func (r *secretResource) resolveIsSensitive(ctx context.Context, m *secretModel, res *client.Response, diags *diag.Diagnostics) {
	if !m.IsSensitive.IsNull() && !m.IsSensitive.IsUnknown() {
		return // the practitioner set it; the plan value stands
	}
	if res != nil {
		if v, ok := res.Body["isSensitive"].(bool); ok {
			m.IsSensitive = types.BoolValue(v)
			return
		}
	}
	if g, err := scopedClient(r.c, m.WorkspaceID).Do(ctx, "GET", "/sdk/secrets/"+m.Name.ValueString(), nil); err == nil && g != nil {
		if v, ok := g.Body["isSensitive"].(bool); ok {
			m.IsSensitive = types.BoolValue(v)
			return
		}
	}
	// Neither the write response nor a follow-up read reported it, and a Computed attribute
	// cannot be left unknown after apply. Record false and say so, rather than silently
	// inventing a value: the next refresh adopts whatever the service really holds.
	m.IsSensitive = types.BoolValue(false)
	diags.AddWarning("Could not determine is_sensitive for secret "+m.Name.ValueString(),
		"Neither the write response nor a follow-up read reported `isSensitive`, so state records "+
			"`false` because a computed attribute cannot stay unknown. The next `terraform refresh` "+
			"or plan adopts the service's value.")
}

func (r *secretResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m secretModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	m.withWriteOnlyFromConfig(ctx, req.Config, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "POST", "/sdk/secrets", m.body())
	if err != nil {
		resp.Diagnostics.AddError("Create secret failed", err.Error())
		return
	}
	m.ID = m.Name
	r.resolveIsSensitive(ctx, &m, res, &resp.Diagnostics)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	// The framework nulls write-only attributes in state anyway; clearing it here keeps the
	// model from ever carrying the secret toward state.
	m.ValueWO = types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *secretResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m secretModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", "/sdk/secrets/"+m.Name.ValueString(), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.State.RemoveResource(ctx)
			return
		}
		// A rejected credential is not drift: fail rather than degrade into the fallback,
		// which would preserve state and report a clean plan on an unread workspace.
		if isAuthDenial(res, err) {
			authDenialError(&resp.Diagnostics, "secret "+m.Name.ValueString(), err)
			return
		}
		if res != nil && (res.Status == 400 || res.Status == 403 || res.Status == 405) {
			lr := listFindErr(ctx, c, "/sdk/secrets", "name", m.Name.ValueString())
			switch lr.found {
			case existsYes:
				m.ID = m.Name      // keep the identifier populated even on a degraded read
				m.hydrate(lr.item) // the LIST item is a full object (minus the value) — hydrate
				m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
				resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
			case existsNo:
				resp.State.RemoveResource(ctx)
			case existsUnknown:
				if lr.authDenied() {
					authDenialError(&resp.Diagnostics, "secret "+m.Name.ValueString(), lr.err)
					return
				}
				degradedReadWarning(&resp.Diagnostics, "secret "+m.Name.ValueString(), err, lr)
				m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
				resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
			}
			return
		}
		resp.Diagnostics.AddError("Read secret failed", err.Error())
		return
	}
	m.ID = m.Name
	m.hydrate(res.Body)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// hydrate copies the server state onto the model. Shared by the normal read and the
// LIST-fallback read so the two paths cannot drift.
//
// DELIBERATELY NOT refreshed: `value`. The API does not return secretValue, so there is
// nothing to compare against — and writing the response over state would blank the value,
// making the next apply push an empty secret. Consequence, documented rather than hidden:
// a value changed outside Terraform is INVISIBLE to `plan`. Rotate by changing the config,
// or taint the resource.
func (m *secretModel) hydrate(b map[string]any) {
	m.Description = refreshOptionalString(m.Description, b["description"])
	if v, ok := b["isSensitive"].(bool); ok {
		m.IsSensitive = types.BoolValue(v)
	}
}

// ModifyPlan refuses the one change the service would acknowledge and ignore.
func (r *secretResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	refuseIgnoredClear(ctx, req, &resp.Diagnostics, "description", "secret", "", "name", "workspace_id")
}

func (r *secretResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m secretModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	m.withWriteOnlyFromConfig(ctx, req.Config, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	body := m.body()
	delete(body, "name") // identifier is in the path
	res, err := c.Do(ctx, "PATCH", "/sdk/secrets/"+m.Name.ValueString(), body)
	if err != nil {
		resp.Diagnostics.AddError("Update secret failed", err.Error())
		return
	}
	m.ID = m.Name
	r.resolveIsSensitive(ctx, &m, res, &resp.Diagnostics)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	// The framework nulls write-only attributes in state anyway; clearing it here keeps the
	// model from ever carrying the secret toward state.
	m.ValueWO = types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *secretResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m secretModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	if res, err := c.Do(ctx, "DELETE", "/sdk/secrets/"+m.Name.ValueString(), nil); err != nil {
		if res == nil || res.Status != 404 {
			resp.Diagnostics.AddError("Delete secret failed", err.Error())
		}
	}
}

// ImportState imports by name. NOTE: `value` is not imported — the provider never reads it back
// — so an imported secret has a null value and the first plan will show setting it. That is
// correct and unavoidable, not a provider bug.
func (r *secretResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("name"), req, resp)
	resp.Diagnostics.AddWarning(
		"Secret value cannot be imported",
		"The provider does not read `secretValue` back, so the imported resource has no value. "+
			"Set `value_wo` (with `value_wo_version`) or `value` in config before applying, or the next apply will send an empty secret.")
}
