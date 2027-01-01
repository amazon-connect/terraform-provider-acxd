// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// splitTwoPartID parses a "parent/child" composite import id. Sub-resources here
// are keyed on a PAIR (parent id + own id) and neither is derivable from the
// other, so a single-string passthrough import leaves the parent attribute null
// — which builds a path with an empty segment (e.g. /sdk/applications//builds/x,
// an unmatched route that returns a misleading 403 "Missing Authentication
// Token") and makes the first plan want to replace a live resource.
func splitTwoPartID(id, parentLabel, childLabel string) (string, string, error) {
	parts := strings.Split(id, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf(
			"expected import id in the form %q, got %q; a %s cannot be located without its %s",
			parentLabel+"/"+childLabel, id, childLabel, parentLabel)
	}
	return parts[0], parts[1], nil
}

// kbArticleResource manages a KB article (Q&A). VERIFIED LIVE (the service; 10 articles).
// Sub-resource of a knowledge base: keyed by (knowledge_base_id, article_id).
type kbArticleResource struct{ c *client.Client }

func NewKBArticleResource() resource.Resource { return &kbArticleResource{} }

type kbArticleModel struct {
	ID              types.String   `tfsdk:"id"`
	WorkspaceID     types.String   `tfsdk:"workspace_id"`
	KnowledgeBaseID types.String   `tfsdk:"knowledge_base_id"`
	Question        types.String   `tfsdk:"question"`
	Responses       []types.String `tfsdk:"responses"`
	Tags            []types.String `tfsdk:"tags"`
}

func (r *kbArticleResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_knowledge_base_article"
}

func (r *kbArticleResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A knowledge base article (question + text responses).",
		Attributes: map[string]schema.Attribute{
			"workspace_id":      workspaceIDAttribute(),
			"id":                schema.StringAttribute{Computed: true, MarkdownDescription: "Server article id.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"knowledge_base_id": schema.StringAttribute{Required: true, MarkdownDescription: "Parent KB id (e.g. acxd_knowledge_base.kb.id)."},
			"question": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The question this article answers; retrieval matches the caller's utterance against it. Sent as `question.text`, max 240 characters.",
			},
			"responses": schema.ListAttribute{
				Required:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "One or more text responses.",
			},
			"tags": schema.ListAttribute{
				Optional:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "Up to 5 classification tags (1–256 chars each) for grouping and filtering articles.",
			},
		},
	}
}

func (r *kbArticleResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

func (m *kbArticleModel) body() map[string]any {
	responses := make([]any, 0, len(m.Responses))
	for _, resp := range m.Responses {
		responses = append(responses, map[string]any{"type": "text", "body": resp.ValueString()})
	}
	out := map[string]any{
		"question":  map[string]any{"text": m.Question.ValueString()},
		"responses": responses,
	}
	if len(m.Tags) > 0 {
		tags := make([]any, 0, len(m.Tags))
		for _, t := range m.Tags {
			tags = append(tags, t.ValueString())
		}
		out["tags"] = tags
	}
	return out
}

func (r *kbArticleResource) base(m *kbArticleModel) string {
	return "/sdk/knowledge-bases/" + m.KnowledgeBaseID.ValueString() + "/articles"
}

func (r *kbArticleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m kbArticleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "POST", r.base(&m), m.body())
	if err != nil {
		resp.Diagnostics.AddError("Create article failed", err.Error())
		return
	}
	id := firstString(res.Body, "articleId", "id")
	if id == "" {
		resp.Diagnostics.AddError("Create article failed", "response had no articleId")
		return
	}
	m.ID = types.StringValue(id)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *kbArticleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m kbArticleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", r.base(&m)+"/"+m.ID.ValueString(), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.State.RemoveResource(ctx)
			return
		}
		// A rejected credential is not drift: fail rather than degrade into the fallback,
		// which would preserve state and report a clean plan on an unread workspace.
		if isAuthDenial(res, err) {
			authDenialError(&resp.Diagnostics, "knowledge base article "+m.ID.ValueString(), err)
			return
		}
		// Mirror the tri-state fallback the other LIST-fallback readers use (the `existence`
		// type lives in refresh_helpers.go): an unmatched/blocked route answers 403 "Missing
		// Authentication Token", which says nothing about whether the article exists. Fall
		// back to LIST-and-filter, and when THAT is also unavailable keep state — never infer
		// deletion from a failed check (doing so would make the next plan re-CREATE 10 live
		// articles).
		if res != nil && (res.Status == 403 || res.Status == 405) {
			lr := r.findInList(ctx, &m)
			switch lr.found {
			case existsYes:
				r.hydrate(&m, lr.item)
				m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
				resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
			case existsNo:
				resp.State.RemoveResource(ctx)
			case existsUnknown:
				if lr.authDenied() {
					authDenialError(&resp.Diagnostics, "knowledge base article "+m.ID.ValueString(), lr.err)
					return
				}
				degradedReadWarning(&resp.Diagnostics, "knowledge base article "+m.ID.ValueString(), err, lr)
				m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
				resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
			}
			return
		}
		resp.Diagnostics.AddError("Read article failed", err.Error())
		return
	}
	r.hydrate(&m, res.Body)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// hydrate copies the server's view of an article into the model, so both drift
