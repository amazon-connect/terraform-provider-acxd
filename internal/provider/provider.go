// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// acxdProvider implements the Terraform provider. One instance is one API token, which resolves
// to exactly one team and therefore one Amazon Connect instance; the workspace is per-resource.
type acxdProvider struct {
	version string
}

// New returns a provider factory for the given build version.
func New(version string) func() provider.Provider {
	return func() provider.Provider {
		return &acxdProvider{version: version}
	}
}

type providerModel struct {
	Endpoint    types.String `tfsdk:"endpoint"`
	Region      types.String `tfsdk:"region"`
	APIToken    types.String `tfsdk:"api_token"`
	WorkspaceID types.String `tfsdk:"workspace_id"`
}

func (p *acxdProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "acxd"
	resp.Version = p.version
}

func (p *acxdProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages agentic CX designer (ACXD) conversational applications in Amazon Connect Customer as code.\n\n" +
			"Configuration is two things: the **API token** (the only credential) and the **region** of the " +
			"Amazon Connect instance it belongs to. Nothing else identifies the instance — the token does, " +
			"because it resolves to exactly one team and a team *is* one Connect instance.\n\n" +
			"Every attribute below falls back to its environment variable when it is omitted or set to `null`. " +
			"An attribute that is *present* but set to an empty string is a configuration error rather than a " +
			"fallback, so an input variable that resolves to `\"\"` cannot silently retarget the provider.",
		Attributes: map[string]schema.Attribute{
			"region": schema.StringAttribute{
				Optional:   true,
				Validators: []validator.String{regionName{}},
				MarkdownDescription: "AWS region of the Amazon Connect instance this token belongs to, e.g. " +
					"`ca-central-1`. Resolves the SDK gateway `https://api.acxd.connect.<region>.amazonaws.com`.\n\n" +
					"**A token belongs to exactly one instance in one region.** Presenting it to another region's " +
					"gateway returns `401 Unauthorized` — the same response as a revoked or malformed token — so " +
					"this must match. `data.acxd_team` reports the instance ARN a token resolves to, and the region " +
					"is that ARN's fourth field.\n\n" +
					"Either `region` or `endpoint` is required; there is deliberately no default, because a default " +
					"region would silently pick one. Env: `ACXD_REGION`.",
			},
			"endpoint": schema.StringAttribute{
				Optional:   true,
				Validators: []validator.String{endpointURL{}},
				MarkdownDescription: "Explicit SDK gateway base URL, for a private stage the region rule does not " +
					"cover: an absolute `http`/`https` URL including any stage path. **Overrides `region`.**\n\n" +
					"An empty string is rejected rather than treated as unset, so `endpoint = var.x` cannot " +
					"silently fall back to `region` when `var.x` is `\"\"` — use `null` for that. " +
					"Env: `ACXD_SDK_URL`.",
			},
			"api_token": schema.StringAttribute{
				Optional:  true,
				Sensitive: true,
				MarkdownDescription: "ACXD SDK API token, sent as `x-api-key`. An `acxd_live_…` API " +
					"token — **not** the browser JWT, which is rejected with `401 Unauthorized`.\n\n" +
					"**It does not expire**, so a `401` is nearly always a `workspace_id` the token cannot " +
					"reach or a `region` mismatch rather than a stale credential; all three failures look " +
					"identical. The first token is issued in the Amazon Connect console; after that, an " +
					"account-administrator token can issue more through the API (`CreateApiToken`).\n\n" +
					"Like `endpoint`, an empty string counts as supplied and does not fall back to the " +
					"environment; use `null` for that. Env: `ACXD_SDK_API_TOKEN`.\n\n" +
					"Every API call needs it, and the provider sends no request without one. The " +
					"provider still configures without it, so a module at `count = 0` can be planned " +
					"before a token exists.",
			},
			"workspace_id": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "Default workspace for resources that do not set their own, sent as " +
					"`x-workspace-id`. Every resource and data source accepts a `workspace_id` that overrides " +
					"this, so one provider instance can span several workspaces — and so a workspace created " +
					"by `acxd_workspace` can be populated **in the same apply**.\n\n" +
					"May be omitted entirely if every resource sets its own. It **cannot** reference a resource " +
					"created in the same apply: Terraform forbids provider configuration that depends on a " +
					"computed attribute, which is precisely why the per-resource form exists.\n\n" +
					"Like `endpoint`, an empty string counts as supplied and does not fall back to the " +
					"environment; use `null` for that. Env: `ACXD_WORKSPACE_ID`.",
			},
		},
	}
}

