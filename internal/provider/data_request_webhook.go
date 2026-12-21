// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

// The typed `acxd_data_request.webhook` block.
//
// WebhookConfig is a contract — ~8 bounded fields — so typing it buys two things a
// JSON blob cannot:
//
// 1. PER-FIELD SENSITIVITY. `webhook_json` has to be Sensitive as a WHOLE, because
// `environments.*.headers[].value` is where `x-nlx-shared-secret` lives (verified
//: the secret appears 7× in cleartext in a local terraform.tfstate).
// All-or-nothing sensitivity means the plan for a URL change is unreadable. Here
// only `headers[].value` is Sensitive, so URLs, methods and env names stay visible.
// 2. PLAN-TIME VALIDATION. `method` and `implementation` are Smithy enums and
// `environments` is keyed by a closed set of stage names; a typo in any of them is
// otherwise a mid-apply 400 — or worse, silent: an `environments` key the runtime
// does not recognize leaves the Development environment empty, and the Test-widget
// Simulator calls Development, so every data request no-ops with no error anywhere.
//
// MIGRATION SHAPE (additive, per the plan's "Migration: additive, non-breaking"):
// `webhook` and `webhook_json` are both Optional, exactly one must be set, and BOTH
// feed buildWebhookBody — the single place the request body's `webhook` value is
// produced. No SchemaVersion bump is needed: a new Optional attribute is filled with
// null when prior state is re-read (tftypes fills missing object attributes with null),
// so the 28-resource live state keeps planning "No changes".
//
// NOT MODELED, deliberately: `provider` and `mcp` are separate nested containers (mcp
// carries a whole tool list with its own request/response Documents). They are documents,
// not contracts, so `webhook_json` remains the escape hatch for them — which is also why
// the JSON front door passes the object through VERBATIM rather than round-tripping it
// through this struct: decoding into a typed struct would silently drop keys the provider
// does not model.
//
// `flowModule` and `flowModuleEnvironments` ARE modeled (`flow_module`,
// `flow_module_environments`). Unlike `mcp` they are small closed contracts — FlowModuleConfig
// is four fields, FlowModuleEnvironment three — restored to the SDK model on 2026-10-29 after
// an earlier removal. The shapes below are the model's, and both are
// live-verified: TestAccDataRequest_flowModuleTyped (2026-10-30) created a data request through this
// block and read `flowModule` and `flowModuleEnvironments` back from GetDataRequest as sent.
//
// IMPORT STILL FILLS `webhook_json` for a flow-module webhook (webhookNeedsJSON), so a typed config
// adopting an imported flow-module data request sees one in-place move from `webhook_json` to
// `webhook` on its first plan. Switching import to the typed block is possible now that it models
// both containers, but it is a separate change: TestAccDataRequest_flowModule asserts the current
// behavior.
//
// The service itself does the same thing, and worse: it ACCEPTS keys it does not
// recognize and ignores them, so a misspelled webhook field returns 201 and does
// nothing. That is the strongest argument for preferring the typed block, which
// at least fails at plan time on a field it does not know.

// Assert the exactly-one-of enforcement can never be dropped by a signature change:
// without ValidateConfig, `webhook` + `webhook_json` both set (or both unset) is only
// reported by buildWebhookBody, i.e. mid-apply.
var _ resource.ResourceWithValidateConfig = &dataRequestResource{}

// Enum members mirror the SDK model, sorted so the error message is stable.
//
// THE IMPLEMENTATION LIST IS WHAT THE SERVICE ACCEPTS, NOT WHAT THE MODEL ONCE DECLARED. It used to
// carry `hosted`, `inline` and `managed` as well, copied from the model. All three are rejected
// unconditionally — re-measured live 2026-08-29, one create each:
//
//	external       201 created
//	inline-static  400 "webhook.code is required for inline-static implementation"   (a SHAPE complaint: supported)
//	mcp            400 "webhook.mcp is required for mcp implementations."            (likewise)
//	flow-module    500 on a deliberately-wrong body                                 (likewise: reached the handler)
//	hosted         400 "webhook.implementation is not a supported value."            DEAD
//	inline         400 "webhook.implementation is not a supported value."            DEAD
//	managed        400 "Managed data requests are not supported."                    DEAD
//
// Upstream removed `inline` and `hosted` from WebhookImplementation on 2026-08-19 for exactly this
// reason (`managed` had gone earlier), so the model and the service now agree and this list matches
// both. Narrowing it is strictly better for a caller: a value that used to pass plan-time validation
// and then fail apply with an opaque 400 is now rejected at plan time, which is the entire purpose of
// validating an enum.
//
// `flow-module` is kept even though the cleanup left it OUT of the upstream enum: the backend accepts
// it (its validator allows inline-static/external/flow-module/mcp) and the probe above reaches the
// handler. The model is missing a working value — worth reporting rather than mirroring.
var (
	webhookMethods         = []string{"DELETE", "GET", "PATCH", "POST", "PUT"}
	webhookImplementations = []string{"external", "flow-module", "inline-static", "mcp", "oauth"}
	// Upstream typed `environments` on 2026-08-19 (production/development, url required), which is what
	// this list already said from probing the live service — so the model caught up rather than changing
	// anything here.
	webhookEnvironmentNames = []string{"development", "production"}
	// The OAuth enums (SDK v0.8.0). The service rejects any other value with a 400, and fills in
	// `client_credentials` when grantType is omitted (both live-verified 2026-12-18).
	webhookOAuthGrantTypes        = []string{"client_credentials"}
	webhookOAuthClientAuthMethods = []string{"client_secret_basic", "client_secret_post"}
)

