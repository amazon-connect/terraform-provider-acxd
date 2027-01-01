// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// deploymentResource models CreateApplicationDeployment as state ( Tier-2).
//
// Encoded gotchas ( + a finding):
// - The deploy body ALWAYS carries analyticsTags:[] + contextAttributes:[]
// (omitting them 500s the handler).
// - When only build_id changes we PATCH the existing deployment in place, which
// re-points the alias without orphaning it (delete-then-POST serves a stale
// build). environment is ForceNew; build_id is updatable via PATCH.
// NOT because the service enforces one record per (application, environment):
// it does not. Measured, the live example-insurance carries
// TWO `production` deployment records at once, both on build d92aad77. An
// orphaned record has still been observed to make a later POST 500 with
// "exceeded the limit of deployments items", so the PATCH strategy stands on
// alias continuity — the reason that is actually verified — rather than on a
// cap that is not real.
// - Both Create and Update poll to `deployed`.
// - environment and language_codes are Smithy enums and are checked at PLAN time.
// Deployments are the last thing an apply reaches, so a value the service cannot
// accept costs every upstream resource that already applied, including a build
// that may have polled for minutes.
type deploymentResource struct{ c *client.Client }

func NewDeploymentResource() resource.Resource { return &deploymentResource{} }

type deploymentModel struct {
	ID            types.String   `tfsdk:"id"`
	WorkspaceID   types.String   `tfsdk:"workspace_id"`
	ApplicationID types.String   `tfsdk:"application_id"`
	BuildID       types.String   `tfsdk:"build_id"`
	Environment   types.String   `tfsdk:"environment"`
	LanguageCodes []types.String `tfsdk:"language_codes"`
	Status        types.String   `tfsdk:"status"`

	// Added 2026-09-28. All three have been in CreateApplicationDeploymentRequest for a while and
	// were simply never surfaced, which made per-environment values unreachable: the same build
	// serving development and production could not be given different context variables.
	Description      types.String            `tfsdk:"description"`
	AnalyticsTags    []types.String          `tfsdk:"analytics_tags"`
	ContextVariables map[string]types.String `tfsdk:"context_variables"`

	// The Connect alias this deployment is bound to. The SDK only began returning it on
	// 2026-09-09 (applications.smithy deploymentAlias); before that the binding was invisible
	// through the API, so there was nothing to surface.
	DeploymentAlias types.String `tfsdk:"deployment_alias"`

	// Optional per-operation timeouts; the deploy poll used to be a hardcoded 5 minutes.
	Timeouts *timeoutsCreateModel `tfsdk:"timeouts"`
}

// deploymentEnvironments is the DeploymentEnvironment enum (applications.smithy:191-196),
// the type of CreateApplicationDeploymentRequest.environment (:373) and of the same field
// on the update request (:406).
//
// Validated at plan time because `prod` is not a hypothetical typo here, it is a trained
// one: the provider's own `stage` argument spells its production stage `prod`, and
// examples/full/main.tf names the block `acxd_application_deployment "prod"` while
// requiring `environment = "production"`. Whichever way the service answers a value
// outside the enum — an error, or a deployment to something nobody asked for — the plan
// cannot do what the config says, and the two deployment blocks are the LAST thing that
// example applies, downstream of a build that polls for up to five minutes.
var deploymentEnvironments = []string{"development", "qa", "staging", "production"}