// configuredString returns the value of an attribute the practitioner actually wrote:
// present (not null) and resolved (not unknown), INCLUDING the empty string.
//
// Deliberately unlike knownString in data_request_webhook.go, which folds "" into "unset".
// For provider config that fold is the defect: it is what let an empty `endpoint` mean
// "no endpoint" and resolve to the default stage's gateway.
func configuredString(v types.String) (string, bool) {
	if v.IsNull() || v.IsUnknown() {
		return "", false
	}
	return v.ValueString(), true
}

// lookupEnvWithLegacy reads env, falling back to its pre-rename NLX_ spelling. It returns the
// value and, when the fallback was used, the legacy variable name so the caller can warn.
//
// One release of grace: the provider was called `nlx` until the service settled on ACXD as the
// product name, and every shell profile, CI job and runbook written before then exports NLX_*.
// Honoring those turns a baffling "workspace_id is required" into a fixable message, for six
// lines. Removed in the next major version.
func lookupEnvWithLegacy(env string) (value, legacyUsed string) {
	if v := os.Getenv(env); v != "" {
		return v, ""
	}
	legacy := strings.Replace(env, "ACXD_", "NLX_", 1)
	if legacy == env {
		return "", ""
	}
	if v := os.Getenv(legacy); v != "" {
		return v, legacy
	}
	return "", ""
}

