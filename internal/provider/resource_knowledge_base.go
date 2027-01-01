// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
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
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// knowledgeBaseResource manages a KB. VERIFIED LIVE (the service; KB + 10 articles).
//
// Encoded gotcha: a KB is created by NAME and the server returns a
// UUID. Flow nodes and application.default_flows reference the KB by that UUID,
// so downstream configs use `acxd_knowledge_base.kb.id` — the provider surfaces
// the resolved id as a computed attribute (the name→uuid resolution the SDK-apply
// path had to do by hand).
type knowledgeBaseResource struct{ c *client.Client }

func NewKnowledgeBaseResource() resource.Resource { return &knowledgeBaseResource{} }

type kbModel struct {
	ID          types.String `tfsdk:"id"`
	WorkspaceID types.String `tfsdk:"workspace_id"`
	Name        types.String `tfsdk:"name"`
	Type        types.String `tfsdk:"type"`
	Description types.String `tfsdk:"description"`
	LLMJSON     types.String `tfsdk:"llm_json"`

	// THE LANGUAGE ATTRIBUTES EXIST BECAUSE PUBLISHING NEEDS THEM. CreateKnowledgeBase has accepted
	// mainLanguageCode/languageCodes all along and this resource did not expose them, which was
	// harmless until acxd_knowledge_base_publication arrived: a knowledge base with no language is
	// accepted for publication with a 201 and then fails asynchronously, reporting nothing but
	// `status: failed`. Without these attributes the publication resource could never succeed.
	//
	// types.List rather than []types.String for the same reason as the live sync script: Optional and
	// Computed together mean an omitted list arrives UNKNOWN, and a Go slice cannot hold that.
	MainLanguageCode types.String `tfsdk:"main_language_code"`
	LanguageCodes    types.List   `tfsdk:"language_codes"`

	// Response is how the knowledge base answers (kb_response.go).
	Response types.Object `tfsdk:"response"`

	// Optional timeouts. Delete polls because the service reports its async in-progress state as a
	// 400 OR a 409 that no generic retry policy will retry.
	Timeouts *timeoutsDeleteModel `tfsdk:"timeouts"`
}

func (r *knowledgeBaseResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_knowledge_base"
}

func (r *knowledgeBaseResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A knowledge base. `id` is the server UUID — reference it from flows and `default_flows` by id, not by name.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDAttribute(),
			"timeouts":     timeoutsDeleteSchema("3m"),
			"id":           schema.StringAttribute{Computed: true, MarkdownDescription: "Server-assigned KB UUID.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"name":         schema.StringAttribute{Required: true, MarkdownDescription: "Knowledge base name, 1-100 chars matching `^[A-Za-z0-9 _-]+$`. Not unique server-side, and `data.acxd_knowledge_base` refuses an ambiguous name — keep it distinct."},
			"type":         schema.StringAttribute{Required: true, MarkdownDescription: "static|dynamic|articles|custom|integration|documents|connectKnowledgeBase. `connectKnowledgeBase` points at an Amazon Bedrock knowledge base already attached to your Amazon Connect instance; its pointer fields are not part of the public SDK model, so this provider cannot set them."},
			"description": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Human description, max 200 characters. Refreshed on read, so a console edit shows up in `terraform plan`.",
			},
			"main_language_code": schema.StringAttribute{
				Optional: true,
				Computed: true,
				MarkdownDescription: "Primary language, e.g. `en-US`. **Set this if you publish the knowledge " +
					"base**: publication requires a language, and a missing one surfaces only as an asynchronous " +
					"`status: failed`. Server-defaulted, so it reads back populated.",
				Validators:    []validator.String{stringOneOf(sdkLanguageCodes...)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"language_codes": schema.ListAttribute{
				Optional:    true,
				Computed:    true,
				ElementType: types.StringType,
				MarkdownDescription: "Languages this knowledge base serves, e.g. `[\"en-US\"]`. Needed for " +
					"publication, as above. Server-defaulted, so it reads back populated.",
				PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown()},
			},
			"llm_json": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "LLM config JSON: {integrationType, integrationName, modelName, region}. Refreshed on read for the keys you declare, so console edits show up in `terraform plan`. Omit it to leave the current config alone.",
				// Read hydrates this, and the SDK re-serializes with its own key ordering —
				// without semantic comparison every refresh would leave a byte-only diff
				// that no apply can settle.
				PlanModifiers: []planmodifier.String{jsonSemanticEquality{}, nullOnCreate(), stringplanmodifier.UseStateForUnknown()},
			},
			"response": kbResponseSchema(),
		},
	}
}