// sdkLanguageCodes is the LanguageCode enum in commons.smithy (110 members), the member type of
// LanguageCodeList. It is the type of EVERY language field in the SDK, which is why
// it is named for the enum rather than for one consumer: deployments' `language_codes`, a flow's
// `main_language_code`, and application settings' `language_code`, `language_codes` and
// `language_settings[].language_code` all validate against this one list.
//
// (An earlier comment justified a consumer-specific name by a collision with an identifier in
// application_settings.go. There is none: that file declares no package-level `languageCodes`,
// only struct fields, which cannot collide.)
//
// This is a copy of a closed enum in a mirrored model, with no build step to keep the two in
// step: a language the service adds has to be added here too, or a valid config becomes
// unplannable. That cost is accepted because the likely mistake is a case or separator slip on
// the one code nearly every config uses (`en_US`, `en-us` for `en-US`), which nothing else in the
// provider would catch — and for `language_codes` on a deployment, the attribute is written at
// the very end of an apply, downstream of a build that can poll for minutes.
var sdkLanguageCodes = []string{
	"ar-AE", "ar-KW", "ar-MEA", "ar-QA", "ar-SA", "az-AZ", "bg-BG", "bs-BA",
	"ca-ES", "cs-CZ", "da-DK", "de-AT", "de-CH", "de-DE", "el-GR",
	"en-INT", "en-CA", "en-IE", "en-IN", "en-NZ", "en-PH", "en-PK", "en-SG", "en-ZA",
	"en-EG", "en-KE", "en-KW", "en-MEA", "en-MY", "en-NG", "en-UAE", "en-AE", "en-AU",
	"en-GB", "en-QA", "en-SE", "en-US",
	"es-419", "es-ES", "es-CB", "es-US", "es-AR", "es-CL", "es-CO", "es-MX", "es-PE",
	"et-EE", "fi-FI", "fr-BE", "fr-CA", "fr-CH", "fr-DZ", "fr-FR",
	"hi-IN", "hr-HR", "hu-HU", "is-IS", "it-IT", "id-ID", "ja-JP", "kk-KZ", "ko-KR",
	"lt-LT", "lv-LV", "mk-MK", "ms-MY", "nl-BE", "nl-NL", "no-NO", "pl-PL",
	"pt-BR", "pt-PT", "ro-RO", "ru-KZ", "ru-RU", "sk-SK", "sl-SI", "sq-AL", "sr-RS",
	"sv-SE", "th-TH", "tr-TR", "uk-UA", "vi-VN", "zh-CN", "zh-HK", "zh-TW",
	// Added to the SDK model in November 2026 (public model d933fc1).
	"af-ZA", "bn-IN", "cy-UK", "en-AB", "en-WL", "fa-IR", "ga-IE", "gl-ES",
	"he-IL", "hy-AM", "km-KH", "kn-IN", "lo-LA", "ml-IN", "mr-IN", "si-LK",
	"so-SO", "su-ID", "ta-IN", "te-IN", "tl-PH", "xh-UK", "zu-ZA",
}

func (r *deploymentResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_application_deployment"
}