func (p *acxdProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var cfg providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// `stage` and `endpoint` are re-checked here, against the same rules the plan-time
	// validators use, because a validator never sees a value that is UNKNOWN during plan
	// (`endpoint = var.x` fed by another resource) and only resolves at apply. Both are
	// values that silently RETARGET the provider when they are wrong, so the apply-only
	// path needs the check too. A missing token is not an error here: the client refuses to
	// send any request without one, so only an operation that calls the API fails.
	if v, ok := configuredString(cfg.Endpoint); ok {
		if err := client.ValidateEndpoint(v); err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("endpoint"), "Invalid SDK endpoint", err.Error())
		}
	}
	if v, ok := configuredString(cfg.Region); ok {
		if detail := regionFault(v); detail != "" {
			resp.Diagnostics.AddAttributeError(path.Root("region"), "Invalid region", detail)
		}
	}
	// AN UNKNOWN workspace_id IS A DIFFERENT MISTAKE FROM A MISSING ONE, AND MUST NOT SHARE ITS
	// MESSAGE. Terraform hands unknown values to ConfigureProvider rather than refusing outright, so
	// `workspace_id = acxd_workspace.ws.id` arrives here as unknown. It used to fall through to
	// client.New and surface as "workspace_id is required: set `workspace_id` in the provider
	// block" — advice that is actively wrong, because the attribute WAS set. The reader's next move
	// is to check the thing they already did.
	//
	// Since the workspace requirement moved off New() (a resource may supply its own), an unknown
	// here would otherwise degrade further still: configuration would succeed and every resource
	// would fail mid-apply. So catch it at plan time and name the actual fix.
	if cfg.WorkspaceID.IsUnknown() {
		resp.Diagnostics.AddAttributeError(path.Root("workspace_id"),
			"Provider workspace_id is not known at plan time",
			"`workspace_id` refers to a value that does not exist yet — almost always an "+
				"`acxd_workspace` created in the same apply. Terraform does not allow provider "+
				"configuration to depend on a managed resource's computed attribute, and `-target` "+
				"hides that dependency rather than removing it.\n\n"+
				"You do not need a second apply for this. Set `workspace_id` on the RESOURCES "+
				"instead, where it is an ordinary attribute and therefore an ordinary dependency:\n\n"+
				"    resource \"acxd_workspace\" \"ws\" { name = \"my-workspace\" }\n\n"+
				"    resource \"acxd_flow\" \"greet\" {\n"+
				"      workspace_id = acxd_workspace.ws.id\n"+
				"      flow_id      = \"greet\"\n"+
				"    }\n\n"+
				"Leave the provider's `workspace_id` unset, or set it to a workspace that already "+
				"exists to act as the default for resources that omit their own.")
	}
	if resp.Diagnostics.HasError() {
		return
	}

	// Config value wins over env var, matching Terraform provider convention.
	//
	// "Present in configuration" is configuredString's IsNull test, NOT an empty
	// ValueString: an attribute the practitioner wrote is honored even when it is empty, and
	// the emptiness is then an error (above, or client.New for the credentials). Keying on
	// `ValueString() == ""` instead made `endpoint = var.prod_endpoint` with an empty
	// variable — the idiomatic optional-string pattern — fall through to ACXD_SDK_URL and
	// then to the default stage, so a provider aliased "prod" wrote to the service silently.
	//
	// Unknown falls back to the environment: there is nothing to honor yet.
	pick := func(v types.String, env string) string {
		if s, ok := configuredString(v); ok {
			return s
		}
		val, legacy := lookupEnvWithLegacy(env)
		if legacy != "" {
			resp.Diagnostics.AddWarning(
				"Deprecated environment variable "+legacy,
				fmt.Sprintf("%s was read because %s is not set. The provider was renamed from "+
					"`nlx` to `acxd` when the service settled on ACXD as the product name; rename "+
					"the variable to %s. %s stops working in the next major version.", legacy, env, env, legacy))
		}
		return val
	}
	region := pick(cfg.Region, "ACXD_REGION")

	c, err := client.New(client.Config{
		Region:      region,
		Endpoint:    pick(cfg.Endpoint, "ACXD_SDK_URL"),
		APIToken:    pick(cfg.APIToken, "ACXD_SDK_API_TOKEN"),
		WorkspaceID: pick(cfg.WorkspaceID, "ACXD_WORKSPACE_ID"),
		// scripts/install.sh stamps this via `-ldflags -X main.version=<tag>`; a plain `go build`
		// (including the GNUmakefile targets) leaves it "dev", so the User-Agent reports
		// "dev" for anything not built from a release.
		Version: p.version,
	})
	if err != nil {
		resp.Diagnostics.AddError("Invalid ACXD provider configuration", err.Error())
		return
	}
	preflight(ctx, c, region, &resp.Diagnostics)
	resp.ResourceData = c
	resp.DataSourceData = c
}

