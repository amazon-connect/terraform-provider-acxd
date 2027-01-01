// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// dataRequestResource manages an ACXD data-request (external webhook, inline, etc).
//
// Encoded gotchas:
// - request/response schemas are sent as written, `isSensitive` included. The runtime redacts a
// logged payload whose schema marks anything `isSensitive: true` (measured live 2026-12-04). It
// used to be stripped on write because, in August 2026, the runtime's strict validator rejected
// it; the runtime now removes the keyword itself before validating, so stripping only removed
// the redaction. Update keeps an `isSensitive` the configuration leaves out (see
// data_request_sensitive.go).
// - `webhook.version` is accepted and kept in state, but the SERVICE IGNORES IT.
// The SDK does not support a version field at all. So
// this is not a provider workaround for a dropped field, as it was once
// described: setting it has no effect on the wire. It stays because
// `webhook_json` must pass unmodeled keys through, and because Read never
// refreshes the typed block, so a configured value is stable rather than
// diff-churning.
//
// The webhook itself has two front doors — the typed `webhook` block and the
// free-form `webhook_json` string (for MCP and `provider`) — that both feed buildWebhookBody. See
// data_request_webhook.go for the whole story.
type dataRequestResource struct {
	c *client.Client
}

func NewDataRequestResource() resource.Resource { return &dataRequestResource{} }

type dataRequestModel struct {
	ID            types.String `tfsdk:"id"`
	WorkspaceID   types.String `tfsdk:"workspace_id"`
	DataRequestID types.String `tfsdk:"data_request_id"`
	Type          types.String `tfsdk:"type"`
	// Webhook is a POINTER so "block absent" is distinguishable from "block present
	// but all-null" — that distinction is the exactly-one-of check. A value type
	// would make an unset block indistinguishable from an empty one.
	Webhook        *webhookModel `tfsdk:"webhook"`
	WebhookJSON    types.String  `tfsdk:"webhook_json"`
	RequestSchema  types.String  `tfsdk:"request_schema"`
	ResponseSchema types.String  `tfsdk:"response_schema"`
	Sensitive      types.Bool    `tfsdk:"sensitive"`
}

func (r *dataRequestResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_data_request"
}

