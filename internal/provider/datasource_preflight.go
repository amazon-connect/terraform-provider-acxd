// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

// data.acxd_application_preflight — the same cross-resource checks as the build gate, but readable on
// every plan.
//
// WHY THIS EXISTS, and it is a gap found by using the provider rather than by reading it. The gate on
// `acxd_application_build` only runs when a build is CUT. Renaming or deleting a context variable
// without touching a flow changes no flow, so `content_hash` does not change, so no build is cut, so
// nothing is checked — and the build already deployed silently stops being valid. Measured exactly that
// way on a ten-resource application: the variable was replaced, no build followed, and no diagnostic appeared
// anywhere.
//
// A build resource cannot fix that. Terraform only asks it to act when its own attributes change. What
// CAN run every time is a data source, which is read on every plan and refresh:
//
//	data "acxd_application_preflight" "assistant" {
//	  application_id = acxd_application.assistant.id
//	}
//
//	check "agent_references_resolve" {
//	  assert {
//	    condition     = data.acxd_application_preflight.assistant.ok
//	    error_message = data.acxd_application_preflight.assistant.summary
//	  }
//	}
//
// A `check` block warns without blocking, which is the right severity for something that reports on the
// world rather than on the configuration — and it surfaces on `plan`, so the problem is visible before
// anyone wonders why the application stopped answering.
//
// COSTS API CALLS ON EVERY PLAN, which is why it is a data source a caller adds rather than something
// wired into every build's Read. Reading one application means a GET per attached flow plus a GET per
// data request plus three LISTs — around twenty calls for a ten-flow application. Opting in makes that the
// caller's choice; making it implicit would tax every plan whether or not anyone wanted the check.
//
// NEVER FAILS THE READ. Findings are DATA, not diagnostics: `ok` and `findings` are attributes, so a
// caller decides the severity with a `check`, a `precondition`, or by ignoring them. If the workspace
// cannot be read at all, that IS an error — a data source with no prior state to protect should not
// interpolate a confident `ok = true` it has not established.

import (
	"context"
	"fmt"
	"strings"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type preflightDataSource struct{ c *client.Client }

// NewApplicationPreflightDataSource returns the data.acxd_application_preflight factory.
func NewApplicationPreflightDataSource() datasource.DataSource { return &preflightDataSource{} }

type preflightFindingModel struct {
	Severity types.String `tfsdk:"severity"`
	Summary  types.String `tfsdk:"summary"`
	Detail   types.String `tfsdk:"detail"`
}

type preflightDataSourceModel struct {
	WorkspaceID   types.String            `tfsdk:"workspace_id"`
	ID            types.String            `tfsdk:"id"`
	ApplicationID types.String            `tfsdk:"application_id"`
	OK            types.Bool              `tfsdk:"ok"`
	Summary       types.String            `tfsdk:"summary"`
	ErrorCount    types.Int64             `tfsdk:"error_count"`
	WarningCount  types.Int64             `tfsdk:"warning_count"`
	Findings      []preflightFindingModel `tfsdk:"findings"`
}

func (d *preflightDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_application_preflight"
}

func (d *preflightDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Checks an application's flows for references that resolve to nothing, and " +
			"returns the result as **data** rather than as a diagnostic — so a `check` block can report it " +
			"on every plan.\n\n" +
			"`acxd_application_build` runs the same checks, but only when a build is cut. Delete or rename " +
			"a context variable without touching a flow and no build follows, so nothing is checked while " +
			"the deployed build quietly stops being valid. This is what closes that:\n\n" +
			"```terraform\n" +
			"data \"acxd_application_preflight\" \"assistant\" {\n" +
			"  application_id = acxd_application.assistant.id\n" +
			"}\n\n" +
			"check \"agent_references_resolve\" {\n" +
			"  assert {\n" +
			"    condition     = data.acxd_application_preflight.assistant.ok\n" +
			"    error_message = data.acxd_application_preflight.assistant.summary\n" +
			"  }\n" +
			"}\n```\n\n" +
			"**Two limits worth knowing before adopting it.**\n\n" +
			"*It reports on the NEXT plan, not the apply that breaks something.* Terraform reads a data " +
			"source during **plan**, against the world before anything is applied — so the apply that " +
			"deletes a context variable passes its own check and the following plan is what fires. A " +
			"`precondition` does not help; it reads the same plan-time value.\n\n" +
			"That is why there are three layers rather than one, and the delay only affects this one:\n\n" +
			"| layer | fires | severity |\n|---|---|---|\n" +
			"| `acxd_application_build`\u0027s gate, when the hash covers the referenced resources | during the " +
			"breaking apply | blocks the build |\n" +
			"| `acxd_context_variable`\u0027s delete guard | during the breaking apply, naming the flow | warns |\n" +
			"| this data source in a `check` | the next plan | warns |\n\n" +
			"So a deleted-or-renamed context variable is reported synchronously by the delete guard; this " +
			"data source is what catches the cases the other two cannot see.\n\n" +
			"*It costs API calls on every plan.* One `GET` for the application, one per attached flow, three " +
			"listings, and one `GET` per data request — the listing does not carry `responseSchema`, which " +
			"the field check needs. **Measured at ~21 calls and ~7 seconds** for a 10-flow, " +
			"7-data-request application. That is why this is an opt-in data source rather than something wired " +
			"into every build\u0027s refresh, which would tax every plan whether or not you wanted the check.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The application id this checked.",
			},
			"application_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Application to check (e.g. `acxd_application.assistant.id`).",
			},
			"ok": schema.BoolAttribute{
				Computed: true,
				MarkdownDescription: "True when nothing was found that would stop the application serving — " +
					"specifically, no **error**-severity finding. Warnings do not clear it to false, because a " +
					"warning here means \"this check could not be certain\", not \"this is broken\".",
			},
			"summary": schema.StringAttribute{
				Computed: true,
				MarkdownDescription: "One-line human summary, suitable as a `check` block's `error_message`. " +
					"Names the first problem and how many others there are.",
			},
			"error_count":   schema.Int64Attribute{Computed: true, MarkdownDescription: "Findings that will stop the application serving."},
			"warning_count": schema.Int64Attribute{Computed: true, MarkdownDescription: "Findings this check could not be certain about."},
			"findings": schema.ListNestedAttribute{
				Computed: true,
				MarkdownDescription: "Everything found, errors first then warnings, each in a stable order so " +
					"the list does not churn between plans.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"severity": schema.StringAttribute{Computed: true, MarkdownDescription: "`error` or `warning`."},
					"summary":  schema.StringAttribute{Computed: true, MarkdownDescription: "What is wrong, in one line."},
					"detail":   schema.StringAttribute{Computed: true, MarkdownDescription: "The full explanation, including how to fix it."},
				}},
			},
		},
	}
}

