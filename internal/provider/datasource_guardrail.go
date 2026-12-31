// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// guardrailDataSource reads a guardrail by `name` or `id`.
//
// THE CLEAREST CASE OF THE WHOLE SET. A guardrail is created by name but referenced by UUID:
// `acxd_application.settings.guardrails` is a list of guardrail ids. Without this, attaching a
// guardrail that Terraform does not manage means hardcoding a UUID, or adopting it as a managed
// resource and risking its destruction on the next `terraform destroy`. Same argument as
// `data.acxd_knowledge_base`, which exists for exactly this reason.
type guardrailDataSource struct{ c *client.Client }

// NewGuardrailDataSource returns the data.acxd_guardrail factory.
func NewGuardrailDataSource() datasource.DataSource { return &guardrailDataSource{} }

var guardrailLookup = dsLookup{
	label: "guardrail", typeName: "acxd_guardrail", collection: "/sdk/guardrails",
	idKeys: []string{"guardrailId", "id"}, nameKey: "name", canGetByID: true,
}

type guardrailDataSourceModel struct {
	WorkspaceID types.String `tfsdk:"workspace_id"`
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`

	Description     types.String `tfsdk:"description"`
	Active          types.Bool   `tfsdk:"active"`
	Trigger         types.String `tfsdk:"trigger"`
	IntegrationType types.String `tfsdk:"integration_type"`
	IntegrationName types.String `tfsdk:"integration_name"`
	ModelName       types.String `tfsdk:"model_name"`
	RulesJSON       types.String `tfsdk:"rules_json"`
	CreatedAt       types.String `tfsdk:"created_at"`
	// Mirrors of the resource's attributes.
	ModelType types.String `tfsdk:"model_type"`
	Fallback  types.Object `tfsdk:"fallback_behavior"`
}

func (d *guardrailDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_guardrail"
}

func (d *guardrailDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads a guardrail by `name` or `id`, resolving the name→UUID mapping that " +
			"`acxd_application.settings.guardrails` needs — that attribute takes guardrail **ids**. Use this " +
			"instead of hardcoding a UUID or adopting a guardrail you did not create as a managed resource.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id": schema.StringAttribute{Optional: true, Computed: true,
				MarkdownDescription: "Guardrail UUID. Set exactly one of `id` or `name`. This is the value to put in `settings.guardrails`."},
			"name": schema.StringAttribute{Optional: true, Computed: true,
				MarkdownDescription: "Guardrail name. Set exactly one of `id` or `name`. **Not unique** server-side, so an ambiguous name is an error rather than an arbitrary pick."},
			"description": schema.StringAttribute{Computed: true, MarkdownDescription: "Guardrail description as stored."},
			"active":      schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether the guardrail is enabled. An inactive guardrail attaches but enforces nothing."},
			"trigger": schema.StringAttribute{Computed: true,
				MarkdownDescription: "`input` (user turn) or `output` (model turn) — but **may be null**, and the " +
					"reason is worth knowing. The service accepts `trigger` at the top level *or* per rule, and the " +
					"response echoes back whichever form was used: a guardrail created with a top-level trigger " +
					"reports one here, while one created with only per-rule triggers has no top-level `trigger` key " +
					"at all. Guardrails this provider manages always set it; console-created ones may not. When it " +
					"is null, read the per-rule value out of `rules_json`. (The model declares `trigger` only on the " +
					"guardrail, not on the rule, so this is a model/service divergence.)"},
			"integration_type": schema.StringAttribute{Computed: true, MarkdownDescription: "Model integration backing prompt-based detection, when the guardrail uses one."},
			"integration_name": schema.StringAttribute{Computed: true, MarkdownDescription: "Named integration instance, when set."},
			"model_name":       schema.StringAttribute{Computed: true, MarkdownDescription: "Model used for prompt-based detection, when set."},
			"rules_json": schema.StringAttribute{Computed: true,
				MarkdownDescription: "The rule list as JSON. Left as JSON rather than typed because `GuardrailRule` nests " +
					"`Detection`, `Enforcement` and a behavior **union** — the same reason `acxd_guardrail.behavior_json` " +
					"is JSON on the resource. Read it with `jsondecode()`."},
			"created_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Creation timestamp."},
			"model_type": schema.StringAttribute{Computed: true, MarkdownDescription: "The model an `llmJudge` detection uses, as `acxd_guardrail.model_type` takes it."},
			"fallback_behavior": schema.SingleNestedAttribute{
				Computed:            true,
				MarkdownDescription: "What the application does when a check fails or times out. Null when none is set, and the message then goes through.",
				Attributes: map[string]schema.Attribute{
					"type":                     schema.StringAttribute{Computed: true, MarkdownDescription: "`continue` or `routeToFlow`."},
					"flow_id":                  schema.StringAttribute{Computed: true, MarkdownDescription: "The flow `routeToFlow` redirects to."},
					"state_modifications_json": schema.StringAttribute{Computed: true, MarkdownDescription: "The state changes made when a check fails, as a JSON array. Null when none."},
				},
			},
		},
	}
}

func (d *guardrailDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

func (d *guardrailDataSource) ValidateConfig(ctx context.Context, req datasource.ValidateConfigRequest, resp *datasource.ValidateConfigResponse) {
	var m guardrailDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if !resp.Diagnostics.HasError() {
		guardrailLookup.validate(m.ID, m.Name, &resp.Diagnostics)
	}
}

func (d *guardrailDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m guardrailDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	body := guardrailLookup.fetch(ctx, c, m.ID.ValueString(), m.Name.ValueString(), &resp.Diagnostics)
	if body == nil {
		return
	}
	id := guardrailLookup.resolveID(body, m.ID.ValueString())
	if id == "" {
		resp.Diagnostics.AddError("Read acxd_guardrail data source failed",
			fmt.Sprintf("Guardrail %q was found but carries no guardrailId, so nothing can reference it.", m.Name.ValueString()))
		return
	}
	m.ID = types.StringValue(id)
	m.Name = dsString(body, "name")
	m.Description = dsString(body, "description")
	m.Active = dsBool(body, "active")
	m.Trigger = dsString(body, "trigger")
	m.IntegrationType = dsString(body, "integrationType")
	m.IntegrationName = dsString(body, "integrationName")
	m.ModelName = dsString(body, "modelName")
	m.RulesJSON = dsJSONString(body, "rules")
	m.CreatedAt = dsString(body, "createdAt")
	m.ModelType = refreshKeyedString(types.StringNull(), body["modelType"])
	m.Fallback = guardrailFallbackFromWire(types.ObjectNull(guardrailFallbackAttrTypes), body["fallbackBehavior"])
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