// preflight checks the credential once, at configure time, instead of letting every resource
// discover the same failure separately.
//
// WHY IT EARNS AN EXTRA REQUEST. `GET /sdk/team` is the cheapest call in the API — no arguments, one
// record — and it is the only one that reports which Amazon Connect instance a token resolves to.
// Without it, a misconfigured provider produces N confusing per-resource errors; with it, one clear
// provider-level error. The AWS provider does the same thing with `sts:GetCallerIdentity`.
//
// THE FAILURE IT EXISTS FOR: a token belongs to exactly one instance in ONE REGION, and presenting it
// to another region's gateway returns a bare `401 Unauthorized` — byte-identical to a revoked or
// malformed token (verified: a ca-central-1 token is rejected by both us-east-1 and us-west-2). So the
// most likely first-run mistake is also the least diagnosable one, and someone will mint a second
// token that fails the same way. Saying so here is the whole point.
//
// TRI-STATE, DELIBERATELY, matching this provider's "reads never guess" rule:
//
// - auth refused -> ERROR. Nothing will work; failing now with an explanation beats failing later
// without one.
// - reachable -> compare the instance's region with what was configured, and WARN on a
// mismatch. Only reachable via an `endpoint` override, and it means the provider is writing
// somewhere other than the region the config names.
// - anything else -> WARNING, not an error. A transient network fault or an unrelated 500 must not
// block an apply that would otherwise succeed; that would make a preflight worse than none.
func preflight(ctx context.Context, c *client.Client, configuredRegion string, diags *diag.Diagnostics) {
	// SKIPPED WITHOUT A PROVIDER-LEVEL WORKSPACE, and this is not a corner case. `GET /sdk/team`
	// is a `/sdk/*` route, so the front door demands `x-workspace-id` on it like every other — and
	// the client fails closed when no workspace is selected rather than sending a request that would
	// 400. A configuration where every resource carries its own `workspace_id` and the provider block
	// carries none is legitimate and supported, so there is nothing to check here and refusing would
	// break it.
	//
	// Found by running it: the first version of this preflight turned a perfectly good
	// region-only configuration into "no workspace selected" at provider-configure time.
	if c.WorkspaceID() == "" {
		return
	}
	// SKIPPED WITHOUT A TOKEN, quietly. Terraform configures the provider for a module at `count = 0`
	// too, and a warning on every such plan would be noise. Any request that needs the token fails
	// with its own error.
	if !c.HasAPIToken() {
		return
	}
	res, err := c.Do(ctx, "GET", "/sdk/team", nil)
	if err != nil {
		// A VALID TOKEN THAT IS NOT AN ACCOUNT ADMINISTRATOR. `GET /sdk/team` is one of the
		// service's administrator-only routes, and it answers any other caller with 403 "This
		// operation requires administrator access." That proves the token and the workspace are
		// fine, so there is nothing to warn about: a workspace-scoped or read-only token reaches
		// every resource route. The check simply cannot run for such a token.
		if requiresAdministrator(res) {
			return
		}
		if isAuthDenial(res, err) {
			// A WARNING, NOT AN ERROR, and the distinction was found by running the README's own
			// quickstart. An error here makes the provider refuse to do anything at configure
			// time — which breaks three things that legitimately need no valid credential:
			// `terraform validate`, a create-only `plan` (empty state issues no Read, so it never
			// calls the API at all), and any CI job that plans without production secrets.
			//
			// Downgrading costs nothing that matters. This check cannot authorize an operation,
			// only predict one: any request that really needs the token still fails with its own
			// error, and this warning is then sitting directly above it explaining why. Gating
			// the whole provider on a prediction is the wrong trade.
			// THREE causes, not two, and the third was added after it cost real debugging
			// time: a VALID token presented with a `workspace_id` it cannot reach answers
			// with this same bare `401`. Verified by probe — the same token against the same
			// gateway returns `400 Missing required header: x-workspace-id` when the header is
			// omitted (auth passed) and `401` when the header names a workspace it has no
			// access to. Listing it first because it is the one the reader can act on
			// immediately, and because the alternative is concluding the token is dead.
			diags.AddWarning("ACXD refused the API token",
				"`GET /sdk/team` was rejected, so any resource that reads or writes will fail. A "+
					"create-only plan may still succeed, because it makes no API call.\n\n"+
					"All three of these produce this identical `401`:\n\n"+
					"1. **The `workspace_id` is not one this token can reach.** The token is valid, "+
					"the workspace is not yours. Configured: "+workspaceDesc(c)+".\n"+
					"2. **The region does not match the token.** A token belongs to exactly one Amazon "+
					"Connect instance in one region; presenting it to another region's gateway returns "+
					"this same `401`. Configured: "+
					regionOrEndpointDesc(configuredRegion, c)+".\n"+
					"3. **The token is not valid** — an `acxd_live_…` key, not a browser JWT, and not "+
					"revoked.\n\n"+
					"To tell them apart: reissue the request with no `x-workspace-id` header at all. A "+
					"`400 Missing required header` means the token and region are fine and the workspace "+
					"is the problem; a `401` means they are not.\n\n"+
					"Underlying error: "+err.Error())
			return
		}
		diags.AddWarning("Could not verify the ACXD connection",
			"`GET /sdk/team` did not answer, so the provider could not confirm which Amazon Connect "+
				"instance this token belongs to. Continuing, because a transient fault here should not "+
				"block an apply that would otherwise succeed — but if resources fail next, start "+
				"here.\n\nUnderlying error: "+err.Error())
		return
	}
	if res == nil || configuredRegion == "" {
		return // nothing to compare against: an endpoint override names no region
	}
	arn, _ := res.Body["teamId"].(string)
	if r := regionFromARN(arn); r != "" && r != configuredRegion {
		diags.AddWarning("Configured region does not match the token's Connect instance",
			fmt.Sprintf("`region` is %q but the token resolves to an instance in %q (%s).\n\n"+
				"Requests are going to the %s gateway. This is only reachable by overriding `endpoint`, "+
				"and it means the provider is writing somewhere other than the region this "+
				"configuration names.", configuredRegion, r, arn, configuredRegion))
	}
}