func (r *deploymentResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "An application deployment to one environment (action-as-state). A `build_id` change PATCHes the record in place so the Amazon Connect alias keeps serving; `application_id` and `environment` are ForceNew, and because Delete really deletes, a destroy or a replace can leave that alias pointing at nothing. Polls to `deployed`.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDAttribute(),
			"timeouts":     timeoutsCreateSchema("5m"),
			"id":           schema.StringAttribute{Computed: true, MarkdownDescription: "Server deployment id (UUID).", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"application_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Application that owns the deployment (e.g. `acxd_application.assistant.id`). ForceNew: the deployment record lives under one application and its API path needs both halves.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			// build_id carries NO plan-time validator, and that is the audited answer, not an
			// omission. applications.smithy:369 types buildIdentifier as UUIDv4, which does
			// carry @pattern + @length(36,36) (commons.smithy:6-7) — but every config sources
			// this from `acxd_application_build.<name>.build_id`, unknown until the build
			// applies, so a pattern check could only ever judge a hand-written or imported id
			// while standing ready to reject any id the service later issues in a form the
			// mirrored pattern does not cover. No id attribute anywhere in this provider is
			// pattern-validated, for that reason.
			"build_id": schema.StringAttribute{Required: true, MarkdownDescription: "Build to deploy. Changing it PATCHes the existing deployment in place."},
			"environment": schema.StringAttribute{
				Required:            true,
				Validators:          []validator.String{stringOneOf(deploymentEnvironments...)},
				MarkdownDescription: "One of `development`, `qa`, `staging`, `production` (the SDK's DeploymentEnvironment enum), checked at plan time. Note the spelling is `production`, not `prod`. ForceNew (a different env is a different deployment record).",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			// Optional-only (NOT Computed): a Computed list can resolve to an "unknown"
			// the framework can't place into the []types.String model during apply
			// (verified live: "Received unknown value ... Path: language_codes").
			// examples/lifecycle supplies it; examples/full's two deployment blocks omit it, and
			// the write path defaults the request body to ["en-US"] in that case.
			"language_codes": schema.ListAttribute{
				Optional:            true,
				ElementType:         types.StringType,
				Validators:          []validator.List{languageCodeMembers{}},
				MarkdownDescription: "Languages this deployment serves, e.g. `[\"en-US\"]`. Each entry must be a member of the SDK's LanguageCode enum (`en-US`, `en-GB`, `fr-FR`, `ja-JP`, `pt-BR`, `es-MX`, ...), checked at plan time. When omitted the request body defaults to `[\"en-US\"]` and state stays null — the default is applied on write, not surfaced in the plan.",
			},
			"description": schema.StringAttribute{
				Optional: true,
				Computed: true,
				// Computed because the API ignores a clear. Removing it used to plan the removal on every
				// run, and each apply of that plan redeployed the build.
				MarkdownDescription: "Free-text description of the deployment (SDK `description`, max 200 printable ASCII). Updatable in place. Omit it to leave the current one alone. The API ignores a request to clear it, so `\"\"` on a deployment that has one fails at plan time.",
				PlanModifiers:       []planmodifier.String{nullOnCreate(), stringplanmodifier.UseStateForUnknown()},
			},
			// Optional-only, NOT Computed, for the same reason as language_codes above: a Computed
			// collection can resolve to an "unknown" the framework cannot place into the model
			// during apply.
			"analytics_tags": schema.ListAttribute{
				Optional:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "Analytics tag labels applied to this deployment, e.g. `[\"checkout\"]`, so conversations it serves can be reported on separately. Each label must name a tag that already exists in the workspace — deploying does not create one, so pair this with an `acxd_analytics_tag` resource and let the reference order the apply. Sent as the SDK's `analyticsTags` list of `{label}` objects; a flat list of strings is the useful form here because label is the only member.",
			},
			"context_variables": schema.MapAttribute{
				Optional:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "Per-environment context variable values, e.g. `{ tier = \"gold\" }`. This is how one build serves several environments with different values; the variables themselves are declared by `acxd_context_variable`. Sent as the SDK's `contextVariables` list of `{key, value}` objects — a map is the useful form because the wire list is keyed and unordered. A value that parses as JSON is sent as that JSON (`42` as a number, `{\"a\":1}` as an object); anything else is sent as a string. To force a string that would otherwise parse as a number, quote it: `\"\\\"42\\\"\"`. **Write a structured value compactly** — `{\"a\":1,\"b\":2}`, no spaces: the service stores parsed JSON, so this reads back in one canonical form (compact, keys sorted) and a config that wrote `{\"a\": 1}` with spacing shows a diff on every plan. Key order does not matter, only whitespace. Prefer `jsonencode({ a = 1 })`, which always emits the compact form. Scalars and plain strings are unaffected.",
			},
			"status":           schema.StringAttribute{Computed: true, MarkdownDescription: "deployed | scheduled | failed. Null when the provider had to fall back to the collection listing, which does not carry a status field."},
			"deployment_alias": schema.StringAttribute{Computed: true, MarkdownDescription: "The Amazon Connect alias this deployment is bound to, as assigned by the service. Read-only: there is no operation to set, repoint or delete an alias, so this makes the binding legible rather than manageable — useful when a deployment routes somewhere unexpected. Null against an API that predates `deploymentAlias` (added 2026-09-09), and null when the provider falls back to the collection listing."},
		},
	}
}