func (r *knowledgeBaseResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

func (m *kbModel) body() (map[string]any, error) {
	out := map[string]any{"name": m.Name.ValueString(), "type": m.Type.ValueString()}
	if m.Description.ValueString() != "" {
		out["description"] = m.Description.ValueString()
	}
	// WITHOUT THESE, acxd_knowledge_base_publication CAN NEVER SUCCEED. Publishing a knowledge base
	// with no language is accepted with a 201 and then fails asynchronously, reporting only
	// `status: failed`. Isolated with an A/B on two fresh knowledge bases: language only publishes,
	// response-config only fails.
	putIfSet(out, "mainLanguageCode", m.MainLanguageCode)
	if codes := listStrings(m.LanguageCodes); len(codes) > 0 {
		out["languageCodes"] = codes
	}
	if !m.LLMJSON.IsNull() && m.LLMJSON.ValueString() != "" {
		var llm any
		if err := json.Unmarshal([]byte(m.LLMJSON.ValueString()), &llm); err != nil {
			return nil, fmt.Errorf("llm_json is not valid JSON: %w", err)
		}
		out["llm"] = llm
	}
	if r := kbResponseToWire(m.Response); r != nil {
		out["response"] = r
	}
	return out, nil
}

func (r *knowledgeBaseResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m kbModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	body, err := m.body()
	if err != nil {
		resp.Diagnostics.AddError("Invalid knowledge_base", err.Error())
		return
	}
	res, err := c.Do(ctx, "POST", "/sdk/knowledge-bases", body)
	if err != nil {
		resp.Diagnostics.AddError("Create knowledge_base failed", err.Error())
		return
	}
	id := firstString(res.Body, "knowledgeBaseId", "id")
	if id == "" {
		resp.Diagnostics.AddError("Create knowledge_base failed", "response had no knowledgeBaseId")
		return
	}
	m.ID = types.StringValue(id)
	// Optional+Computed: an omitted value is UNKNOWN in the plan, and the framework rejects an unknown
	// after apply. The create response carries the server's defaults, so take them from there.
	m.MainLanguageCode = refreshOptionalString(m.MainLanguageCode, res.Body["mainLanguageCode"])
	if m.MainLanguageCode.IsUnknown() {
		// Neither the config nor the response supplied one. Null rather than unknown: the framework
		// rejects a Computed attribute still unknown after apply.
		m.MainLanguageCode = types.StringNull()
	}
	m.LanguageCodes = resolveServerList(m.LanguageCodes, res.Body["languageCodes"])
	m.Response = kbResponseResolve(m.Response, res.Body["response"])
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *knowledgeBaseResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m kbModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", "/sdk/knowledge-bases/"+m.ID.ValueString(), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.State.RemoveResource(ctx)
			return
		}
		if isAuthDenial(res, err) {
			authDenialError(&resp.Diagnostics, "knowledge_base "+m.ID.ValueString(), err)
			return
		}
		resp.Diagnostics.AddError("Read knowledge_base failed", err.Error())
		return
	}
	// Refresh everything we manage so a console-side rename/retype/description edit shows
	// up as a diff. Previously only `name` was refreshed, so the rest was invisible to
	// `terraform plan` forever.
	if name, ok := res.Body["name"].(string); ok && name != "" {
		m.Name = types.StringValue(name)
	}
	if t, ok := res.Body["type"].(string); ok && t != "" {
		m.Type = types.StringValue(t)
	}
	// `description` is Optional and our write path omits it when empty, so the server
	// reports unset as "" — refreshOptionalString keeps a null state value null instead
	// of flip-flopping `"" -> null` on every plan. (The live KB has description = "".)
	m.Description = refreshOptionalString(m.Description, res.Body["description"])
	// Optional+Computed, so a server-supplied value is legitimate state rather than a diff — and both
	// must be resolved before the state write, or the framework rejects an unknown after apply.
	m.MainLanguageCode = refreshOptionalString(m.MainLanguageCode, res.Body["mainLanguageCode"])
	if m.MainLanguageCode.IsUnknown() {
		// Neither the config nor the response supplied one. Null rather than unknown: the framework
		// rejects a Computed attribute still unknown after apply.
		m.MainLanguageCode = types.StringNull()
	}
	m.LanguageCodes = resolveServerList(m.LanguageCodes, res.Body["languageCodes"])
	if m.LLMJSON.IsNull() || m.LLMJSON.ValueString() == "" {
		// EXCEPTION — import: no prior state, so take the server's llm config verbatim for
		// a faithful snapshot. Skipped when `llm` is absent so a KB without one keeps a
		// null llm_json rather than gaining a phantom "null" string.
		if llm, ok := res.Body["llm"]; ok && llm != nil {
			if b, err := json.Marshal(llm); err == nil {
				m.LLMJSON = types.StringValue(string(b))
			}
		}
	} else {
		// Steady state: only the keys the config declares. The server echoes an llm block
		// with its own defaults filled in, so adopting it wholesale would add keys the
		// config cannot produce → a permanent diff.
		m.LLMJSON = refreshDeclaredJSON(m.LLMJSON, res.Body["llm"])
	}
	m.Response = kbResponseFromWire(res.Body["response"])
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *knowledgeBaseResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m kbModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	body, err := m.body()
	if err != nil {
		resp.Diagnostics.AddError("Invalid knowledge_base", err.Error())
		return
	}
	// `id` is Computed, so the PLAN value is unknown/empty on update — using it built
	// the path "/sdk/knowledge-bases/" (no id), which hits an unmatched route and
	// returns 403 "Missing Authentication Token". The server-assigned id lives in
	// STATE; read it from there.
	var prior kbModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := prior.ID.ValueString()
	if id == "" {
		id = m.ID.ValueString()
	}
	if id == "" {
		resp.Diagnostics.AddError("Update knowledge_base failed", "no knowledge base id in state; cannot PATCH")
		return
	}
	// The response is CAPTURED now rather than discarded: the language attributes are Optional+Computed
	// and the PATCH response is where their resolved values come from.
	clearRemovedString(body, "description", m.Description, prior.Description)
	res, err := c.Do(ctx, "PATCH", "/sdk/knowledge-bases/"+id, body)
	if err != nil {
		resp.Diagnostics.AddError("Update knowledge_base failed", err.Error())
		return
	}
	m.ID = types.StringValue(id)
	// Same as Create: these must not be left unknown after apply.
	if res != nil {
		m.MainLanguageCode = refreshOptionalString(m.MainLanguageCode, res.Body["mainLanguageCode"])
		if m.MainLanguageCode.IsUnknown() {
			// Neither the config nor the response supplied one. Null rather than unknown: the framework
			// rejects a Computed attribute still unknown after apply.
			m.MainLanguageCode = types.StringNull()
		}
		m.LanguageCodes = resolveServerList(m.LanguageCodes, res.Body["languageCodes"])
	}
	var served any
	if res != nil {
		served = res.Body["response"]
	}
	m.Response = kbResponseResolve(m.Response, served)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *knowledgeBaseResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m kbModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	// Knowledge-base creation and deletion are ASYNCHRONOUS service-side. For several seconds
	// after a create the record exists but is not yet deletable, and DELETE answers
	//
	//	400 ValidationException "Knowledge base creation or deletion is still in-progress."
	//
	// Observed live on the first create→destroy cycle: the destroy failed and
	// left a dangling knowledge base plus a stuck state entry, which is exactly the state a
	// `terraform destroy` is supposed to avoid. The generic client retry cannot cover this —
	// it treats 400 as permanent, which is right everywhere else — so the wait lives here.
	deadline := time.Now().Add(timeoutDelete(m.Timeouts, kbDeleteMaxWait))
	for attempt := 1; ; attempt++ {
		res, err := c.Do(ctx, "DELETE", "/sdk/knowledge-bases/"+m.ID.ValueString(), nil)
		if err == nil {
			return
		}
		if res != nil && res.Status == 404 {
			return // already gone — the desired end state either way
		}
		if !kbOperationInProgress(res, err) || time.Now().After(deadline) {
			resp.Diagnostics.AddError("Delete knowledge_base failed", err.Error())
			return
		}
		tflog.Debug(ctx, "knowledge base not yet deletable; waiting", map[string]any{
			"knowledge_base_id": m.ID.ValueString(), "attempt": attempt,
		})
		select {
		case <-ctx.Done():
			// Respect an interrupt rather than burning the rest of the deadline.
			resp.Diagnostics.AddError("Delete knowledge_base interrupted", ctx.Err().Error())
			return
		case <-time.After(kbDeletePoll):
		}
	}
}