type webhookHeaderModel struct {
	Key   types.String `tfsdk:"key"`
	Value types.String `tfsdk:"value"`
	// ValueWO is the write-only alternative to Value (Terraform 1.11+): never in plan or state,
	// read from config at apply time. ValueWOVersion is what makes a rotation visible to plan.
	ValueWO        types.String `tfsdk:"value_wo"`
	ValueWOVersion types.Int64  `tfsdk:"value_wo_version"`
	// Dynamic/Required/Sensitive are the SDK's own per-header flags (WebhookHeader in
	// the Smithy model). `sensitive` here is the SERVICE's flag; it is unrelated to
	// Terraform's Sensitive marking on `value`, which is unconditional.
	Dynamic   types.Bool `tfsdk:"dynamic"`
	Required  types.Bool `tfsdk:"required"`
	Sensitive types.Bool `tfsdk:"sensitive"`
}

type webhookEnvironmentModel struct {
	URL     types.String         `tfsdk:"url"`
	Headers []webhookHeaderModel `tfsdk:"headers"`
}

type webhookModel struct {
	Implementation types.String `tfsdk:"implementation"`
	Method         types.String `tfsdk:"method"`
	// Version is an Int64, NOT a string: the SDK's WebhookConfig has no `version`
	// field at all and once silently stripped it ("SDK data-request
	// cannot express webhook.version"), so whatever the customer declares must
	// round-trip byte-for-byte as a JSON *number*. The live application uses 3.
	Version      types.Int64                        `tfsdk:"version"`
	SendContext  types.Bool                         `tfsdk:"send_context"`
	Code         types.String                       `tfsdk:"code"`
	URL          types.String                       `tfsdk:"url"`
	Headers      []webhookHeaderModel               `tfsdk:"headers"`
	Environments map[string]webhookEnvironmentModel `tfsdk:"environments"`
	// FlowModule and FlowModuleEnvironments are for `implementation = "flow-module"`.
	FlowModule             *webhookFlowModuleModel              `tfsdk:"flow_module"`
	FlowModuleEnvironments map[string]webhookFlowModuleEnvModel `tfsdk:"flow_module_environments"`
	// OAuth is for `implementation = "oauth"`; OAuthDataRequestID links an external request to one.
	OAuth              *webhookOAuthModel `tfsdk:"oauth"`
	OAuthDataRequestID types.String       `tfsdk:"oauth_data_request_id"`
}

// webhookOAuthModel is the SDK's WebhookOAuthConfig (v0.8.0).
type webhookOAuthModel struct {
	GrantType        types.String `tfsdk:"grant_type"`
	TokenEndpointURL types.String `tfsdk:"token_endpoint_url"`
	ClientID         types.String `tfsdk:"client_id"`
	ClientSecret     types.String `tfsdk:"client_secret"`
	Scopes           types.String `tfsdk:"scopes"`
	ClientAuthMethod types.String `tfsdk:"client_auth_method"`
}

// webhookFlowModuleModel is the SDK's FlowModuleConfig.
type webhookFlowModuleModel struct {
	ModuleID     types.String `tfsdk:"module_id"`
	Alias        types.String `tfsdk:"alias"`
	Version      types.Int64  `tfsdk:"version"`
	MockResponse types.String `tfsdk:"mock_response"`
}

// webhookFlowModuleEnvModel is the SDK's FlowModuleEnvironment: FlowModuleConfig without
// `mockResponse`, and with `moduleId` optional.
type webhookFlowModuleEnvModel struct {
	ModuleID types.String `tfsdk:"module_id"`
	Alias    types.String `tfsdk:"alias"`
	Version  types.Int64  `tfsdk:"version"`
}

// webhookHeadersSchema is shared by the top-level `headers` and each environment's
// `headers` so `value` cannot be Sensitive in one place and not the other.
func webhookHeadersSchema(where string) schema.ListNestedAttribute {
	return schema.ListNestedAttribute{
		Optional:            true,
		MarkdownDescription: "Custom headers sent with the request" + where + ".",
		NestedObject: schema.NestedAttributeObject{
			Attributes: map[string]schema.Attribute{
				"key": schema.StringAttribute{
					Required:            true,
					MarkdownDescription: "Header name, e.g. `x-nlx-shared-secret`.",
				},
				"value": schema.StringAttribute{
					// Optional, not Required, now that `value_wo` is an alternative: exactly one of
					// the two is enforced by ValidateConfig. State-compatible, since existing state
					// keeps its value.
					Optional: true,
					// THE reason this block exists: header values are auth material.
					// Sensitive suppresses CLI output; state itself must still be
					// protected (use an encrypted remote backend), or use `value_wo`.
					Sensitive: true,
					MarkdownDescription: "Header value. **Sensitive** — this is where shared secrets live. Redacted in CLI " +
						"output but **stored in state in cleartext**; prefer `value_wo`. Set exactly one of the two.",
				},
				// Write-only in a list-nested attribute is allowed (only set-based nesting and
				// Computed parents rule it out), and neither `headers` nor its parents are either.
				// Read never refreshes header values into state, so going write-only loses no drift
				// detection.
				"value_wo": schema.StringAttribute{
					Optional:  true,
					Sensitive: true,
					WriteOnly: true,
					MarkdownDescription: "Header value as a **write-only** argument (Terraform 1.11 or later): Terraform " +
						"never stores it in plan or state. Set exactly one of `value` and `value_wo`. A change to it alone " +
						"does not show in a plan; change `value_wo_version` to send a new value.",
				},
				"value_wo_version": schema.Int64Attribute{
					Optional: true,
					MarkdownDescription: "Change this (for example, increment it) to send a new `value_wo` for this header. " +
						"Only valid with `value_wo`.",
				},
				"dynamic": schema.BoolAttribute{
					Optional:            true,
					MarkdownDescription: "Whether the value is resolved at runtime rather than stored. Live applications send `false`.",
				},
				"required": schema.BoolAttribute{
					Optional:            true,
					MarkdownDescription: "Whether the request fails without this header.",
				},
				"sensitive": schema.BoolAttribute{
					Optional: true,
					MarkdownDescription: "The SDK's own per-header sensitivity flag. Unrelated to Terraform's " +
						"handling of `value`, which is always treated as sensitive.",
				},
			},
		},
	}
}