func (r *deploymentResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

func (m *deploymentModel) langs() []any {
	if len(m.LanguageCodes) == 0 {
		return []any{"en-US"}
	}
	out := make([]any, 0, len(m.LanguageCodes))
	for _, l := range m.LanguageCodes {
		out = append(out, l.ValueString())
	}
	return out
}

// analyticsTagsBody turns the flat label list into the SDK's [{label}] form. Always returns a
// non-nil slice: the deploy handler requires the key to be present, and an absent one 500s.
func (m *deploymentModel) analyticsTagsBody() []any {
	out := make([]any, 0, len(m.AnalyticsTags))
	for _, t := range m.AnalyticsTags {
		out = append(out, map[string]any{"label": t.ValueString()})
	}
	return out
}

// contextVariablesBody turns the map into the SDK's [{key, value}] form, interpreting each value the
// way toDocument does on the CloudFormation side: valid JSON goes as JSON, anything else as a string.
func (m *deploymentModel) contextVariablesBody() []any {
	out := make([]any, 0, len(m.ContextVariables))
	// Sorted so the request body is stable across applies; Go map iteration order is randomized, and
	// an unstable body makes request logs and any future body-hash comparison useless.
	keys := make([]string, 0, len(m.ContextVariables))
	for k := range m.ContextVariables {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, map[string]any{"key": k, "value": jsonOrString(m.ContextVariables[k].ValueString())})
	}
	return out
}

// jsonOrString interprets a config-supplied string as the SDK's arbitrary JSON Document.
//
// Anything that does not parse is passed through as the string it is. Two details do real work:
//
//   - UseNumber decodes numbers as json.Number, which is the RAW TEXT rather than a float64. Without
//     it, 0.1234567890123456789 decodes to a float64 and is SENT as 0.12345678901234568 — the config's
//     value truncated on the way to the service, not merely on the way back. It also keeps 1e10, 1E+10
//     and 1.50 byte-exact, where float64 rewrites all three. (The CloudFormation side needs Jackson's
//     USE_BIG_DECIMAL_FOR_FLOATS for the precision half and still normalizes those three forms, so
//     this is one place the provider is the more faithful of the two.)
//   - d.More() reproduces what json.Unmarshal gives for free and a Decoder does not: rejection of
//     input that parses and then continues. Without it "42 43" decodes to 42 and "43" is silently
//     discarded, sending a value the config never wrote.
func jsonOrString(raw string) any {
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return raw
	}
	if d.More() {
		return raw
	}
	return v
}

// documentToString is the inverse of jsonOrString, and it has to be an exact inverse or every plan
// after an apply reports drift that is not there.
//
// The subtle case is a string whose own text is valid JSON: a stored string "42" must come back as the
// quoted form, because that is what the config wrote to get a string. Returning the bare text would
// have the next plan compare the config's "\"42\"" against 42 and call it a change.
func documentToString(v any) string {
	if s, ok := v.(string); ok {
		if _, staysString := jsonOrString(s).(string); staysString {
			return s
		}
		if b, err := json.Marshal(s); err == nil {
			return string(b)
		}
		return s
	}
	if b, err := json.Marshal(v); err == nil {
		return string(b)
	}
	return fmt.Sprint(v)
}

// deployBody sends the full body on both create and update, because a partial update 500s. The empty
// forms are deliberate: they are what makes removing a value from a config actually clear it.
func (m *deploymentModel) deployBody() map[string]any {
	return map[string]any{
		"buildIdentifier": m.BuildID.ValueString(),
		"environment":     m.Environment.ValueString(),
		"languageCodes":   m.langs(),
		"description":     m.Description.ValueString(),
		"analyticsTags":   m.analyticsTagsBody(),
		// Was `contextAttributes` until 2026-09-28, which is the name upstream retired when the
		// resource was renamed (contextAttributes.smithy -> contextVariables.smithy). The old key was
		// being sent to an API that no longer reads it, so the empty-array workaround it was there to
		// satisfy had quietly stopped applying.
		"contextVariables": m.contextVariablesBody(),
	}
}

