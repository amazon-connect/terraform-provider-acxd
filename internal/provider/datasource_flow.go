// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// ---------------------------------------------------------------------------
// Shared data-source plumbing.
//
// Data sources exist so a config can REFERENCE something it does not own — an
// application built in the console, a KB created by another team — instead of adopting
// it as a managed resource, which is the anti-pattern the design doc calls out.
//
// The read-only direction changes one rule from the resources: a resource that
// cannot verify existence must PRESERVE state (never infer deletion — see the
// `existence` tri-state in refresh_helpers.go). A data source has no state to
// preserve, so the equivalent safe behavior is to FAIL LOUDLY. Returning an
// empty/zero result on an inconclusive API call would silently feed nulls into
// whatever config interpolated it, so every path below either resolves a real
// object or emits an error diagnostic.
// ---------------------------------------------------------------------------

// Compile-time interface assertions, same idea as the resource ones in
// provider_test.go but they must live here: a data source that forgets Configure
// still satisfies datasource.DataSource, so it would compile fine and then nil-panic
// on first Read. Asserting WithConfigure makes that a build error instead.
// The two exactly-one-of lookups additionally assert WithValidateConfig, so their
// ValidateConfig can never be silently dropped by a signature change.
var (
	_ datasource.DataSourceWithConfigure      = &flowDataSource{}
	_ datasource.DataSourceWithConfigure      = &applicationDataSource{}
	_ datasource.DataSourceWithConfigure      = &applicationsDataSource{}
	_ datasource.DataSourceWithConfigure      = &knowledgeBaseDataSource{}
	_ datasource.DataSourceWithConfigure      = &dataRequestDataSource{}
	_ datasource.DataSourceWithConfigure      = &slotTypeDataSource{}
	_ datasource.DataSourceWithValidateConfig = &applicationDataSource{}
	_ datasource.DataSourceWithValidateConfig = &knowledgeBaseDataSource{}
)

// dsConfigureClient extracts the shared *client.Client the provider publishes in
// DataSourceData (same instance the resources get from ResourceData).
//
// Returns nil when ProviderData is not set yet: the framework calls Configure
// before the provider is configured (e.g. during validate), and returning nil
// without a diagnostic is the documented way to no-op that pass.
func dsConfigureClient(req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) *client.Client {
	if req.ProviderData == nil {
		return nil
	}
	c, ok := req.ProviderData.(*client.Client)
	if !ok {
		// Unlike the resources' bare type assertion, report instead of panicking:
		// a panic inside a plugin surfaces to the user as an opaque crash.
		resp.Diagnostics.AddError(
			"Unexpected provider data type",
			fmt.Sprintf("Expected *client.Client, got %T. This is a bug in the ACXD provider.", req.ProviderData),
		)
		return nil
	}
	return c
}

// dsListAll pages a /sdk collection to completion and returns every item.
//
// The resources' own list helpers read only the first page (they were written for
// small workspaces); a data source that looks something up BY NAME must see the
// whole collection or it will report a false "not found" for anything past page 1.
// maxResults is deliberately not sent — the cap differs per domain (500 for
// applications, 100 for knowledge-bases) and an over-large value 400s.
func dsListAll(ctx context.Context, c *client.Client, collection string) ([]map[string]any, error) {
	var out []map[string]any
	next := ""
	// Hard page cap: a server that echoes the same nextToken back would otherwise
	// spin forever. Truncating instead would be worse than erroring — it produces a
	// wrong "not found" for a name that really does exist.
	for page := 0; page < 50; page++ {
		p := collection
		if next != "" {
			p += "?nextToken=" + url.QueryEscape(next)
		}
		res, err := c.Do(ctx, "GET", p, nil)
		if err != nil {
			return nil, err
		}
		if res == nil {
			// listFindErr guards this and this function did not, which is a panic waiting for the
			// first (nil, nil) return: a data source reading res.Body here would crash the plugin
			// and surface as "plugin exited unexpectedly" rather than as a diagnostic.
			return nil, fmt.Errorf("GET %s returned neither a response nor an error", p)
		}
		items, ok := res.Body["items"].([]any)
		if !ok {
			return nil, fmt.Errorf("GET %s returned no `items` array", collection)
		}
		for _, it := range items {
			if m, ok := it.(map[string]any); ok {
				out = append(out, m)
			}
		}
		tok, _ := res.Body["nextToken"].(string)
		if tok == "" {
			return out, nil // the only clean end: a page that says there is no more data
		}
		if tok == next {
			// A REPEATED TOKEN IS AN ERROR, NOT THE END. This used to `return out, nil`, which is
			// precisely the silent truncation the comment above says is worse than erroring —
			// a data source would report success while omitting every later page, and a caller
			// filtering that list by name would conclude a record does not exist. listFindErr
			// already treated a repeated token as unwalkable; these two had to agree.
			return nil, fmt.Errorf(
				"GET %s returned the same nextToken twice, so the listing cannot be walked to the end",
				collection)
		}
		next = tok
	}
	return nil, fmt.Errorf("GET %s did not terminate after 50 pages (nextToken loop?)", collection)
}