// webhookSchemaAttribute is the typed front door. Kept next to the builder so the
// schema and the serializer can't drift apart.
func webhookSchemaAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional: true,
		MarkdownDescription: "Typed webhook configuration. Preferred over `webhook_json`; set exactly one of the two. " +
			"Unlike `webhook_json` (sensitive as a whole blob) only `headers[].value` is marked sensitive here, " +
			"so URLs and methods stay readable in plan output.",
		Attributes: map[string]schema.Attribute{
			"implementation": schema.StringAttribute{
				Required:   true,
				Validators: []validator.String{stringOneOf(webhookImplementations...)},
				MarkdownDescription: "One of `" + strings.Join(webhookImplementations, "`, `") + "`. External-mode calls a real endpoint; `inline-static` returns `code` verbatim; " +
					"`oauth` holds OAuth 2.0 client credentials whose access token other data requests send (see `oauth`).",
			},
			"method": schema.StringAttribute{
				Optional:            true,
				Validators:          []validator.String{stringOneOf(webhookMethods...)},
				MarkdownDescription: "HTTP method: `" + strings.Join(webhookMethods, "`, `") + "`.",
			},
			"version": schema.Int64Attribute{
				Optional: true,
				MarkdownDescription: "Webhook contract version. **The service does not use this value**, so setting it " +
					"changes nothing on the wire. Kept for compatibility with existing configurations; it is stable in " +
					"state because Read does not refresh the typed block.",
			},
			"send_context": schema.BoolAttribute{
				Optional:            true,
				MarkdownDescription: "Whether ACXD includes conversation context (`acxd_context`) in the request body.",
			},
			"code": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Static response body, for `implementation = \"inline-static\"`.",
			},
			"url": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "Single endpoint URL. Prefer `environments` — external-mode applications need BOTH `production` and `development`. " +
					"The service checks that the URL's host resolves when the data request is written: an unresolvable host fails with " +
					"`500 InternalServerException` \"Unable to validate URL target; request blocked.\"",
			},
			"headers": webhookHeadersSchema(" for every environment"),
			"environments": schema.MapNestedAttribute{
				Optional:   true,
				Validators: []validator.Map{webhookEnvironmentKeys{}},
				MarkdownDescription: "Per-environment endpoints, keyed by `" + strings.Join(webhookEnvironmentNames, "` or `") + "`. " +
					"**Set both**: the Test-widget Simulator calls `development`, and an empty development environment makes every call a silent no-op.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"url":     schema.StringAttribute{Optional: true, MarkdownDescription: "Endpoint URL for this environment."},
						"headers": webhookHeadersSchema(" in this environment"),
					},
				},
			},
			"flow_module": schema.SingleNestedAttribute{
				Optional: true,
				MarkdownDescription: "The Amazon Connect flow module this data request invokes, for " +
					"`implementation = \"flow-module\"`. The service checks only the shape on save, not that the module " +
					"exists or is published, so a wrong `module_id` surfaces at conversation time.",
				Attributes: map[string]schema.Attribute{
					"module_id": schema.StringAttribute{
						Required:            true,
						MarkdownDescription: "Flow module id, 1 to 256 characters.",
					},
					"alias": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "Module alias to invoke, e.g. `$LATEST`. Set one of `alias` and `version`.",
					},
					"version": schema.Int64Attribute{
						Optional:            true,
						MarkdownDescription: "Module version to invoke, 1 or greater. Set one of `alias` and `version`.",
					},
					"mock_response": schema.StringAttribute{
						Optional: true,
						MarkdownDescription: "Response returned instead of invoking the module, as a JSON **string** — " +
							"use `jsonencode(...)`. The service defaults it to `\"{}\"`.",
					},
				},
			},
			"flow_module_environments": schema.MapNestedAttribute{
				Optional:   true,
				Validators: []validator.Map{webhookEnvironmentKeys{}},
				MarkdownDescription: "Per-environment flow module overrides for `implementation = \"flow-module\"`, keyed by `" +
					strings.Join(webhookEnvironmentNames, "` or `") + "`.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"module_id": schema.StringAttribute{Optional: true, MarkdownDescription: "Flow module id for this environment, 1 to 256 characters."},
						"alias":     schema.StringAttribute{Optional: true, MarkdownDescription: "Module alias. Set at most one of `alias` and `version`."},
						"version":   schema.Int64Attribute{Optional: true, MarkdownDescription: "Module version, 1 or greater. Set at most one of `alias` and `version`."},
					},
				},
			},
			"oauth":                 webhookOAuthSchemaAttribute(),
			"oauth_data_request_id": webhookOAuthLinkSchemaAttribute(),
		},
	}
}

// ---------------------------------------------------------------------------
// Front-door arbitration
// ---------------------------------------------------------------------------

// webhookFrontDoorError implements the ConflictsWith/at-least-one rule for the
// `webhook` (typed) and `webhook_json` (free-form) pair. Returns nil when exactly
// one is set.
//
// Shared by ValidateConfig (plan time, the useful place) and buildWebhookBody
// (apply time, so no future caller can bypass the rule). Hand-written because the
// declarative ConflictsWith validator lives in terraform-plugin-framework-validators,
// which this provider does not depend on.
//
// Note the "neither is set" case: `webhook_json` used to be Required, and `webhook`
// is the reason it can't be any more. Without this branch, relaxing it to Optional
// would quietly allow a data request with no webhook at all, which the SDK rejects
// (webhook is @required on CreateDataRequestRequest).
func webhookFrontDoorError(typedSet, jsonSet bool) error {
	switch {
	case typedSet && jsonSet:
		return fmt.Errorf("`webhook` and `webhook_json` are two front doors onto the same field: set exactly one, not both (prefer the typed `webhook` block)")
	case !typedSet && !jsonSet:
		return fmt.Errorf("one of `webhook` or `webhook_json` must be set: the SDK requires a webhook on every data request")
	}
	return nil
}