// buildLanguageMismatch reports a deployment language its build was not built with, before the
// deployment is sent. The service accepts such a deployment and then fails it with no reason on the
// record (found by the end-to-end translation test, 2026-12-18: dropping es-US from the application's
// languages, rebuilding and redeploying with language_codes [en-US, es-US] failed while the old
// deployment kept serving). The build's GET carries `languageSettings`, filled even when the build
// config sets no languages, so that is what to compare with. Best-effort: if the build cannot be read
// or names no languages, nothing is checked and the deployment proceeds as before.
func buildLanguageMismatch(ctx context.Context, c *client.Client, appID, buildID string, wanted []any) string {
	if buildID == "" {
		return ""
	}
	res, err := c.Do(ctx, "GET", "/sdk/applications/"+appID+"/builds/"+buildID, nil)
	if err != nil || res == nil {
		return ""
	}
	settings, _ := res.Body["languageSettings"].([]any)
	have := map[string]bool{}
	var haveList []string
	for _, s := range settings {
		if o, ok := s.(map[string]any); ok {
			if code, ok := o["languageCode"].(string); ok && code != "" && !have[code] {
				have[code] = true
				haveList = append(haveList, code)
			}
		}
	}
	if len(have) == 0 {
		return ""
	}
	var missing []string
	for _, w := range wanted {
		if s, ok := w.(string); ok && !have[s] {
			missing = append(missing, s)
		}
	}
	if len(missing) == 0 {
		return ""
	}
	sort.Strings(haveList)
	return fmt.Sprintf("language_codes asks for %s, but build %s was built with only %s. The service accepts such a "+
		"deployment and then fails it with no reason on the record. Add the language to the application's "+
		"settings.language_codes (or the build's language_codes) and rebuild, or remove it from this deployment's "+
		"language_codes. A deployment without language_codes deploys en-US.",
		strings.Join(missing, ", "), buildID, strings.Join(haveList, ", "))
}

func (r *deploymentResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m deploymentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	appID := m.ApplicationID.ValueString()
	if msg := buildLanguageMismatch(ctx, c, appID, m.BuildID.ValueString(), m.langs()); msg != "" {
		resp.Diagnostics.AddAttributeError(path.Root("language_codes"), "Deployment languages not in the build", msg)
		return
	}
	res, err := c.Do(ctx, "POST", "/sdk/applications/"+appID+"/deployments", m.deployBody())
	if err != nil {
		resp.Diagnostics.AddError("Create deployment failed",
			err.Error()+"\n\nIf this is 'exceeded the limit of deployments items', the environment already has a deployment; import it and change build_id to PATCH in place.")
		return
	}
	depID, _ := res.Body["deploymentId"].(string)
	if depID == "" {
		resp.Diagnostics.AddError("Create deployment failed", "response had no deploymentId")
		return
	}
	status, rec, err := r.poll(ctx, c, appID, depID, timeoutCreate(m.Timeouts, 5*time.Minute))
	if err != nil {
		resp.Diagnostics.AddError("Deployment did not settle", err.Error())
		return
	}
	m.ID = types.StringValue(depID)
	m.Status = types.StringValue(status)
	m.DeploymentAlias = settledAlias(rec, types.StringNull())
	// Do NOT mutate LanguageCodes here: it's Optional (not Computed), so state must
	// echo config exactly. The API body defaults to en-US via langs() when empty.
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	// State is written even when the deployment failed, so the record is tracked rather than
	// orphaned: Terraform marks a resource whose create returned an error as tainted, and the next
	// apply replaces it.
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	deploymentFailedError(&resp.Diagnostics, depID, status)
}

// settledAlias resolves the Computed `deployment_alias` after a write. It is unknown in the plan, and
// a Computed attribute left unknown after apply fails the apply ("Provider returned invalid result
// object after apply"); Create and Update used to leave it so on every write since the attribute was
// added (2026-09-09). Taken from the polled record when the service reports it, else the prior value
// (Update) or null (Create), matching Read's rule of never overwriting a good value with nothing.
// Found by TestDeploymentFailedStatusFailsTheApply's success case.
func settledAlias(rec map[string]any, prior types.String) types.String {
	if a := firstString(rec, "deploymentAlias"); a != "" {
		return types.StringValue(a)
	}
	if prior.IsUnknown() {
		return types.StringNull()
	}
	return prior
}

// deploymentFailedError turns a terminal "failed" status into an apply error. poll() returns
// "failed" with a nil error because it is a terminal state, not a polling problem; without this,
// Create and Update wrote "failed" into state and the apply reported success. Found by the CSE
// security scan (SEC-7959011856E34B1D889C4F13F369D224); acxd_live_sync_script_deployment already
// handled the same condition this way.
func deploymentFailedError(diags *diag.Diagnostics, depID, status string) {
	if status != "failed" {
		return
	}
	diags.AddError("Deployment failed",
		"Deployment "+depID+" reached deploymentStatus \"failed\". The deployment record carries no "+
			"failure reason. Check the build it points at; the next apply retries the deployment.")
}

