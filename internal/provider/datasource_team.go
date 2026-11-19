// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// teamDataSource reads the caller's team.
//
// WHAT A "TEAM" ACTUALLY IS, because the name is the least informative in this API: it is an **Amazon
// Connect instance**. `teamId` is the instance ARN, verified:
//
//	GET /sdk/team -> {"teamId":"arn:aws:connect:ca-central-1:…:instance/1a2b3c4d-…","name":"Team",…}
//
// So the containment is team ⊃ workspace ⊃ application, three nested things with four names between
// them: a workspace's id is `workspaceId` here and `applicationId` in the console, while
// `application` is the conversational application, which the console's own API calls `bots`.
//
// That also explains the authorization behavior that confused us for a day: an `x-api-key` is
// authorized at TEAM level, not per workspace, which is why one key reaches every workspace on the
// instance and `x-workspace-id` selects a working context rather than a boundary.
//
// THERE IS NO INPUT AND NO LIST. `GetTeam` takes no arguments — one team per credential, derived from
// the key. So this data source has nothing to look up by; it answers "which Connect instance am I
// talking to?", which is otherwise not discoverable from the SDK at all:
// `GET /sdk/workspaces/{id}` returns `createdAt`, `name`, `tags`, `updatedAt`, `workspaceId` and no
// `teamId`, so a workspace cannot be traced to its instance through this API.
//
// NO CORRESPONDING RESOURCE, DELIBERATELY. `CreateTeam` exists (`POST /sdk/team`) but takes
// `name`/`email`/`firstName`/`lastName` — it creates a team AND its first human user, which is tenant
// onboarding rather than infrastructure. Terraform should not own that.
type teamDataSource struct{ c *client.Client }

// NewTeamDataSource returns the data.acxd_team factory.
func NewTeamDataSource() datasource.DataSource { return &teamDataSource{} }

type teamDataSourceModel struct {
	WorkspaceID types.String `tfsdk:"workspace_id"`
	ID          types.String `tfsdk:"id"`
	TeamID      types.String `tfsdk:"team_id"`
	Name        types.String `tfsdk:"name"`
	CreatedAt   types.String `tfsdk:"created_at"`
	UpdatedAt   types.String `tfsdk:"updated_at"`
}

func (d *teamDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_team"
}

func (d *teamDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The caller's **team**, which is an Amazon Connect **instance** — `team_id` is the " +
			"instance ARN.\n\n" +
			"The containment is `team` ⊃ `workspace` ⊃ `application`. An API key is authorized at " +
			"team level, not per workspace, which is why one key can reach every workspace on the instance " +
			"and `workspace_id` selects a working context rather than a boundary.\n\n" +
			"`GetTeam` takes no arguments — there is one team per credential — so this data source has " +
			"nothing to look up by. It answers *\"which Connect instance am I talking to?\"*, which the SDK " +
			"exposes nowhere else: `GET /sdk/workspaces/{id}` does not return `teamId`.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Constant `team`. Present because Terraform expects data sources to have an `id`.",
			},
			"team_id": schema.StringAttribute{
				Computed: true,
				// A PLAIN STRING, NOT A UUID, AND THAT IS THE POINT. `team.smithy` declares
				// `teamId: UUIDv4`, but the wire value is an ARN
				// (arn:aws:connect:<region>:<account>:instance/<uuid>). A client that enforced the
				// declared type would reject a valid response. Typing it as
				// a string here means the mismatch cannot break this provider whichever way the
				// service resolves it.
				MarkdownDescription: "The Amazon Connect **instance ARN** — e.g. " +
					"`arn:aws:connect:ca-central-1:123456789012:instance/<uuid>`.\n\n" +
					"Note the model declares this field as `UUIDv4` while the service returns an ARN. It is " +
					"typed as a plain string here so that discrepancy cannot break a plan whichever way the " +
					"service resolves it.",
			},
			"name":       schema.StringAttribute{Computed: true, MarkdownDescription: "Team display name. Defaults to the literal `Team` on a freshly provisioned instance."},
			"created_at": schema.StringAttribute{Computed: true, MarkdownDescription: "When the team record was created."},
			"updated_at": schema.StringAttribute{Computed: true, MarkdownDescription: "When the team record was last modified."},
		},
	}
}

func (d *teamDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

func (d *teamDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m teamDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", "/sdk/team", nil)
	if err != nil {
		// A data source errors rather than degrading: it has no prior state to protect, and
		// interpolating nulls into a configuration is worse than failing the plan.
		resp.Diagnostics.AddError("Read acxd_team data source failed", err.Error())
		return
	}
	if res == nil {
		resp.Diagnostics.AddError("Read acxd_team data source failed",
			"GET /sdk/team returned neither a response nor an error")
		return
	}
	m.ID = types.StringValue("team")
	m.TeamID = dsString(res.Body, "teamId")
	m.Name = dsString(res.Body, "name")
	m.CreatedAt = dsString(res.Body, "createdAt")
	m.UpdatedAt = dsString(res.Body, "updatedAt")
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