// ValidateConfig enforces exactly-one-of(`webhook`, `webhook_json`) at plan time, so
// the user gets a config error instead of a mid-apply failure.
//
// It reads the two front doors as attributes rather than decoding the whole configuration into
// dataRequestModel. The typed block decodes into Go structs, slices and maps, which cannot hold an
// unknown object, list or map: a whole `flow_module` or `environments` entry built from another
// resource's output used to fail the plan with "Value Conversion Error". An unknown string, number
// or bool decodes fine, so the typed checks still run at plan time whenever the decode succeeds.
// Only when it fails on an unknown container are they skipped. Terraform validates the
// configuration again in the apply-time plan, once the value is known, so the checks then run
// before any request reaches the API, though after the resources this one depends on are created.
func (r *dataRequestResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var typedObj types.Object
	var webhookJSON types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("webhook"), &typedObj)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("webhook_json"), &webhookJSON)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Exactly one of the two, judged only when both are known (see anyUnknown): with
	// `webhook = x == null ? null : {...}` from a module input, both are unknown during validate
	// and either may turn out null. buildWebhookBody enforces the rule again at apply.
	typedSet := !typedObj.IsNull()
	if !anyUnknown(typedObj, webhookJSON) {
		if err := webhookFrontDoorError(typedSet, !webhookJSON.IsNull()); err != nil {
			resp.Diagnostics.AddError("Invalid acxd_data_request webhook configuration", err.Error())
		}
	}
	var typed *webhookModel
	if typedSet && !typedObj.IsUnknown() {
		var w webhookModel
		diags := typedObj.As(ctx, &w, basetypes.ObjectAsOptions{})
		switch {
		case !diags.HasError():
			typed = &w
		case fullyKnown(ctx, typedObj):
			// A decode failure on a fully known block is a real defect, not an unknown to wait for.
			resp.Diagnostics.Append(diags...)
			return
		}
	}
	for _, err := range typed.headerValueErrors() {
		resp.Diagnostics.AddError("Invalid acxd_data_request webhook header", err.Error())
	}
	var fs []flowFinding
	if typed != nil {
		fs = append(flowModuleFindings(typed.flowModuleView()), oauthFindings(typed.oauthView())...)
	} else if s, ok := knownString(webhookJSON); ok && !typedSet {
		var wh map[string]any
		// Invalid JSON is reported by buildWebhookBody with its own message; not repeated here.
		if json.Unmarshal([]byte(s), &wh) == nil {
			fs = append(flowModuleFindings(flowModuleViewFromJSON(wh)), oauthFindings(oauthViewFromJSON(wh))...)
		}
	}
	for _, f := range fs {
		if f.fatal {
			resp.Diagnostics.AddError(f.summary, f.detail)
			continue
		}
		resp.Diagnostics.AddWarning(f.summary, f.detail)
	}
}

// fullyKnown reports whether an object and everything nested in it is known.
func fullyKnown(ctx context.Context, v types.Object) bool {
	tv, err := v.ToTerraformValue(ctx)
	return err == nil && tv.IsFullyKnown()
}

// ---------------------------------------------------------------------------
// Flow-module checks
// ---------------------------------------------------------------------------

// flowModuleView is the part of a webhook the flow-module rules read, extracted from either front
// door, so the typed block and `webhook_json` are held to one rule set. Every field records only a
// KNOWN value: an unknown one (computed in this apply) is treated as absent and cannot trip a rule.
type flowModuleView struct {
	// names are the attribute names to report, in the front door's own spelling.
	names          flowModuleNames
	implementation string
	module         *flowModuleEntry
	environments   map[string]flowModuleEntry
}

type flowModuleEntry struct {
	moduleID, alias       string
	hasModuleID, hasAlias bool
	version               int64
	hasVersion            bool
	mockResponse          string
	hasMockResponse       bool
	// mockNotString is set when `webhook_json` gives mockResponse as something other than a string,
	// the usual mistake being a nested object where `jsonencode(...)` was meant.
	mockNotString bool
}

type flowModuleNames struct {
	implementation, module, environments, moduleID, alias, version, mockResponse string
}

var (
	typedFlowModuleNames = flowModuleNames{
		implementation: "webhook.implementation", module: "webhook.flow_module",
		environments: "webhook.flow_module_environments",
		moduleID:     "module_id", alias: "alias", version: "version", mockResponse: "mock_response",
	}
	jsonFlowModuleNames = flowModuleNames{
		implementation: "webhook_json.implementation", module: "webhook_json.flowModule",
		environments: "webhook_json.flowModuleEnvironments",
		moduleID:     "moduleId", alias: "alias", version: "version", mockResponse: "mockResponse",
	}
)

func (w *webhookModel) flowModuleView() flowModuleView {
	v := flowModuleView{names: typedFlowModuleNames}
	v.implementation, _ = knownString(w.Implementation)
	entry := func(moduleID, alias types.String, version types.Int64) flowModuleEntry {
		var e flowModuleEntry
		e.moduleID, e.hasModuleID = knownString(moduleID)
		// An explicit "" is known and present, so it can fail the length rule rather than pass as unset.
		if !moduleID.IsNull() && !moduleID.IsUnknown() && moduleID.ValueString() == "" {
			e.hasModuleID = true
		}
		e.alias, e.hasAlias = knownString(alias)
		if !version.IsNull() && !version.IsUnknown() {
			e.version, e.hasVersion = version.ValueInt64(), true
		}
		return e
	}
	if fm := w.FlowModule; fm != nil {
		e := entry(fm.ModuleID, fm.Alias, fm.Version)
		e.mockResponse, e.hasMockResponse = knownString(fm.MockResponse)
		v.module = &e
	}
	if len(w.FlowModuleEnvironments) > 0 {
		v.environments = make(map[string]flowModuleEntry, len(w.FlowModuleEnvironments))
		for name, env := range w.FlowModuleEnvironments {
			v.environments[name] = entry(env.ModuleID, env.Alias, env.Version)
		}
	}
	return v
}