// dsString reads a string field, mapping absent/empty/wrong-typed to null so an
// unset optional field shows as null rather than "".
func dsString(body map[string]any, key string) types.String {
	if s, ok := body[key].(string); ok && s != "" {
		return types.StringValue(s)
	}
	return types.StringNull()
}

// dsBool reads a bool field, mapping absent/wrong-typed to null.
func dsBool(body map[string]any, key string) types.Bool {
	if b, ok := body[key].(bool); ok {
		return types.BoolValue(b)
	}
	return types.BoolNull()
}

// dsJSONString re-marshals a nested API object/array back to a JSON string for the
// *_json passthrough attributes. Go map marshaling sorts keys, so the result is
// stable across reads and won't churn a config that interpolates it.
func dsJSONString(body map[string]any, key string) types.String {
	v, ok := body[key]
	if !ok || v == nil {
		return types.StringNull()
	}
	b, err := json.Marshal(v)
	if err != nil {
		return types.StringNull()
	}
	return types.StringValue(string(b))
}

// dsStringList converts a slice of strings into a framework list. An empty (but
// present) input yields an empty list, not null: "this application has no flows
// attached" is a different fact from "unknown", and `length(...) == 0` should work
// in either case.
func dsStringList(ctx context.Context, vals []string) types.List {
	l, diags := types.ListValueFrom(ctx, types.StringType, vals)
	if diags.HasError() {
		return types.ListNull(types.StringType)
	}
	return l
}

// ---------------------------------------------------------------------------
// data.acxd_flow
// ---------------------------------------------------------------------------

// flowDataSource reads a flow by its alpha flowId.
//
// Read-only, so none of the write-path normalization applies: `nodes_json` here is
// exactly what the SDK stores (its own key ordering included). Feeding it straight
// into an `acxd_flow.nodes_json` is fine — that attribute carries the
// jsonSemanticEquality plan modifier, so the SDK's ordering does not force a
// replace.
type flowDataSource struct{ c *client.Client }

// NewFlowDataSource returns the data.acxd_flow factory.
func NewFlowDataSource() datasource.DataSource { return &flowDataSource{} }

// Independent of resource_flow.go's slotTypeModel on purpose: the tfsdk tags
// happen to match today, but a data source must not break when the managed
// resource's model evolves.
type flowDSSlotTypeModel struct {
	Name      types.String `tfsdk:"name"`
	Type      types.String `tfsdk:"type"`
	Sensitive types.Bool   `tfsdk:"sensitive"`
	// AIDescription mirrors the resource's slot_types[].ai_description.
	AIDescription types.String `tfsdk:"ai_description"`
	Regex         types.String `tfsdk:"regex"`
	Examples      types.List   `tfsdk:"examples"`
}

type flowDataSourceModel struct {
	WorkspaceID  types.String          `tfsdk:"workspace_id"`
	ID           types.String          `tfsdk:"id"`
	FlowID       types.String          `tfsdk:"flow_id"`
	Description  types.String          `tfsdk:"description"`
	Untrained    types.Bool            `tfsdk:"untrained"`
	MainLanguage types.String          `tfsdk:"main_language_code"`
	NodesJSON    types.String          `tfsdk:"nodes_json"`
	SlotTypes    []flowDSSlotTypeModel `tfsdk:"slot_types"`
	// Mirrors of the resource's flow-level fields (flow_fields.go).
	Metadata         types.Object `tfsdk:"metadata"`
	ContextVariables types.List   `tfsdk:"context_variables"`
	MCPJSON          types.String `tfsdk:"mcp_json"`
}

func (d *flowDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_flow"
}