// requiresAdministrator reports the service's answer to a valid caller on an administrator-only
// route, which is a 403 that names administrator access.
func requiresAdministrator(res *client.Response) bool {
	return res != nil && res.Status == 403 &&
		strings.Contains(strings.ToLower(string(res.Raw)), "requires administrator access")
}

// regionFromARN pulls the region out of an ARN's fourth colon-separated field, or "" if it is not
// shaped like one. Used only for a diagnostic, so an unparseable value is silence rather than noise.
func regionFromARN(arn string) string {
	parts := strings.Split(arn, ":")
	if len(parts) < 4 || parts[0] != "arn" {
		return ""
	}
	return parts[3]
}

// regionOrEndpointDesc names whichever of the two actually decided the target, for a diagnostic that
// has to be actionable without the reader knowing which one they set.
func regionOrEndpointDesc(region string, c *client.Client) string {
	if region == "" {
		return "an explicit `endpoint` (no `region` set)"
	}
	return "region " + region
}

// workspaceDesc names the workspace the failing request carried, for the diagnostic above.
// Quoted rather than interpolated bare so a stray space or newline in the configured value is
// visible — that is itself a cause of the 401 this explains.
func workspaceDesc(c *client.Client) string {
	if w := c.WorkspaceID(); w != "" {
		return strconv.Quote(w)
	}
	return "none (so this is not the cause here)"
}

func (p *acxdProvider) Resources(_ context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		// Live-verified (built the example-insurance application with these):
		NewDataRequestResource,
		NewFlowResource,
		NewApplicationResource,
		NewBuildResource,
		NewDeploymentResource,
		NewSlotTypeResource,
		NewKnowledgeBaseResource,
		NewKBArticleResource,
		// Hand-typed from the Smithy model rather than from observed traffic, so their request
		// bodies are the provider's most speculative part. The coverage that settles them is
		// the acceptance suite: resource_typed_acc_test.go (analytics_tag, modality, guardrail,
		// secret, context_variable) and resource_phase1_acc_test.go (scenario, kb_document).
		// Those tests need TF_ACC plus live credentials, so a green `go test ./...` says
		// nothing about any of these bodies.
		NewGuardrailResource,
		NewModalityResource,
		NewContextVariableResource,
		NewAnalyticsTagResource,
		NewSecretResource,
		NewKBDocumentResource,
		NewWorkspaceResource,
		NewKBPublicationResource,
		NewLiveSyncScriptResource,
		NewLiveSyncScriptBuildResource,
		NewLiveSyncScriptDeploymentResource,
		NewRoleResource,
		NewProgrammaticUserResource,
		NewTranslationResource,
		NewWorkspaceLanguagesResource,
	}
}