func flowModuleViewFromJSON(wh map[string]any) flowModuleView {
	v := flowModuleView{names: jsonFlowModuleNames}
	v.implementation, _ = wh["implementation"].(string)
	entry := func(m map[string]any) flowModuleEntry {
		var e flowModuleEntry
		e.moduleID, e.hasModuleID = m["moduleId"].(string)
		if a, ok := m["alias"].(string); ok && a != "" {
			e.alias, e.hasAlias = a, true
		}
		if f, ok := m["version"].(float64); ok {
			e.version, e.hasVersion = int64(f), true
		}
		switch mr := m["mockResponse"].(type) {
		case nil:
		case string:
			e.mockResponse, e.hasMockResponse = mr, mr != ""
		default:
			e.mockNotString = true
		}
		return e
	}
	if fm, ok := wh["flowModule"].(map[string]any); ok {
		e := entry(fm)
		v.module = &e
	}
	if envs, ok := wh["flowModuleEnvironments"].(map[string]any); ok && len(envs) > 0 {
		v.environments = make(map[string]flowModuleEntry, len(envs))
		for name, raw := range envs {
			if em, ok := raw.(map[string]any); ok {
				v.environments[name] = entry(em)
			}
		}
	}
	return v
}

// flowModuleFindings checks a webhook's flow-module configuration at plan time.
//
// Every fatal rule is one the service enforces anyway, so an error here moves an apply-time 400 to
// plan time rather than inventing a constraint:
//
//   - `alias` and `version` together on a flowModuleEnvironments entry: rejected by the service's
//     own validator, which the SDK model cannot express. The top-level flowModule carries no such
//     rule — the service defaults its `alias` to "$LATEST" — so both there only warns.
//   - `version` below 1 and `moduleId` outside 1 to 256 characters: the model's @range and @length.
//   - `mockResponse` that does not parse as JSON: the service parses it on save (the shape check
//     TestAccDataRequest_flowModule relies on).
//   - a flow-module webhook naming no module at all: the service requires `moduleId`.
//
// The two warnings are the cases that could be legitimate.
func flowModuleFindings(v flowModuleView) []flowFinding {
	n := v.names
	var out []flowFinding
	check := func(where string, e flowModuleEntry, isEnv bool) {
		switch {
		case e.hasAlias && e.hasVersion && isEnv:
			out = append(out, flowFinding{
				fatal:   true,
				summary: "Flow module sets both alias and version",
				detail: fmt.Sprintf("%s sets both `%s` (%q) and `%s` (%d). Set at most one: the service rejects "+
					"an environment entry with both.", where, n.alias, e.alias, n.version, e.version),
			})
		case e.hasAlias && e.hasVersion:
			// The top-level module has no such rule: the backend schema only constrains environment
			// entries, and it defaults `alias` to "$LATEST", so the service accepts both together.
			out = append(out, flowFinding{
				summary: "Flow module sets both alias and version",
				detail: fmt.Sprintf("%s sets both `%s` (%q) and `%s` (%d). The service accepts this, but which "+
					"of the two it invokes is not documented. Set one.", where, n.alias, e.alias, n.version, e.version),
			})
		}
		if e.hasVersion && e.version < 1 {
			out = append(out, flowFinding{
				fatal:   true,
				summary: "Flow module version must be 1 or greater",
				detail:  fmt.Sprintf("%s.%s is %d; flow module versions start at 1.", where, n.version, e.version),
			})
		}
		if e.hasModuleID && (len(e.moduleID) < 1 || len(e.moduleID) > 256) {
			out = append(out, flowFinding{
				fatal:   true,
				summary: "Flow module id has an invalid length",
				detail: fmt.Sprintf("%s.%s must be 1 to 256 characters; it is %d.",
					where, n.moduleID, len(e.moduleID)),
			})
		}
		if !isEnv && e.hasMockResponse && !json.Valid([]byte(e.mockResponse)) {
			out = append(out, flowFinding{
				fatal:   true,
				summary: "Flow module mock response is not valid JSON",
				detail: fmt.Sprintf("%s.%s must be a JSON document encoded as a string, for example "+
					"`jsonencode({ ok = true })`. The service parses it on save and rejects the data request "+
					"if it does not parse.", where, n.mockResponse),
			})
		}
		if !isEnv && e.mockNotString {
			out = append(out, flowFinding{
				summary: "Flow module mock response is not a string",
				detail: fmt.Sprintf("%s.%s is a JSON object or value, but the SDK takes it as a JSON document "+
					"encoded as a STRING. Inside `jsonencode`, write `%s = jsonencode({ ... })`.",
					where, n.mockResponse, n.mockResponse),
			})
		}
	}
	if v.module != nil {
		check(n.module, *v.module, false)
	}
	names := make([]string, 0, len(v.environments))
	for name := range v.environments {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		check(fmt.Sprintf("%s[%q]", n.environments, name), v.environments[name], true)
	}

	namesAModule := v.module != nil && v.module.hasModuleID
	for _, e := range v.environments {
		namesAModule = namesAModule || e.hasModuleID
	}
	configured := v.module != nil || len(v.environments) > 0
	switch {
	case v.implementation == "flow-module" && !configured:
		out = append(out, flowFinding{
			fatal:   true,
			summary: "Flow-module webhook names no flow module",
			detail: fmt.Sprintf("%s is `flow-module`, but neither `%s` nor `%s` is set, so there is no module "+
				"to invoke. Add `%s` with the module's id.", n.implementation, n.module, n.environments, n.module),
		})
	case v.implementation == "flow-module" && v.module == nil && !namesAModule:
		// Environment entries are present but none names a module. Could still be filled by an unknown
		// value, so this warns rather than blocks.
		out = append(out, flowFinding{
			summary: "Flow-module webhook names no flow module",
			detail: fmt.Sprintf("%s is `flow-module`, but no entry in `%s` sets `%s` and `%s` is not set.",
				n.implementation, n.environments, n.moduleID, n.module),
		})
	case v.implementation != "" && v.implementation != "flow-module" && configured:
		out = append(out, flowFinding{
			summary: "Flow module configured on a webhook that is not a flow module",
			detail: fmt.Sprintf("`%s` or `%s` is set, but %s is %q. They are only read for "+
				"`implementation = \"flow-module\"`.", n.module, n.environments, n.implementation, v.implementation),
		})
	}
	return out
}

