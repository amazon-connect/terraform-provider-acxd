// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"net/url"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// knowledgeBaseDataSource reads a KB by `name` or by `id`.
//
// The name→uuid resolution is the whole point: a KB is created by
// NAME but every reference to it — flow knowledge nodes,
// `application.settings.defaultFlows` — needs the server-assigned UUID. Without
// this data source, referencing a KB that Terraform does not manage forces you to
// either hardcode a UUID or adopt the KB as a managed resource (and risk
// destroying a KB full of articles). Unlike ListApplications, the KB list returns
// the FULL KnowledgeBase shape, so a name lookup needs no second call.
type knowledgeBaseDataSource struct{ c *client.Client }

// NewKnowledgeBaseDataSource returns the data.acxd_knowledge_base factory.
func NewKnowledgeBaseDataSource() datasource.DataSource { return &knowledgeBaseDataSource{} }

type knowledgeBaseDataSourceModel struct {
	WorkspaceID    types.String `tfsdk:"workspace_id"`
	ID             types.String `tfsdk:"id"`
	Name           types.String `tfsdk:"name"`
	Type           types.String `tfsdk:"type"`
	Description    types.String `tfsdk:"description"`
	LLMJSON        types.String `tfsdk:"llm_json"`
	MainLanguage   types.String `tfsdk:"main_language_code"`
	CreationStatus types.String `tfsdk:"creation_status"`
	// Response mirrors the resource's response settings.
	Response types.Object `tfsdk:"response"`
}

func (d *knowledgeBaseDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_knowledge_base"
}

func (d *knowledgeBaseDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads a knowledge base by `name` or `id`, resolving the name→UUID mapping that flow " +
			"knowledge nodes and `application.settings.defaultFlows` require. Use this instead of " +
			"adopting a KB you did not create as a managed resource.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Knowledge base UUID. Set exactly one of `id` or `name`. Reference this from flows/default_flows.",
			},
			"name": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Knowledge base name. Set exactly one of `id` or `name`.",
			},
			"type":               schema.StringAttribute{Computed: true, MarkdownDescription: "static|dynamic|articles|custom|integration|documents."},
			"description":        schema.StringAttribute{Computed: true, MarkdownDescription: "Knowledge base description as stored, max 200 characters."},
			"llm_json":           schema.StringAttribute{Computed: true, MarkdownDescription: "LLM config as JSON: `{integrationType, integrationName, modelName, region}`."},
			"main_language_code": schema.StringAttribute{Computed: true, MarkdownDescription: "Primary language the knowledge base answers in (e.g. `en-US`)."},
			"creation_status":    schema.StringAttribute{Computed: true, MarkdownDescription: "Server-reported creation status; a KB may not be queryable until this completes."},
			"response": schema.SingleNestedAttribute{
				Computed:            true,
				MarkdownDescription: "How the knowledge base answers. Null when the service holds no response settings.",
				Attributes: map[string]schema.Attribute{
					"k":                    schema.Int64Attribute{Computed: true, MarkdownDescription: "How many passages are retrieved for an answer (top-k)."},
					"min_confidence_score": schema.Float64Attribute{Computed: true, MarkdownDescription: "The confidence a passage needs to be used, 0 to 100."},
					"summarize":            schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether the answer is a summary of the passages."},
					"temperature":          schema.Float64Attribute{Computed: true, MarkdownDescription: "Sampling temperature for the answer."},
					"top_p":                schema.Float64Attribute{Computed: true, MarkdownDescription: "Nucleus sampling (top-p) for the answer."},
				},
			},
		},
	}
}

func (d *knowledgeBaseDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

// ValidateConfig enforces exactly-one-of(id, name) at validate time (hand-written:
// the declarative ExactlyOneOf validator lives in a module this provider does not
// depend on).
func (d *knowledgeBaseDataSource) ValidateConfig(ctx context.Context, req datasource.ValidateConfigRequest, resp *datasource.ValidateConfigResponse) {
	var m knowledgeBaseDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	hasID := !m.ID.IsNull() && !m.ID.IsUnknown() && m.ID.ValueString() != ""
	hasName := !m.Name.IsNull() && !m.Name.IsUnknown() && m.Name.ValueString() != ""
	unknown := m.ID.IsUnknown() || m.Name.IsUnknown()
	switch {
	case hasID && hasName:
		resp.Diagnostics.AddError("Invalid acxd_knowledge_base data source", "Set exactly one of `id` or `name`, not both.")
	case !hasID && !hasName && !unknown:
		resp.Diagnostics.AddError("Invalid acxd_knowledge_base data source", "One of `id` or `name` must be set.")
	}
}

func (d *knowledgeBaseDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m knowledgeBaseDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	id := m.ID.ValueString()
	name := m.Name.ValueString()
	if id == "" && name == "" {
		resp.Diagnostics.AddError("Invalid acxd_knowledge_base data source", "One of `id` or `name` must be set.")
		return
	}

	var body map[string]any
	if id != "" {
		res, err := c.Do(ctx, "GET", "/sdk/knowledge-bases/"+url.PathEscape(id), nil)
		if err != nil {
			if res != nil && res.Status == 404 {
				resp.Diagnostics.AddError("Knowledge base not found",
					fmt.Sprintf("No knowledge base with id %q exists in this workspace.", id))
				return
			}
			resp.Diagnostics.AddError("Read acxd_knowledge_base data source failed", err.Error())
			return
		}
		body = res.Body
	} else {
		items, err := dsListAll(ctx, c, "/sdk/knowledge-bases")
		if err != nil {
			resp.Diagnostics.AddError("Read acxd_knowledge_base data source failed",
				fmt.Sprintf("Could not list knowledge bases to resolve name %q: %s", name, err))
			return
		}
		var matches []map[string]any
		for _, it := range items {
			if n, _ := it["name"].(string); n == name {
				matches = append(matches, it)
			}
		}
		if len(matches) == 0 {
			resp.Diagnostics.AddError("Knowledge base not found",
				fmt.Sprintf("No knowledge base named %q exists in this workspace.", name))
			return
		}
		if len(matches) > 1 {
			// KB names are not enforced unique by the SDK. Picking one silently would
			// bind flows to an arbitrary KB — and which one could change between runs.
			resp.Diagnostics.AddError("Ambiguous knowledge base name",
				fmt.Sprintf("%d knowledge bases are named %q. Select by `id` instead.", len(matches), name))
			return
		}
		body = matches[0]
	}

	resolved := firstString(body, "knowledgeBaseId", "id")
	if resolved == "" {
		resolved = id
	}
	if resolved == "" {
		resp.Diagnostics.AddError("Read acxd_knowledge_base data source failed",
			fmt.Sprintf("Knowledge base %q was found but carries no knowledgeBaseId.", name))
		return
	}
	m.ID = types.StringValue(resolved)
	m.Name = dsString(body, "name")
	m.Type = dsString(body, "type")
	m.Description = dsString(body, "description")
	m.LLMJSON = dsJSONString(body, "llm")
	m.MainLanguage = dsString(body, "mainLanguageCode")
	m.CreationStatus = dsString(body, "creationStatus")
	m.Response = kbResponseFromWire(body["response"])
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