func (d *flowDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads an existing ACXD flow by `flow_id`. Use this to reference a flow built in the console " +
			"instead of adopting it as a managed `acxd_flow`.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Same as `flow_id`.",
			},
			"flow_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Alpha flow id to look up (e.g. `exampleAuthenticateUser`).",
			},
			"description":        schema.StringAttribute{Computed: true, MarkdownDescription: "Human description."},
			"untrained":          schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether Lex NLU training is skipped for this flow."},
			"main_language_code": schema.StringAttribute{Computed: true, MarkdownDescription: "Primary language code (e.g. `en-US`)."},
			"nodes_json": schema.StringAttribute{
				Computed: true,
				MarkdownDescription: "UUID→node map as JSON, exactly as stored by the SDK. Safe to feed into " +
					"`acxd_flow.nodes_json`: that attribute compares JSON semantically, so the SDK's key ordering " +
					"does not trigger a replace.",
			},
			"slot_types": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "Flow-level slot declarations, required for `user_choice` elicitation.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"name":           schema.StringAttribute{Computed: true, MarkdownDescription: "Slot name the flow's nodes elicit into."},
						"type":           schema.StringAttribute{Computed: true, MarkdownDescription: "Built-in slot type (e.g. `NLX.AlphaNumeric`, `NLX.Date`) or the name of a custom `acxd_slot_type`."},
						"ai_description": schema.StringAttribute{Computed: true, MarkdownDescription: "The slot's AI description."},
						"sensitive":      schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether the captured value is redacted in transcripts and logs."},
						"regex":          schema.StringAttribute{Computed: true, MarkdownDescription: "The regular expression the captured value must match. Null when unset."},
						"examples":       schema.ListAttribute{Computed: true, ElementType: types.StringType, MarkdownDescription: "Example values for the slot. Null when none."},
					},
				},
			},
			"metadata": schema.SingleNestedAttribute{
				Computed:            true,
				MarkdownDescription: "The flow's folder `path` and `tags`. Null when the flow has neither.",
				Attributes: map[string]schema.Attribute{
					"path": schema.StringAttribute{Computed: true, MarkdownDescription: "Folder path."},
					"tags": schema.ListAttribute{Computed: true, ElementType: types.StringType, MarkdownDescription: "Tags."},
				},
			},
			"context_variables": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "Context variables the flow declares. Null when none.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"name": schema.StringAttribute{Computed: true, MarkdownDescription: "Variable name."},
						"type": schema.StringAttribute{Computed: true, MarkdownDescription: "`text`, `number` or `boolean`."},
					},
				},
			},
			"mcp_json": schema.StringAttribute{Computed: true, MarkdownDescription: "The flow's MCP configuration as JSON. Null when unset."},
		},
	}
}

func (d *flowDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

func (d *flowDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m flowDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	flowID := m.FlowID.ValueString()
	if flowID == "" {
		resp.Diagnostics.AddError("Invalid acxd_flow data source", "`flow_id` must be a non-empty string.")
		return
	}
	res, err := c.Do(ctx, "GET", "/sdk/flows/"+url.PathEscape(flowID), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.Diagnostics.AddError("Flow not found", fmt.Sprintf("No flow with flow_id %q exists in this workspace.", flowID))
			return
		}
		resp.Diagnostics.AddError("Read acxd_flow data source failed", err.Error())
		return
	}

	m.ID = types.StringValue(flowID)
	m.FlowID = types.StringValue(flowID)
	m.Description = dsString(res.Body, "description")
	m.Untrained = dsBool(res.Body, "untrained")
	m.MainLanguage = dsString(res.Body, "mainLanguageCode")
	m.NodesJSON = dsJSONString(res.Body, "nodes")
	m.SlotTypes = nil
	if sts, ok := res.Body["slotTypes"].([]any); ok {
		for _, it := range sts {
			sm, ok := it.(map[string]any)
			if !ok {
				continue
			}
			sens, _ := sm["sensitive"].(bool)
			m.SlotTypes = append(m.SlotTypes, flowDSSlotTypeModel{
				Name:          dsString(sm, "name"),
				Type:          dsString(sm, "type"),
				Sensitive:     types.BoolValue(sens),
				AIDescription: dsString(sm, "aiDescription"),
				Regex:         refreshKeyedString(types.StringNull(), sm["regex"]),
				Examples:      refreshKeyedList(types.ListNull(types.StringType), sm["examples"]),
			})
		}
	}
	m.Metadata = flowMetadataFromWire(types.ObjectNull(flowMetadataAttrTypes), res.Body["metadata"])
	m.ContextVariables = flowContextVariablesFromWire(types.ListNull(flowContextVariableType()), res.Body["contextVariables"])
	m.MCPJSON = flowMCPFromWire(types.StringNull(), res.Body["mcp"])
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
