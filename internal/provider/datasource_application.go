// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"net/url"
	"sort"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// applicationDataSource reads an application by `id` OR by `name`.
//
// Name lookup is not a convenience — it is the RELIABLE path. GET
// /sdk/applications/{applicationId} returns 400 ValidationException "name is not
// in the expected format." for every application (the path-param
// validator checks the UUID against a *name* pattern; see the long note in
// resource_application.go Read). ListApplications works, so `name` resolves
// entirely through the list and never touches the broken route.
//
// `id` lookup still tries GET-by-id first, because only the full Application shape
// carries `settings` and `flows` — ApplicationSummary in the list response
// deliberately omits them. When GET-by-id fails we fall back to the summary and
// warn, so the data source degrades to "id/name/description known, settings_json
// and flow_ids null" instead of failing the whole plan.
type applicationDataSource struct{ c *client.Client }

// NewApplicationDataSource returns the data.acxd_application factory.
func NewApplicationDataSource() datasource.DataSource { return &applicationDataSource{} }

type applicationDataSourceModel struct {
	WorkspaceID  types.String `tfsdk:"workspace_id"`
	ID           types.String `tfsdk:"id"`
	Name         types.String `tfsdk:"name"`
	Description  types.String `tfsdk:"description"`
	SettingsJSON types.String `tfsdk:"settings_json"`
	FlowIDs      types.List   `tfsdk:"flow_ids"`
}

func (d *applicationDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_application"
}

func (d *applicationDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads an existing ACXD application by `id` or by `name`. Prefer `name`: " +
			"`GET /sdk/applications/{applicationId}` was unreliable on the pre-GA stage (400 ValidationException on a " +
			"valid UUID) and now answers 200, so a name lookup no longer needs to avoid it — but the listing " +
			"already carries every field, so this still resolves from it in one call. " +
			"whereas the name lookup goes through `ListApplications`, which works.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Application UUID. Set exactly one of `id` or `name`.",
			},
			"name": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Application name. Set exactly one of `id` or `name`. Resolved via `ListApplications`.",
			},
			"description": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Application description. Present in both the full read and the list-summary fallback, so it survives a degraded GET-by-id.",
			},
			"settings_json": schema.StringAttribute{
				Computed: true,
				MarkdownDescription: "Application settings as JSON (`languageCodes`, `defaultFlows`, `guardrails`, …). " +
					"Null when only the list summary was readable — the summary shape omits `settings`.",
			},
			"flow_ids": schema.ListAttribute{
				Computed:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "Flow ids attached to this application. Null when only the list summary was readable.",
			},
		},
	}
}