// detection and `terraform import` (where there is no prior state at all) produce
// a faithful snapshot instead of an empty shell that plans as a replace.
func (r *kbArticleResource) hydrate(m *kbArticleModel, body map[string]any) {
	if body == nil {
		return
	}
	if q, ok := body["question"].(map[string]any); ok {
		if text, ok := q["text"].(string); ok && text != "" {
			m.Question = types.StringValue(text)
		}
	}
	if raw, ok := body["responses"].([]any); ok {
		responses := make([]types.String, 0, len(raw))
		for _, it := range raw {
			// Only the `body` text is modeled; type/messageId/metadata are SDK-side
			// bookkeeping the provider re-supplies on write.
			if rm, ok := it.(map[string]any); ok {
				if b, ok := rm["body"].(string); ok {
					responses = append(responses, types.StringValue(b))
				}
			}
		}
		if len(responses) > 0 {
			m.Responses = responses
		}
	}
	// tags is Optional (not Computed): only fill it on import, where it is unset.
	// Refreshing it every read would fight config that legitimately omits tags.
	if len(m.Tags) == 0 {
		if raw, ok := body["tags"].([]any); ok {
			for _, it := range raw {
				if s, ok := it.(string); ok {
					m.Tags = append(m.Tags, types.StringValue(s))
				}
			}
		}
	}
}

// findInList locates the article in its KB's listing — the read path when GET-by-id is
// unavailable. existsUnknown means "couldn't tell", not "absent", and the carried failure is
// what lets Read report the status and body instead of a bare "could not verify".
func (r *kbArticleResource) findInList(ctx context.Context, m *kbArticleModel) listResult {
	res, err := scopedClient(r.c, m.WorkspaceID).Do(ctx, "GET", r.base(m), nil)
	if err != nil {
		return listResult{found: existsUnknown, res: res, err: err}
	}
	if res == nil {
		return listResult{found: existsUnknown,
			err: fmt.Errorf("GET %s returned neither a response nor an error", r.base(m))}
	}
	items, ok := res.Body["items"].([]any)
	if !ok {
		return listResult{found: existsUnknown, res: res, // unexpected shape — inconclusive, not "absent"
			err: fmt.Errorf("GET %s → %d: response carried no \"items\" array", r.base(m), res.Status)}
	}
	for _, it := range items {
		am, ok := it.(map[string]any)
		if !ok {
			continue
		}
		if id, _ := am["articleId"].(string); id == m.ID.ValueString() {
			return listResult{found: existsYes, item: am}
		}
	}
	return listResult{found: existsNo}
}

func (r *kbArticleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m kbArticleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	// `id` is Computed → the PLAN value is unknown/empty on update, which would build a
	// path with no article id (that pattern returns a misleading 403 "Missing
	// Authentication Token" from API Gateway). Take the server-assigned id from STATE.
	// Same bug class as application.Update / knowledge_base.Update.
	var prior kbArticleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := prior.ID.ValueString()
	if id == "" {
		id = m.ID.ValueString()
	}
	if id == "" {
		resp.Diagnostics.AddError("Update article failed", "no article id in state; cannot PATCH")
		return
	}
	body := m.body()
	// body() omits an empty list, which a PATCH reads as "keep"; `[]` is what clears it.
	if len(m.Tags) == 0 && len(prior.Tags) > 0 {
		body["tags"] = []any{}
	}
	if _, err := c.Do(ctx, "PATCH", r.base(&m)+"/"+id, body); err != nil {
		resp.Diagnostics.AddError("Update article failed", err.Error())
		return
	}
	m.ID = types.StringValue(id)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *kbArticleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m kbArticleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	if res, err := c.Do(ctx, "DELETE", r.base(&m)+"/"+m.ID.ValueString(), nil); err != nil {
		if res == nil || res.Status != 404 {
			resp.Diagnostics.AddError("Delete article failed", err.Error())
		}
	}
}

// ImportState takes a COMPOSITE id "knowledgeBaseId/articleId": an article is a
// sub-resource and its GET path needs both halves, so a plain passthrough of one
// id can't work here.
//
//	terraform import acxd_knowledge_base_article.a0 <kbUuid>/<articleUuid>
func (r *kbArticleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	kbID, articleID, err := splitTwoPartID(req.ID, "knowledgeBaseId", "articleId")
	if err != nil {
		resp.Diagnostics.AddError("Invalid knowledge base article import id", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("knowledge_base_id"), kbID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), articleID)...)
}