func (r *dataRequestResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "An ACXD data-request.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Same as `data_request_id`; the SDK uses the caller-supplied id.",
				// Keep the known state value: a bare Computed id re-plans as "known after
				// apply" every time, creating a phantom diff that never converges.
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"data_request_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Stable id/variableId referenced by flow data_request nodes (e.g. `exampleGetPolicy`).",
			},
			"type": schema.StringAttribute{
				Optional: true,
				Computed: true,
				// NO schema Default, and `object` being the value body() sends is not a reason
				// to add one. A Default is re-applied on every plan whose CONFIG value is null,
				// overriding the prior state the framework had already carried forward
				// (fwserver.PlanResourceChange → fwschemadata.TransformDefaults keys only on
				// the config). `type` is one of six enum values (dataRequests.smithy:79) and
				// Read hydrates whatever the server returns, so a data-request created as
				// `number` in the console and adopted by a config that omits `type` would plan
				// number → object and Update WOULD PATCH it — silently rewriting the shape of
				// the value every flow binding it expects. The write path resolves the default
				// instead; the cost is `(known after apply)` on create, which is cosmetic.
				MarkdownDescription: "Shape of the value the data-request returns: `text`, `number`, `boolean`, " +
					"`list<text>`, `object` or `list<object>`. Omitting it writes `object`.",
			},
			// The typed front door. Optional, mutually exclusive with webhook_json —
			// enforced by ValidateConfig and again in buildWebhookBody.
			"webhook": webhookSchemaAttribute(),
			"webhook_json": schema.StringAttribute{
				// Was Required before the typed `webhook` block landed. Relaxed to
				// Optional so the two can be mutually exclusive; exactly-one-of is
				// enforced by ValidateConfig, so a config with neither still errors —
				// at plan time now, rather than as a framework "missing required
				// attribute". Relaxing Required→Optional is state-compatible: every
				// existing state has a value here, so it keeps planning "No changes".
				Optional: true,
				// Sensitive: `environments.*.headers[]` routinely carries auth material
				// (our own application puts `x-nlx-shared-secret` here). Verified:
				// the shared secret appears 7× in cleartext in a local terraform.tfstate.
				// Sensitive suppresses CLI output; state itself must still be protected
				// (use an encrypted remote backend). This is exactly the all-or-nothing
				// bluntness the typed `webhook` block fixes: there, only
				// `headers[].value` is sensitive.
				Sensitive: true,
				// NOT DEPRECATED. It was, with "will be removed in v1.0", but it is the only way to configure
				// the webhook shapes the typed block does not model: MCP and `provider`. Flow-module data
				// requests (GA 2026-10-27) are modeled by the typed block since the SDK model restored them
				// (2026-10-29), but import still lands them here (hydrateImportedWebhook), as it does MCP and
				// `provider`. Prefer the typed block where it fits.
				MarkdownDescription: "Webhook config as JSON, passed through verbatim. **Use it for the webhook shapes the typed `webhook` " +
					"block does not model**: MCP (`mcp`) and `provider`. Importing such a data request fills this attribute, and so " +
					"does importing a flow-module data request (`implementation = \"flow-module\"`), although the typed block's " +
					"`flow_module` now models those. For `external`, `inline-static` and `flow-module` webhooks prefer the typed " +
					"block, which validates `method`/`implementation` at plan time and marks only header values sensitive. Set exactly " +
					"one of the two. Note the service silently ACCEPTS AND IGNORES keys it does not recognize, so a typo here returns " +
					"success and changes nothing. Marked sensitive as a whole: `headers[]` typically holds shared secrets.",
				PlanModifiers: []planmodifier.String{jsonSemanticEquality{}},
			},
			"request_schema": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "JSON Schema for the request payload, sent as written. Marking any property `isSensitive = true` redacts the logged request payload. On an existing data request, an `isSensitive` the configuration leaves out keeps the current value, including one set in the console. Omit it to leave the current schema alone. The API cannot remove a schema; to accept any object, set `jsonencode({ type = \"object\" })`.",
				PlanModifiers:       []planmodifier.String{jsonSemanticEquality{}, nullOnCreate(), stringplanmodifier.UseStateForUnknown()},
			},
			"response_schema": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "JSON Schema for the response, sent as written. Marking a property `isSensitive = true` redacts the logged response payload and that value wherever it is used later in the conversation. On an existing data request, an `isSensitive` the configuration leaves out keeps the current value, including one set in the console. Omit it to leave the current schema alone. The API cannot remove a schema; to accept any object, set `jsonencode({ type = \"object\" })`.",
				PlanModifiers:       []planmodifier.String{jsonSemanticEquality{}, nullOnCreate(), stringplanmodifier.UseStateForUnknown()},
			},
			// Optional+Computed with the server authoritative, like acxd_slot_type `sensitive`. The
			// service stores a PATCH that leaves `sensitive` out as false (measured live 2026-12-04),
			// so before this attribute existed every update turned off a flag set in the console.
			// UseNonNullStateForUnknown carries the adopted value into an update's plan; Update
			// falls back to the service's current value when there is none to carry.
			"sensitive": schema.BoolAttribute{
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseNonNullStateForUnknown()},
				MarkdownDescription: "The service's sensitivity flag for this data request's payload. Omitted on create, it is " +
					"`false`. On an existing data request, omitting it keeps the current value, including one set in the " +
					"console. A change to `workspace_id` replaces the data request, and the plan refuses that while the " +
					"data request is sensitive and this attribute is omitted. A replacement Terraform forces by itself, " +
					"through `-replace`, `replace_triggered_by` or a taint, creates the data request from configuration " +
					"alone, so set `true` explicitly wherever it matters, and `false` to turn it off. The server's value " +
					"is adopted on read.",
			},
		},
	}
}