// ModifyPlan refuses the one change the service would acknowledge and ignore.
func (r *deploymentResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	refuseIgnoredClear(ctx, req, &resp.Diagnostics, "description", "deployment", "", "application_id", "environment", "workspace_id")
}

func (r *deploymentResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m deploymentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	var state deploymentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	appID := m.ApplicationID.ValueString()
	depID := state.ID.ValueString()
	if msg := buildLanguageMismatch(ctx, c, appID, m.BuildID.ValueString(), m.langs()); msg != "" {
		resp.Diagnostics.AddAttributeError(path.Root("language_codes"), "Deployment languages not in the build", msg)
		return
	}
	// PATCH-in-place: re-point the existing deployment record to the new build,
	// preserving the alias binding ( / a finding).
	if _, err := c.Do(ctx, "PATCH", "/sdk/applications/"+appID+"/deployments/"+depID, m.deployBody()); err != nil {
		resp.Diagnostics.AddError("Update deployment failed", err.Error())
		return
	}
	// This redeploy polls with the CREATE timeout, while the schema advertises only
	// `timeouts { create }`: setting `create` is the way to give a slow redeploy more room,
	// and it governs both paths. Honoring a separate `update` needs a third per-shape model
	// in timeouts.go (which explains why one model per shape is mandatory — a struct field
	// the schema does not declare fails the apply outright), so the asymmetry is recorded
	// here rather than papered over with a timeout the resource advertises and ignores.
	status, rec, err := r.poll(ctx, c, appID, depID, timeoutCreate(m.Timeouts, 5*time.Minute))
	if err != nil {
		resp.Diagnostics.AddError("Deployment did not settle", err.Error())
		return
	}
	m.ID = types.StringValue(depID)
	m.Status = types.StringValue(status)
	m.DeploymentAlias = settledAlias(rec, state.DeploymentAlias)
	// Do NOT mutate LanguageCodes here: it's Optional (not Computed), so state must
	// echo config exactly. The API body defaults to en-US via langs() when empty.
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	deploymentFailedError(&resp.Diagnostics, depID, status)
}

// poll waits for a terminal status and returns it with the deployment record it came from, so callers
// can settle the other Computed attributes from the same read.
func (r *deploymentResource) poll(ctx context.Context, c *client.Client, appID, depID string, wait time.Duration) (string, map[string]any, error) {
	deadline := time.Now().Add(wait)
	for {
		res, err := c.Do(ctx, "GET", "/sdk/applications/"+appID+"/deployments/"+depID, nil)
		if err != nil {
			return "", nil, err
		}
		// The deployments GET returns a list; find our record.
		status := ""
		var rec map[string]any
		if items, ok := res.Body["items"].([]any); ok {
			for _, it := range items {
				if d, ok := it.(map[string]any); ok {
					if d["deploymentId"] == depID {
						status, _ = d["deploymentStatus"].(string)
						rec = d
					}
				}
			}
		} else {
			status, _ = res.Body["deploymentStatus"].(string)
			rec = res.Body
		}
		if status == "deployed" || status == "failed" {
			return status, rec, nil
		}
		if time.Now().After(deadline) {
			return status, rec, context.DeadlineExceeded
		}
		select {
		case <-ctx.Done():
			return status, rec, ctx.Err()
		case <-time.After(4 * time.Second):
		}
	}
}