// headerValueErrors checks every header, top-level and per-environment, for the value/value_wo
// rule. Environments are visited in sorted order so the diagnostics are stable.
func (w *webhookModel) headerValueErrors() []error {
	if w == nil {
		return nil
	}
	var errs []error
	check := func(where string, hs []webhookHeaderModel) {
		for i, h := range hs {
			prefix := fmt.Sprintf("%s[%d].", where, i)
			if anyUnknown(h.Value, h.ValueWO, h.ValueWOVersion) {
				continue
			}
			if err := writeOnlyPairError(prefix, !h.Value.IsNull(), !h.ValueWO.IsNull(), !h.ValueWOVersion.IsNull()); err != nil {
				errs = append(errs, err)
			}
		}
	}
	check("webhook.headers", w.Headers)
	names := make([]string, 0, len(w.Environments))
	for name := range w.Environments {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		check(fmt.Sprintf("webhook.environments[%q].headers", name), w.Environments[name].Headers)
	}
	return errs
}

// withWriteOnlyFrom copies each header's `value_wo` from cfg, the same block read from config.
// A write-only value is null in the plan by design; the config is the only place it exists
// during apply. Headers are matched by position, and environments by name then position: both
// are non-computed lists, so plan and config have the same shape.
func (w *webhookModel) withWriteOnlyFrom(cfg *webhookModel) {
	if w == nil || cfg == nil {
		return
	}
	copyWO := func(dst, src []webhookHeaderModel) {
		for i := range dst {
			if i < len(src) {
				dst[i].ValueWO = src[i].ValueWO
			}
		}
	}
	copyWO(w.Headers, cfg.Headers)
	for name, env := range w.Environments {
		if c, ok := cfg.Environments[name]; ok {
			copyWO(env.Headers, c.Headers)
			// copyWO already wrote through the shared Headers slice; writing the copy back makes that
			// visible rather than relying on slice aliasing.
			w.Environments[name] = env
		}
	}
}

// clearWriteOnly nulls every header's `value_wo` before the model is written to state. The
// framework nulls write-only attributes in state too; this keeps the model from carrying them.
func (w *webhookModel) clearWriteOnly() {
	if w == nil {
		return
	}
	nullWO := func(hs []webhookHeaderModel) {
		for i := range hs {
			hs[i].ValueWO = types.StringNull()
		}
	}
	nullWO(w.Headers)
	for _, env := range w.Environments {
		nullWO(env.Headers)
	}
}

// buildWebhookBody produces the `webhook` value of an SDK data-request body. This is
// the ONE builder both front doors feed; nothing else may construct that value.
//
// The JSON door passes its object through verbatim — see the file header: re-encoding
// it through webhookModel would drop `provider`/`flowModule`/`mcp` and `version`,
// which is the precise regression this resource was written to avoid.
func buildWebhookBody(typed *webhookModel, raw types.String) (any, error) {
	jsonSet := !raw.IsNull() && raw.ValueString() != ""
	if err := webhookFrontDoorError(typed != nil, jsonSet); err != nil {
		return nil, err
	}
	if typed != nil {
		return typed.toAPI()
	}
	// Verbatim passthrough, decoded only to reject garbage before it reaches the API.
	// The error string is unchanged from the pre-typed implementation.
	var wh any
	if err := json.Unmarshal([]byte(raw.ValueString()), &wh); err != nil {
		return nil, fmt.Errorf("webhook_json is not valid JSON: %w", err)
	}
	return wh, nil
}

// ---------------------------------------------------------------------------
// Typed → wire
// ---------------------------------------------------------------------------

// toAPI serializes the typed block into the SDK's WebhookConfig JSON shape.
//
// Contract: a null/unset attribute is OMITTED, never sent as a zero value. That is
// what makes the typed and JSON front doors produce byte-identical bodies for
// equivalent input (map keys are sorted by encoding/json, so equal key sets serialize
// identically) — and it matters beyond aesthetics: sending `method: ""` or
// `sendContext: false` where the customer said nothing would rewrite live config.
// An explicitly-declared `false` (the live application's `dynamic = false`) IS sent.
func (w *webhookModel) toAPI() (map[string]any, error) {
	if w == nil {
		return nil, fmt.Errorf("`webhook` block is not set")
	}
	if w.Implementation.IsUnknown() {
		return nil, fmt.Errorf("`webhook.implementation` is not known at apply time; it must not depend on a value computed during this apply")
	}
	impl := w.Implementation.ValueString()
	if impl == "" {
		return nil, fmt.Errorf("`webhook.implementation` must be set (one of %s)", strings.Join(webhookImplementations, ", "))
	}
	out := map[string]any{"implementation": impl}
	for key, v := range map[string]types.String{
		"method": w.Method,
		"url":    w.URL,
		"code":   w.Code,
	} {
		if s, ok := knownString(v); ok {
			out[key] = s
		}
	}
	// Int64, so this marshals as `3` and not `"3"`.
	if !w.Version.IsNull() && !w.Version.IsUnknown() {
		out["version"] = w.Version.ValueInt64()
	}
	if !w.SendContext.IsNull() && !w.SendContext.IsUnknown() {
		out["sendContext"] = w.SendContext.ValueBool()
	}
	if hs := webhookHeadersToAPI(w.Headers); hs != nil {
		out["headers"] = hs
	}
	if len(w.Environments) > 0 {
		envs := make(map[string]any, len(w.Environments))
		for name, env := range w.Environments {
			e := map[string]any{}
			if s, ok := knownString(env.URL); ok {
				e["url"] = s
			}
			if hs := webhookHeadersToAPI(env.Headers); hs != nil {
				e["headers"] = hs
			}
			envs[name] = e
		}
		out["environments"] = envs
	}
	if fm := w.FlowModule; fm != nil {
		e := flowModuleEntryToAPI(fm.ModuleID, fm.Alias, fm.Version)
		if s, ok := knownString(fm.MockResponse); ok {
			e["mockResponse"] = s
		}
		out["flowModule"] = e
	}
	if len(w.FlowModuleEnvironments) > 0 {
		envs := make(map[string]any, len(w.FlowModuleEnvironments))
		for name, env := range w.FlowModuleEnvironments {
			envs[name] = flowModuleEntryToAPI(env.ModuleID, env.Alias, env.Version)
		}
		out["flowModuleEnvironments"] = envs
	}
	if o := w.OAuth; o != nil {
		out["oauth"] = o.toAPI()
	}
	if s, ok := knownString(w.OAuthDataRequestID); ok {
		out["oauthDataRequestId"] = s
	}
	return out, nil
}