func (r *dataRequestResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

// body builds the SDK request body.
func (m *dataRequestModel) body() (map[string]any, error) {
	out := map[string]any{"dataRequestId": m.DataRequestID.ValueString()}
	if m.Type.ValueString() != "" {
		out["type"] = m.Type.ValueString()
	} else {
		out["type"] = "object"
	}
	// ONE builder, two front doors (`webhook` typed / `webhook_json`). Never
	// construct the webhook value anywhere else.
	wh, err := buildWebhookBody(m.Webhook, m.WebhookJSON)
	if err != nil {
		return nil, err
	}
	out["webhook"] = wh
	for key, raw := range map[string]types.String{"requestSchema": m.RequestSchema, "responseSchema": m.ResponseSchema} {
		if raw.IsNull() || raw.ValueString() == "" {
			continue
		}
		var sc any
		if err := json.Unmarshal([]byte(raw.ValueString()), &sc); err != nil {
			return nil, fmt.Errorf("%s is not valid JSON: %w", key, err)
		}
		out[key] = sc
	}
	// Never send an unknown as a value, and never send a null as false: the service stores a
	// missing `sensitive` as false, so Update resolves it to the current value before this runs.
	if isKnown(m.Sensitive) {
		out["sensitive"] = m.Sensitive.ValueBool()
	}
	return out, nil
}

func (r *dataRequestResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m, cfg dataRequestModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	// Write-only header values are null in the plan; the config is where they live during apply.
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	m.Webhook.withWriteOnlyFrom(cfg.Webhook)
	c := scopedClient(r.c, m.WorkspaceID)
	body, err := m.body()
	if err != nil {
		resp.Diagnostics.AddError("Invalid data_request", err.Error())
		return
	}
	res, err := c.Do(ctx, "POST", "/sdk/data-requests", body)
	if err != nil {
		resp.Diagnostics.AddError("Create data_request failed", err.Error())
		return
	}
	m.ID = m.DataRequestID
	// Omitted on create, the service stores false. Take its answer when it gives one.
	if !isKnown(m.Sensitive) {
		m.Sensitive = types.BoolValue(false)
		if res != nil {
			if v, ok := res.Body["sensitive"].(bool); ok {
				m.Sensitive = types.BoolValue(v)
			}
		}
	}
	// `type` is Computed, so it must never reach the state write unknown. Resolving it to the
	// same value body() just sent is what keeps the default on the write path instead of in the
	// schema — see the schema comment for why a schema Default would be destructive here.
	if m.Type.IsNull() || m.Type.IsUnknown() {
		m.Type = types.StringValue("object")
	}
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	m.Webhook.clearWriteOnly()
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *dataRequestResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m dataRequestModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", "/sdk/data-requests/"+m.DataRequestID.ValueString(), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.State.RemoveResource(ctx)
			return
		}
		if isAuthDenial(res, err) {
			authDenialError(&resp.Diagnostics, "data_request "+m.ID.ValueString(), err)
			return
		}
		resp.Diagnostics.AddError("Read data_request failed", err.Error())
		return
	}
	// Keep config-driven fields authoritative in state; only refresh id/type.
	m.ID = m.DataRequestID
	if t, ok := res.Body["type"].(string); ok && t != "" {
		m.Type = types.StringValue(t)
	}
	// Adopted on every read, so a flag set in the console shows in the plan and is kept on update.
	if v, ok := res.Body["sensitive"].(bool); ok {
		m.Sensitive = types.BoolValue(v)
	}
	// EXCEPTION — import: with no prior state the JSON blobs are empty, which makes
	// the first plan show a spurious diff. Hydrate them from the API so an imported
	// resource is a faithful snapshot (steady-state reads leave config authoritative).
	//
	// `m.Webhook == nil` is load-bearing, not defensive: with the typed block in use
	// webhook_json is legitimately null forever, so hydrating it here would (a) put
	// the shared secret back into a state field the user deliberately stopped using
	// and (b) leave BOTH front doors set, which ValidateConfig rejects — an
	// unresolvable plan on an otherwise healthy resource. Only a genuinely
	// un-configured resource (import) gets hydrated.
	//
	// HYDRATES THE TYPED BLOCK, NOT THE JSON TWIN. It used to fill `webhook_json`, which meant
	// `terraform import` produced state in the deprecated form — the one the documentation tells you
	// not to use — and a config using the typed block then showed a spurious swap of one for the
	// other on its first plan. Import is how an existing application gets adopted, so it must land in the
	// recommended form.
	if m.Webhook == nil && (m.WebhookJSON.IsNull() || m.WebhookJSON.ValueString() == "") {
		if w, ok := res.Body["webhook"].(map[string]any); ok && w != nil {
			hydrateImportedWebhook(&m, w)
		}
	}
	// The null branch is IMPORT (take the server's schema verbatim, since there is no config to
	// project onto); the else branch is the steady state and used not to exist. Hydrating only when
	// null meant these were never re-read once set, so a schema edited outside Terraform produced a
	// clean plan — the same defect as knowledge_base_document.content_type, from the same cause: an
	// import-hydration branch doubling as the only refresh. Caught by
	// TestAccExternalDrift/acxd_data_request.
	//
	// refreshDeclaredJSON rather than a verbatim copy, matching acxd_flow and acxd_modality: it
	// projects the response onto the keys the configuration declares, so a value CHANGED under a
	// declared key shows up while the defaults this service adds to a schema do not manufacture a
	// permanent diff.
	for _, f := range []struct {
		field *types.String
		key   string
	}{
		{&m.RequestSchema, "requestSchema"},
		{&m.ResponseSchema, "responseSchema"},
	} {
		if f.field.IsNull() || f.field.ValueString() == "" {
			if s, ok := res.Body[f.key]; ok && s != nil {
				if b, err := json.Marshal(s); err == nil {
					*f.field = types.StringValue(string(b))
				}
			}
			continue
		}
		*f.field = refreshDeclaredJSON(*f.field, res.Body[f.key])
	}
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *dataRequestResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, cfg dataRequestModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	// Write-only header values are null in the plan; the config is where they live during apply.
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	m.Webhook.withWriteOnlyFrom(cfg.Webhook)
	c := scopedClient(r.c, m.WorkspaceID)
	// The service stores what a PATCH leaves out as unset: `sensitive` becomes false and a header
	// without `sensitive` loses the flag (measured live 2026-12-04). Read the current record first
	// so an update keeps what the configuration does not set. Fail closed: without the current
	// record, this update could turn those flags off.
	cur, err := c.Do(ctx, "GET", "/sdk/data-requests/"+m.DataRequestID.ValueString(), nil)
	if err != nil {
		resp.Diagnostics.AddError("Update data_request failed",
			"Could not read the data request's current settings, which the update must keep: "+err.Error())
		return
	}
	if !isKnown(m.Sensitive) {
		m.Sensitive = types.BoolValue(false)
		if v, ok := cur.Body["sensitive"].(bool); ok {
			m.Sensitive = types.BoolValue(v)
		}
	}
	body, err := m.body()
	if err != nil {
		resp.Diagnostics.AddError("Invalid data_request", err.Error())
		return
	}
	// A schema the configuration omits is planned as the state's value, which holds only the keys once
	// declared. Leave it out: the PATCH then keeps the service's own copy whole.
	if cfg.RequestSchema.IsNull() {
		delete(body, "requestSchema")
	}
	if cfg.ResponseSchema.IsNull() {
		delete(body, "responseSchema")
	}
	keepHeaderSensitivity(body["webhook"], cur.Body["webhook"])
	keepSchemaSensitivity(body["requestSchema"], cur.Body["requestSchema"])
	keepSchemaSensitivity(body["responseSchema"], cur.Body["responseSchema"])
	if _, err := c.Do(ctx, "PATCH", "/sdk/data-requests/"+m.DataRequestID.ValueString(), body); err != nil {
		resp.Diagnostics.AddError("Update data_request failed", err.Error())
		return
	}
	m.ID = m.DataRequestID
	// `type` is Optional+Computed: when config omits it the PLAN value is UNKNOWN, and the
	// framework rejects an unknown value after apply ("Provider returned invalid result object
	// after apply") — same bug class as simpleResource.Update's `id`. Resolve it to the same
	// value body() sent. (Masked so far only because every example sets type = "object" by
	// hand.)
	if m.Type.IsUnknown() || m.Type.IsNull() {
		m.Type = types.StringValue("object")
	}
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	m.Webhook.clearWriteOnly()
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *dataRequestResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m dataRequestModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	if res, err := c.Do(ctx, "DELETE", "/sdk/data-requests/"+m.DataRequestID.ValueString(), nil); err != nil {
		if res == nil || res.Status != 404 {
			resp.Diagnostics.AddError("Delete data_request failed", err.Error())
		}
	}
}

func (r *dataRequestResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("data_request_id"), req, resp)
}