func (r *deploymentResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m deploymentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", "/sdk/applications/"+m.ApplicationID.ValueString()+"/deployments/"+m.ID.ValueString(), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.State.RemoveResource(ctx)
			return
		}
		if isAuthDenial(res, err) {
			authDenialError(&resp.Diagnostics, "deployment "+m.ID.ValueString(), err)
			return
		}
		resp.Diagnostics.AddError("Read deployment failed", err.Error())
		return
	}
	// The deployments GET can answer with a list; pick out our record (same shape
	// handling as poll()).
	rec := res.Body
	if items, ok := res.Body["items"].([]any); ok {
		rec = nil
		for _, it := range items {
			if d, ok := it.(map[string]any); ok && d["deploymentId"] == m.ID.ValueString() {
				rec = d
			}
		}
		if rec == nil { // present in the collection response but not in it ⇒ gone
			resp.State.RemoveResource(ctx)
			return
		}
	}
	if s := firstString(rec, "deploymentStatus", "status"); s != "" {
		m.Status = types.StringValue(s)
	}
	// Refreshed unconditionally when present, like status: the alias is assigned by the service and
	// can be repointed outside Terraform, so a stale value in state would be misleading in exactly
	// the situation you would consult it — a deployment serving the wrong thing. Left untouched when
	// absent, because that is what an API predating `deploymentAlias` (2026-09-09) returns, and what
	// the collection-listing fallback returns; overwriting with empty would erase a good value.
	if a := firstString(rec, "deploymentAlias"); a != "" {
		m.DeploymentAlias = types.StringValue(a)
	}
	// `build_id` IS REFRESHED UNCONDITIONALLY, and that is a bug fix — the highest-consequence one in
	// this resource.
	//
	// It used to be hydrated only when null, on the "import needs a faithful snapshot, steady state
	// leaves config authoritative" reasoning below. The effect was that re-pointing a deployment at a
	// different build OUTSIDE Terraform produced NO DIFF: the record said build B, state said build A,
	// and `terraform plan` reported "No changes". That is the silent-wrong-build failure this provider
	// warns adopters about — except that upstream report is about the Connect ALIAS, which the SDK
	// genuinely does not expose, while the deployment record's own buildIdentifier is right here in the
	// response and was simply not being read. Reproduced by
	// TestAccExternalDrift/acxd_application_deployment, which re-points the deployment through the SDK
	// and asserts the next plan notices.
	//
	// Safe to refresh unconditionally precisely because `build_id` is REQUIRED: a configuration always
	// supplies one, so there is no null-config case for a server value to fight with, and a server
	// value that differs from the config is drift by definition. That is what separates it from
	// `language_codes` below, which is Optional and defaults server-side — refreshing that one
	// unconditionally would write ["en-US"] into state for a config that omits it and diff forever.
	if v := firstString(rec, "buildIdentifier", "buildId"); v != "" {
		m.BuildID = types.StringValue(v)
	}
	// EXCEPTION — import: `environment` is Required, so with no prior state it is null and the first
	// plan wants to change it — which for `environment` is a REPLACE of a live deployment (and Delete
	// really deletes), so hydrate it from the API to produce a faithful snapshot. Left conditional
	// because it is ForceNew: an out-of-band environment change is not something a plan should quietly
	// adopt into state.
	if m.Environment.IsNull() || m.Environment.ValueString() == "" {
		if v := firstString(rec, "environment"); v != "" {
			m.Environment = types.StringValue(v)
		}
	}
	// The three fields added 2026-09-28 all refresh on the same rule, which is neither of the two
	// above: set when the service returns something, AND ALSO when state already holds a value but
	// the service returns nothing. The second half is what catches an out-of-band CLEAR — without it,
	// deleting a deployment's context variables through the API or console produces no diff. The
	// first half is what keeps a config that omits the field from diffing forever, because the write
	// path sends the empty form and reading that back as an empty (not null) value would fight the
	// config on every plan.
	if d := firstString(rec, "description"); d != "" || !m.Description.IsNull() {
		m.Description = types.StringValue(d)
	}
	if raw, ok := rec["analyticsTags"].([]any); ok && (len(raw) > 0 || len(m.AnalyticsTags) > 0) {
		tags := make([]types.String, 0, len(raw))
		for _, it := range raw {
			if t, ok := it.(map[string]any); ok {
				if label, ok := t["label"].(string); ok {
					tags = append(tags, types.StringValue(label))
				}
			}
		}
		m.AnalyticsTags = tags
	}
	if raw, ok := rec["contextVariables"].([]any); ok && (len(raw) > 0 || len(m.ContextVariables) > 0) {
		vars := make(map[string]types.String, len(raw))
		for _, it := range raw {
			if kv, ok := it.(map[string]any); ok {
				if key, ok := kv["key"].(string); ok {
					vars[key] = types.StringValue(documentToString(kv["value"]))
				}
			}
		}
		m.ContextVariables = vars
	}
	if len(m.LanguageCodes) == 0 {
		if raw, ok := rec["languageCodes"].([]any); ok {
			for _, it := range raw {
				if s, ok := it.(string); ok {
					m.LanguageCodes = append(m.LanguageCodes, types.StringValue(s))
				}
			}
		}
	}
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// Delete calls DeleteApplicationDeployment (applications.smithy: DELETE
// /sdk/applications/{applicationIdentifier}/deployments/{deploymentIdentifier}).
//
// A state-only removal here was worse than the alias orphaning it tried to avoid: a destroy
// that left the record behind made the next `apply` POST 500 with "exceeded the limit of
// deployments items" — an unrecoverable state for a config that no longer tracks the record.
// (That error is NOT a per-environment cap of one: the service holds two `production` records for
// example-insurance today. Whatever it counts, an orphan contributes to it.)
// The alias-orphaning concern only
// applies to delete-then-POST as an UPDATE strategy, which Update avoids by
// PATCHing in place; a genuine destroy should really destroy.
func (r *deploymentResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m deploymentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	appID := m.ApplicationID.ValueString()
	depID := m.ID.ValueString()
	if appID == "" || depID == "" {
		// Nothing addressable to delete; an empty path segment would 403 on an
		// unmatched route rather than delete anything.
		return
	}
	if res, err := c.Do(ctx, "DELETE", "/sdk/applications/"+appID+"/deployments/"+depID, nil); err != nil {
		if res == nil || res.Status != 404 { // 404 ⇒ already gone, which is success
			resp.Diagnostics.AddError("Delete deployment failed", err.Error())
		}
	}
}