func (d *applicationDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

// ValidateConfig enforces exactly-one-of(id, name) at validate time so the user
// gets a config error rather than a confusing API error during apply. Done by hand
// because the declarative ExactlyOneOf validator lives in
// terraform-plugin-framework-validators, which this provider does not depend on.
func (d *applicationDataSource) ValidateConfig(ctx context.Context, req datasource.ValidateConfigRequest, resp *datasource.ValidateConfigResponse) {
	var m applicationDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Unknown means the value comes from another resource's output and isn't
	// resolvable yet; that's legitimate, so only judge known values.
	hasID := !m.ID.IsNull() && !m.ID.IsUnknown() && m.ID.ValueString() != ""
	hasName := !m.Name.IsNull() && !m.Name.IsUnknown() && m.Name.ValueString() != ""
	unknown := m.ID.IsUnknown() || m.Name.IsUnknown()
	switch {
	case hasID && hasName:
		resp.Diagnostics.AddError("Invalid acxd_application data source",
			"Set exactly one of `id` or `name`, not both.")
	case !hasID && !hasName && !unknown:
		resp.Diagnostics.AddError("Invalid acxd_application data source",
			"One of `id` or `name` must be set.")
	}
}

func (d *applicationDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m applicationDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	id := m.ID.ValueString()
	name := m.Name.ValueString()
	if id == "" && name == "" {
		resp.Diagnostics.AddError("Invalid acxd_application data source", "One of `id` or `name` must be set.")
		return
	}

	// summary holds whatever the list gave us, so a later GET-by-id failure can
	// still be answered from it.
	var summary map[string]any
	if id == "" {
		items, err := dsListAll(ctx, c, "/sdk/applications")
		if err != nil {
			resp.Diagnostics.AddError("Read acxd_application data source failed",
				fmt.Sprintf("Could not list applications to resolve name %q: %s", name, err))
			return
		}
		var matches []map[string]any
		for _, it := range items {
			if n, _ := it["name"].(string); n == name {
				matches = append(matches, it)
			}
		}
		if len(matches) == 0 {
			resp.Diagnostics.AddError("Application not found",
				fmt.Sprintf("No application named %q exists in this workspace.", name))
			return
		}
		if len(matches) > 1 {
			// Duplicates are a real state here, not hypothetical: the
			// 500-on-successful-create bug plus naive retries pile up identically
			// named shells. A read must not silently pick one — that would bind the
			// config to an arbitrary app on each run.
			resp.Diagnostics.AddError("Ambiguous application name",
				fmt.Sprintf("%d applications are named %q. Look the intended one up with `data.acxd_applications` "+
					"and select it by `id` instead (duplicate shells are a known artifact of the "+
					"CreateApplication 500-on-success bug).", len(matches), name))
			return
		}
		summary = matches[0]
		id = firstString(summary, "applicationId", "id")
		if id == "" {
			resp.Diagnostics.AddError("Read acxd_application data source failed",
				fmt.Sprintf("Application %q appears in the listing but carries no applicationId.", name))
			return
		}
	}

	res, err := c.Do(ctx, "GET", "/sdk/applications/"+url.PathEscape(id), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.Diagnostics.AddError("Application not found",
				fmt.Sprintf("No application with id %q exists in this workspace.", id))
			return
		}
		// A rejected credential is not the validator bug below: it says nothing about the
		// path, and falling back would answer with a partial read of a workspace the caller
		// was never allowed to see.
		if isAuthDenial(res, err) {
			authDenialError(&resp.Diagnostics, "data.acxd_application "+id, err)
			return
		}
		// KNOWN SDK BUG (the service): GET-by-id 400s on a valid UUID (and 403s
		// on some routes). Fall back to the listing so the data source still yields
		// id/name/description.
		if res != nil && (res.Status == 400 || res.Status == 403) {
			if summary == nil {
				items, lerr := dsListAll(ctx, c, "/sdk/applications")
				if lerr != nil {
					resp.Diagnostics.AddError("Read acxd_application data source failed",
						fmt.Sprintf("GET-by-id failed (%s) and ListApplications also failed (%s).", err, lerr))
					return
				}
				for _, it := range items {
					if firstString(it, "applicationId", "id") == id {
						summary = it
						break
					}
				}
				if summary == nil {
					resp.Diagnostics.AddError("Application not found",
						fmt.Sprintf("No application with id %q appears in ListApplications.", id))
					return
				}
			}
			// The error is quoted, not just the status: 400 is the known validator bug, but the
			// same branch also catches an unmatched route and a resource-policy denial, and
			// only the body distinguishes them.
			resp.Diagnostics.AddWarning("Partial application read",
				fmt.Sprintf("`settings_json` and `flow_ids` are null — the ListApplications summary shape "+
					"omits them. `id`, `name` and `description` are accurate. A %d here is usually the known "+
					"pre-GA validator bug (the path-param validator checked the UUID against a name pattern); it is fixed, and "+
					"this data source no longer depends on either behaviour.\n\n"+
					"GET-by-id: %s", res.Status, err))
			d.setFromBody(ctx, &m, id, summary, false)
			resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
			return
		}
		resp.Diagnostics.AddError("Read acxd_application data source failed", err.Error())
		return
	}
	d.setFromBody(ctx, &m, id, res.Body, true)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// setFromBody maps an Application (full=true) or ApplicationSummary (full=false)
// onto the model. On a summary, settings/flows are left null rather than empty:
// null says "not readable", whereas an empty list would falsely assert the
// application has no flows attached.
func (d *applicationDataSource) setFromBody(ctx context.Context, m *applicationDataSourceModel, id string, body map[string]any, full bool) {
	m.ID = types.StringValue(id)
	m.Name = dsString(body, "name")
	m.Description = dsString(body, "description")
	if !full {
		m.SettingsJSON = types.StringNull()
		m.FlowIDs = types.ListNull(types.StringType)
		return
	}
	m.SettingsJSON = dsJSONString(body, "settings")
	flows, ok := body["flows"].([]any)
	if !ok {
		m.FlowIDs = types.ListNull(types.StringType)
		return
	}
	ids := make([]string, 0, len(flows))
	for _, f := range flows {
		fm, ok := f.(map[string]any)
		if !ok {
			continue
		}
		if fid, _ := fm["flowId"].(string); fid != "" {
			ids = append(ids, fid)
		}
	}
	// Sort so the value is stable: the API does not promise an order, and an
	// order-only change would otherwise churn anything interpolating this list.
	sort.Strings(ids)
	m.FlowIDs = dsStringList(ctx, ids)
}