// flowModuleEntryToAPI serializes the fields FlowModuleConfig and FlowModuleEnvironment share,
// omitting unset ones under the same contract as toAPI.
func flowModuleEntryToAPI(moduleID, alias types.String, version types.Int64) map[string]any {
	e := map[string]any{}
	if s, ok := knownString(moduleID); ok {
		e["moduleId"] = s
	}
	if s, ok := knownString(alias); ok {
		e["alias"] = s
	}
	// Int64, so this marshals as a JSON number, which is what the model's Integer expects.
	if !version.IsNull() && !version.IsUnknown() {
		e["version"] = version.ValueInt64()
	}
	return e
}

// typedWebhookKeys are the WebhookConfig keys the typed `webhook` block represents. Anything else
// (`flowModule`, `mcp`, `provider`, and whatever the service adds next) has no typed home. The OAuth
// keys are here because the typed block models all of WebhookOAuthConfig, so an OAuth data request,
// or an external one linked to it, imports into the typed block.
var typedWebhookKeys = map[string]bool{
	"implementation": true, "method": true, "version": true, "sendContext": true,
	"code": true, "url": true, "headers": true, "environments": true,
	"oauth": true, "oauthDataRequestId": true,
}

// webhookNeedsJSON reports whether an imported webhook carries configuration the typed block
// cannot hold. The implementations that are defined by such a container count even when the
// container is absent from the response, so their config is never silently retyped.
func webhookNeedsJSON(b map[string]any) bool {
	switch dsString(b, "implementation").ValueString() {
	case "flow-module", "mcp":
		return true
	}
	for k, v := range b {
		if !typedWebhookKeys[k] && !emptyJSONValue(v) {
			return true
		}
	}
	return false
}

// emptyJSONValue treats null, "" and empty objects or arrays as absent, so a response that echoes
// placeholders for containers it does not use (`"mcp": null`) still imports into the typed block.
func emptyJSONValue(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == ""
	case map[string]any:
		return len(x) == 0
	case []any:
		return len(x) == 0
	}
	return false
}

// hydrateImportedWebhook fills either the typed block or `webhook_json` from an imported data
// request's webhook.
//
// WHY BOTH. Import used to fill the typed block unconditionally, which drops every key it does not
// model. For a flow-module or MCP data request built in the console, the next apply then PATCHed a
// webhook without its flow-module or MCP configuration, breaking the data request. Flow-module data
// requests went GA on 2026-10-27, so that is now a likely path. Such webhooks import verbatim into
// `webhook_json` instead, the front door that passes unmodeled keys through.
func hydrateImportedWebhook(m *dataRequestModel, w map[string]any) {
	// The service returns header values and an OAuth client secret on read; none of it may reach
	// state through an import. See withoutWebhookSecrets.
	w = withoutWebhookSecrets(w)
	if webhookNeedsJSON(w) {
		if b, err := json.Marshal(w); err == nil {
			m.WebhookJSON = types.StringValue(string(b))
			return
		}
	}
	m.Webhook = webhookFromAPI(w)
}

// webhookFromAPI is toAPI's inverse, used ONLY on import.
//
// WHY IT EXISTS. Before it, importing an `acxd_data_request` populated the DEPRECATED `webhook_json`
// and left the typed `webhook` block empty — so `terraform import` produced state written in the form
// the documentation tells you not to use. Import is the main adoption path for an existing application, so it
// has to land in the form we recommend, not the one being retired.
//
// Found by adding an import step to TestAccDataRequest_typedWebhookConverges.
//
// HEADER VALUES ARE NOT IMPORTED, deliberately. GetDataRequest used to return no header values; since
// 2026-12 it returns them in plaintext, and a value read back must not reach state, so
// withoutWebhookSecrets removes them before this runs (a `{name:NLX.Secret}` reference is kept). An
// imported data request therefore carries header keys and flags but no values, and a shared secret has
// to be re-supplied by the config. The import test records that with an explicit
// ImportStateVerifyIgnore rather than pretending otherwise.
func webhookFromAPI(b map[string]any) *webhookModel {
	if b == nil {
		return nil
	}
	w := &webhookModel{
		Implementation: dsString(b, "implementation"),
		Method:         dsString(b, "method"),
		Code:           dsString(b, "code"),
		URL:            dsString(b, "url"),
		Version:        types.Int64Null(),
		SendContext:    types.BoolNull(),
	}
	// Int64, not a string: the attribute is an Int64Attribute because the service treats a quoted
	// number as a different value, so a string here would fail conversion rather than merely look odd.
	if f, ok := b["version"].(float64); ok {
		w.Version = types.Int64Value(int64(f))
	}
	if v, ok := b["sendContext"].(bool); ok {
		w.SendContext = types.BoolValue(v)
	}
	w.Headers = webhookHeadersFromAPI(b["headers"])
	if raw, ok := b["environments"].(map[string]any); ok && len(raw) > 0 {
		w.Environments = make(map[string]webhookEnvironmentModel, len(raw))
		for name, ev := range raw {
			em, ok := ev.(map[string]any)
			if !ok {
				continue
			}
			w.Environments[name] = webhookEnvironmentModel{
				URL:     dsString(em, "url"),
				Headers: webhookHeadersFromAPI(em["headers"]),
			}
		}
	}
	w.OAuth = webhookOAuthFromAPI(b["oauth"])
	w.OAuthDataRequestID = dsString(b, "oauthDataRequestId")
	return w
}