func (p *acxdProvider) DataSources(_ context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		NewFlowDataSource,
		NewApplicationDataSource,
		NewApplicationsDataSource,
		NewBuildDiffDataSource,
		NewApplicationPreflightDataSource,
		NewLiveSyncScriptDataSource,
		NewLiveSyncScriptsDataSource,
		NewWorkspacesDataSource,
		NewTeamDataSource,
		NewKnowledgeBaseDataSource,
		NewDataRequestDataSource,
		NewSlotTypeDataSource,
		NewRolePermissionsDataSource,
		NewGuardrailDataSource,
		NewRoleDataSource,
		NewSecretDataSource,
		NewContextVariableDataSource,
		NewAnalyticsTagDataSource,
		NewModalityDataSource,
		NewProgrammaticUserDataSource,
		NewWorkspaceDataSource,
		NewTranslationDataSource,
		NewWorkspaceLanguagesDataSource,
	}
}

// ---------------------------------------------------------------------------
// Validators
// ---------------------------------------------------------------------------

// regionFault describes why v is not a usable region, or "" when it is. Shared by the plan-time
// validator and Configure so both report the same thing.
//
// SHAPE ONLY, NEVER AN ALLOWLIST. Checking against a list of regions ACXD is known to serve would be
// wrong the day it launches in one more, and this provider has twice shipped a moving fact baked into
// code (a deleted `region` enum, a stale workspace count). The service is the authority on where it
// exists; this catches the typo that would otherwise become a DNS failure.
func regionFault(v string) string {
	if v == "" {
		return "`region` is set to an empty string, which does not mean unset: omit the attribute " +
			"(or set it to null) and set ACXD_REGION, or name the region of your Amazon Connect " +
			"instance, e.g. ca-central-1."
	}
	if err := client.ValidateRegion(v); err != nil {
		return fmt.Sprintf("%s. This is the region your Amazon Connect instance is in; the gateway "+
			"resolves to https://api.acxd.connect.<region>.amazonaws.com. To reach a private stage "+
			"instead, set `endpoint` (or ACXD_SDK_URL).", err)
	}
	return ""
}

// regionName is regionFault as a plan-time attribute validator, so a bad region is reported with the
// offending line quoted rather than as a provider-block-level error from Configure.
type regionName struct{}

func (regionName) Description(_ context.Context) string {
	return "value must be an AWS region name, e.g. ca-central-1"
}

func (r regionName) MarkdownDescription(ctx context.Context) string { return r.Description(ctx) }

func (regionName) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	v, ok := configuredString(req.ConfigValue)
	if !ok {
		return
	}
	if detail := regionFault(v); detail != "" {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid region", detail)
	}
}

// endpointURL rejects an `endpoint` that is not an absolute http/https URL, at PLAN time,
// where the diagnostic can name the attribute and quote the offending line. Configure alone
// is a poor place for this: from there the same mistake is either a bare `unsupported
// protocol scheme ""` at the first request, or — for an empty value — no error at all,
// because an empty endpoint reads as "no endpoint" and falls back to the default stage.
//
// The rule itself lives in the client package, since ACXD_SDK_URL bypasses the schema
// entirely and client.New has to apply exactly the same one.
type endpointURL struct{}

func (endpointURL) Description(_ context.Context) string {
	return "value must be an absolute http or https URL, including the host and the stage path"
}

func (e endpointURL) MarkdownDescription(ctx context.Context) string { return e.Description(ctx) }

func (endpointURL) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	// Unknown is not judgeable during plan (the value may come from another resource) and
	// null is legitimate — it means "fall back to ACXD_SDK_URL, then `stage`". An empty string
	// is neither, and it is the case this validator exists for.
	v, ok := configuredString(req.ConfigValue)
	if !ok {
		return
	}
	if err := client.ValidateEndpoint(v); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid SDK endpoint", err.Error())
	}
}