// Bounds for the asynchronous-deletion wait above. Generous enough for the observed few
// seconds of in-progress state without hanging a destroy indefinitely.
const (
	kbDeleteMaxWait = 3 * time.Minute
	kbDeletePoll    = 3 * time.Second
)

// kbOperationInProgress reports whether a failed request is the retryable "async operation
// still running" error rather than a real validation error. Matched on the MESSAGE, because the
// service returns the same `__type` for both a real validation failure and this transient one.
//
// TWO STATUSES, NOT ONE. It was written against the 400 observed in and rejected
// everything else, so the 409 the service also uses fell straight through to a hard failure:
//
//	400 ValidationException "Knowledge base creation or deletion is still in-progress."
//	409 ConflictException "Knowledge base creation or deletion is still in-progress." <- missed
//
// The 409 shape surfaced in a live acceptance run: `terraform destroy` failed with
// "there may be dangling resources" and left a knowledge base behind — precisely the outcome the
// poll exists to prevent. A manual retry twenty seconds later returned 204, confirming it was the
// same transient state under a different status.
//
// Keyed on the message and a small status set rather than on status alone, so a genuine
// ConflictException for some unrelated reason still fails fast.
func kbOperationInProgress(res *client.Response, err error) bool {
	if res == nil || err == nil {
		return false
	}
	if res.Status != 400 && res.Status != 409 {
		return false
	}
	return strings.Contains(err.Error(), "still in-progress")
}

func (r *knowledgeBaseResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// firstString returns the first present non-empty string among keys.
func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}