// ImportState takes a COMPOSITE id "applicationId/deploymentId": a deployment lives
// under an application and its GET path needs both halves. Passing through only the
// deployment id left application_id null, so Read hit
// /sdk/applications//deployments/<id> and the Required application_id showed up as a
// spurious replace on the very first plan.
//
//	terraform import acxd_application_deployment.dev <appUuid>/<deploymentUuid>
func (r *deploymentResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	appID, depID, err := splitTwoPartID(req.ID, "applicationId", "deploymentId")
	if err != nil {
		resp.Diagnostics.AddError("Invalid deployment import id", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("application_id"), appID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), depID)...)
}

// ---------------------------------------------------------------------------
// Validators
// ---------------------------------------------------------------------------

// languageCodeMembers checks every ELEMENT of `language_codes` against the LanguageCode
// enum. stringOneOf covers a whole string attribute; a list needs the check applied per
// element, and the diagnostic has to name the index or the reader is left hunting through
// the list for the entry the provider objected to.
//
// The message names a handful of members instead of all 87: an error listing the entire
// enum is a wall the reader scrolls past, and the failure that motivates this check is a
// case or separator slip on a code they already know.
type languageCodeMembers struct{}

func (languageCodeMembers) Description(_ context.Context) string {
	return "every element must be a LanguageCode enum member, e.g. en-US, en-GB, fr-FR, ja-JP"
}

func (l languageCodeMembers) MarkdownDescription(ctx context.Context) string {
	return l.Description(ctx)
}

func (languageCodeMembers) ValidateList(_ context.Context, req validator.ListRequest, resp *validator.ListResponse) {
	// Null = the Optional attribute is unset (the body then defaults to en-US); unknown =
	// the whole list comes from somewhere not resolved yet. Neither is judgeable.
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	for i, el := range req.ConfigValue.Elements() {
		s, ok := el.(types.String)
		if !ok || s.IsNull() || s.IsUnknown() {
			continue // a per-element unknown resolves during apply; the type is the schema's job
		}
		if slices.Contains(sdkLanguageCodes, s.ValueString()) {
			continue
		}
		resp.Diagnostics.AddAttributeError(req.Path.AtListIndex(i), "Invalid language code",
			fmt.Sprintf("%q is not a LanguageCode member. Codes are case-sensitive and hyphenated, "+
				"e.g. en-US, en-GB, fr-FR, ja-JP, pt-BR, es-MX.", s.ValueString()))
	}
}