// webhookHeadersFromAPI converts a header list, returning nil when absent so an omitted list stays
// omitted rather than becoming an empty one the config never wrote.
func webhookHeadersFromAPI(v any) []webhookHeaderModel {
	raw, ok := v.([]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	out := make([]webhookHeaderModel, 0, len(raw))
	for _, it := range raw {
		hm, ok := it.(map[string]any)
		if !ok {
			continue
		}
		one := webhookHeaderModel{
			Key:       dsString(hm, "key"),
			Value:     dsString(hm, "value"), // absent: withoutWebhookSecrets removed it before this runs
			Dynamic:   types.BoolNull(),
			Required:  types.BoolNull(),
			Sensitive: types.BoolNull(),
		}
		for key, dst := range map[string]*types.Bool{
			"dynamic": &one.Dynamic, "required": &one.Required, "sensitive": &one.Sensitive,
		} {
			if bv, ok := hm[key].(bool); ok {
				*dst = types.BoolValue(bv)
			}
		}
		out = append(out, one)
	}
	return out
}

// webhookHeadersToAPI returns nil (not an empty slice) for no headers, so the key is
// omitted entirely rather than sent as `headers: []`.
func webhookHeadersToAPI(hs []webhookHeaderModel) []any {
	if len(hs) == 0 {
		return nil
	}
	out := make([]any, 0, len(hs))
	for _, h := range hs {
		value := h.Value.ValueString()
		if !h.ValueWO.IsNull() && !h.ValueWO.IsUnknown() {
			value = h.ValueWO.ValueString()
		}
		entry := map[string]any{
			"key":   h.Key.ValueString(),
			"value": value,
		}
		for key, b := range map[string]types.Bool{
			"dynamic":   h.Dynamic,
			"required":  h.Required,
			"sensitive": h.Sensitive,
		} {
			if !b.IsNull() && !b.IsUnknown() {
				entry[key] = b.ValueBool()
			}
		}
		out = append(out, entry)
	}
	return out
}

// knownString reports a usable string value, treating null, unknown and "" alike as
// "not set" (the same convention the other resources' body() builders use).
func knownString(v types.String) (string, bool) {
	if v.IsNull() || v.IsUnknown() || v.ValueString() == "" {
		return "", false
	}
	return v.ValueString(), true
}

// ---------------------------------------------------------------------------
// Validators (hand-written: terraform-plugin-framework-validators is not a dep)
// ---------------------------------------------------------------------------

// stringOneOf rejects a value outside an enum at plan time. Without it a bad `method`
// is a mid-apply 400 from the SDK, or — for a lowercase `post` — accepted and then
// wrong at runtime.
type stringOneOfValidator struct{ allowed []string }

func stringOneOf(allowed ...string) stringOneOfValidator {
	return stringOneOfValidator{allowed: allowed}
}

func (v stringOneOfValidator) Description(_ context.Context) string {
	return "value must be one of: " + strings.Join(v.allowed, ", ")
}

func (v stringOneOfValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

// DO NOT ATTACH THIS TO A Sensitive ATTRIBUTE. It echoes the rejected value into the diagnostic,
// which is the right thing for an enum — "gett" is not a method, here are the four that are — and
// wrong for a secret: `Sensitive` redacts a value where Terraform *renders* it, not inside diagnostic
// text a provider composed itself. So attaching this to `headers[].value` would print a shared secret
// in plan output.
//
// Currently attached only to `implementation` and `method`, both closed enums holding no credential
// material. Checked during the security review rather than assumed.
func (v stringOneOfValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	// Null means unset (Optional) and unknown is not judgeable yet; only known
	// values are checked.
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if slices.Contains(v.allowed, req.ConfigValue.ValueString()) {
		return
	}
	resp.Diagnostics.AddAttributeError(req.Path, "Invalid value",
		fmt.Sprintf("%q is not valid here. Expected one of: %s.", req.ConfigValue.ValueString(), strings.Join(v.allowed, ", ")))
}

// webhookEnvironmentKeys rejects an unrecognized `environments` key. This is the most
// valuable check in the block: the runtime ignores unknown environment names, so
// `environments = { prod = {...} }` deploys cleanly, leaves both real environments
// empty, and every data request silently no-ops at conversation time.
type webhookEnvironmentKeys struct{}

func (webhookEnvironmentKeys) Description(_ context.Context) string {
	return "map keys must be one of: " + strings.Join(webhookEnvironmentNames, ", ")
}

func (w webhookEnvironmentKeys) MarkdownDescription(ctx context.Context) string {
	return w.Description(ctx)
}

func (webhookEnvironmentKeys) ValidateMap(_ context.Context, req validator.MapRequest, resp *validator.MapResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	for key := range req.ConfigValue.Elements() {
		if slices.Contains(webhookEnvironmentNames, key) {
			continue
		}
		resp.Diagnostics.AddAttributeError(req.Path.AtMapKey(key), "Unknown webhook environment",
			fmt.Sprintf("%q is not a recognized environment. Expected one of: %s. "+
				"The runtime ignores unknown environment names, so this would deploy successfully and then "+
				"no-op at conversation time. Use `webhook_json` if the service has added a new environment.",
				key, strings.Join(webhookEnvironmentNames, ", ")))
	}
}