func (d *preflightDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

func (d *preflightDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m preflightDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	in, err := gatherPreflight(ctx, c, m.ApplicationID.ValueString())
	if err != nil {
		// THE ONE CASE THAT IS AN ERROR. Unlike the build gate — which proceeds unchecked rather than
		// blocking a build it could not verify — a data source that could not read the workspace has
		// nothing honest to return. Reporting `ok = true` here would be a confident answer it never
		// established, and a `check` block would go green on it.
		resp.Diagnostics.AddError("acxd_application_preflight could not read the workspace",
			err.Error()+"\n\nThis data source reports on the live workspace, so it cannot answer without "+
				"reading it. Nothing is implied about the application itself.")
		return
	}
	findings := preflightApplication(in)

	var errs, warns int
	// Errors first, so the summary names the most important one and the list reads worst-first.
	ordered := make([]flowFinding, 0, len(findings))
	for _, f := range findings {
		if f.fatal {
			ordered = append(ordered, f)
			errs++
		}
	}
	for _, f := range findings {
		if !f.fatal {
			ordered = append(ordered, f)
			warns++
		}
	}

	m.ID = m.ApplicationID
	m.OK = types.BoolValue(errs == 0)
	m.ErrorCount = types.Int64Value(int64(errs))
	m.WarningCount = types.Int64Value(int64(warns))
	m.Findings = make([]preflightFindingModel, 0, len(ordered))
	for _, f := range ordered {
		sev := "warning"
		if f.fatal {
			sev = "error"
		}
		m.Findings = append(m.Findings, preflightFindingModel{
			Severity: types.StringValue(sev),
			Summary:  types.StringValue(f.summary),
			Detail:   types.StringValue(f.detail),
		})
	}
	m.Summary = types.StringValue(preflightSummary(ordered, errs, warns))
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// preflightSummary builds the one-liner a `check` block shows. It names the first problem rather than
// only counting, because "1 error" tells a reader nothing they can act on.
func preflightSummary(ordered []flowFinding, errs, warns int) string {
	if len(ordered) == 0 {
		return "every reference in this application's flows resolves"
	}
	first := ordered[0].summary
	// The detail's first line usually names the flow and the missing thing; worth carrying into a
	// one-liner that may be all a caller sees in `plan` output.
	if line := strings.SplitN(ordered[0].detail, "\n", 2)[0]; line != "" && len(line) < 200 {
		first = first + " — " + line
	}
	switch {
	case errs > 0 && warns > 0:
		return fmt.Sprintf("%s (%d error(s), %d warning(s))", first, errs, warns)
	case errs > 1:
		return fmt.Sprintf("%s (and %d more error(s))", first, errs-1)
	case errs == 1:
		return first
	default:
		return fmt.Sprintf("%s (%d warning(s), no errors)", first, warns)
	}
}
