// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"net/http"
	"net/url"
	"strings"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Shared plumbing for the typed resources that replaced the generic fields_json
// passthrough.
//
// The validators are hand-rolled for the same reason as stringOneOf: the declarative ones
// live in terraform-plugin-framework-validators, which this provider deliberately does not
// depend on (deps are pinned to a known-compatible framework/testing/plugin-go set).

// stringMaxLenValidator enforces a Smithy @length(max:) constraint at PLAN time, so an
// over-long value is a config error rather than a mid-apply 400 from the service.
type stringMaxLenValidator struct{ max int }

func stringMaxLen(n int) stringMaxLenValidator { return stringMaxLenValidator{max: n} }

func (v stringMaxLenValidator) Description(_ context.Context) string {
	return fmt.Sprintf("value must be at most %d characters", v.max)
}

func (v stringMaxLenValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v stringMaxLenValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	// Null = unset (Optional); unknown = not resolvable yet (comes from another resource).
	// Judging either would make legitimate configs unplannable.
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if n := len(req.ConfigValue.ValueString()); n > v.max {
		resp.Diagnostics.AddAttributeError(req.Path, "Value too long",
			fmt.Sprintf("must be at most %d characters, got %d.", v.max, n))
	}
}

// --- degraded reads ---------------------------------------------------------------------
//
// A read here can fail three ways that need three different answers, and the diagnostics
// used to make them indistinguishable: a route that does not exist (fall back to LIST), a
// gateway blip (preserve state and say so), and a rejected credential (fail, because "I
// could not read anything" is not "nothing changed"). The helpers below carry the status
// and the body far enough that an operator can tell which one happened without re-running
// the whole plan under TF_LOG=DEBUG.

// unmatchedRouteMarker is API Gateway's reply body for a route that does not exist. It is a
// 403 that talks about authentication, which is exactly why the classifier below cannot work
// by elimination: for analytics-tags and context-variables this string IS the normal answer
// from GET-by-id, and the LIST fallback sitting behind it is the only read path they have.
const unmatchedRouteMarker = "missing authentication token"

// authDenialMarkers are lower-cased response substrings that name the CALLER'S CREDENTIAL,
// so matching one identifies an auth failure positively rather than by elimination.
//
// The list is short on purpose, and three tempting entries are deliberately absent:
//
// - "missing authentication token" — the unmatched-route reply above, i.e. the opposite.
// - a bare "Forbidden" — one word that names nothing, and nothing in this tree establishes
// what produces it, so it cannot be a positive signal.
// - "AccessDeniedException" — a credential allowed to LIST but not to GET-by-id would then
// hard-fail the only read path some domains have, which is the failure this classifier
// exists to avoid.
//
// NOT VERIFIED: none of these strings has been observed coming back from the ACXD gateway. No
// session has deliberately spoiled a working credential to see what the reply looks like, so the
// list is assembled from AWS wordings elsewhere rather than from this gateway, and the two
// api-key entries are the shakiest — API Gateway rejects a bad usage-plan key with a bare
// `{"message":"Forbidden"}`, which lines above deliberately exclude because one word names
// nothing. A body matching none of these costs nothing: the read then degrades exactly as it did
// before this classifier existed.
var authDenialMarkers = []string{
	"security token included in the request is invalid",
	"security token included in the request is expired",
	"expiredtokenexception",
	"invalidsignatureexception",
	"incompletesignature",
	"signature we calculated does not match",
	"invalid api key",
	"api key is invalid",
	"unauthorizedexception",
}

// isAuthDenial reports whether a failed SDK call was POSITIVELY a rejected credential.
//
// Positive signals only. 401 is taken at face value: nothing in this API is known to answer
// 401 for anything else, and until this classifier existed the provider neither produced nor
// matched a 401 anywhere. A 403 counts only when the body names the credential, because 403
// is also what an unmatched route returns and several domains are read exclusively through
// that branch; every other 403 keeps the LIST fallback.
//
// NOT VERIFIED: whether the ACXD gateway answers 401 or 403 for a REJECTED api token has never
// been measured. Sessions have had working credentials — a JWT sent where a minted
// `acxd_live_` token belongs does draw a 401, measured — but nobody has invalidated a
// good token to observe the reply, so the 401 rule is an inference. It is therefore written to
// be correct under either answer: if the gateway says 401 the read fails loudly, and if it says
// 403 with an unrecognized body the read degrades exactly as it did before — state preserved,
// plus a warning that now quotes the status and the body so the operator can see it was an auth
// problem.
func isAuthDenial(res *client.Response, err error) bool {
	if res == nil {
		return false // no HTTP response at all: a transport failure, not a verdict on the caller
	}
	if res.Status == http.StatusUnauthorized {
		return true
	}
	if res.Status != http.StatusForbidden {
		return false
	}
	// Raw, not Body: the client decodes the body best-effort, so a gateway or WAF reply that
	// is not JSON leaves Body nil while Raw still holds the text.
	hay := strings.ToLower(string(res.Raw))
	if err != nil {
		hay += "\n" + strings.ToLower(err.Error())
	}
	if strings.Contains(hay, unmatchedRouteMarker) {
		return false
	}
	for _, marker := range authDenialMarkers {
		if strings.Contains(hay, marker) {
			return true
		}
	}
	return false
}

// listResult is the outcome of a LIST-and-filter read: the tri-state, the matched item, and
// — the part that used to be discarded — the failure itself.
//
// Keeping the response and the error is what makes a degraded read diagnosable. The
// two-value form threw both away, so "Could not verify X" read identically whether the token
// had expired, the route did not exist, or the gateway had 500ed.
type listResult struct {
	found existence
	item  map[string]any

	// res and err describe the failure and are set only when found == existsUnknown.
	// res is nil when the request never produced an HTTP response at all.
	res *client.Response
	err error
}

// authDenied reports whether the LIST failed because the credential was rejected, in which
// case the caller must fail rather than preserve state and warn.
func (l listResult) authDenied() bool { return isAuthDenial(l.res, l.err) }

// why renders the failure for a diagnostic. The client already formats
// "GET <path> → <status>: <first 400 bytes of the body>" into its error, which is exactly
// what a reader needs; every existsUnknown path sets err, so the fallback text is
// defensive only.
func (l listResult) why() string {
	if l.err != nil {
		return l.err.Error()
	}
	return "no error was reported"
}

// listFindErr locates an item in a collection listing and RETURNS IT — the read path for
// domains that have no GET-by-id route at all.
//
// Returning the item, not just a bool, is the point. Several ACXD domains answer
// `GET /sdk/<collection>/{id}` with 403 "Missing Authentication Token" (API Gateway's reply
// for an unmatched route) while LIST happily returns the full object — analytics-tags is
// one, verified. An earlier version of this helper returned only a boolean,
// so a degraded read confirmed existence but hydrated nothing, and `terraform import` came
// back missing every attribute. Callers should hydrate from the returned body.
//
// existsUnknown means the LIST call itself failed: PRESERVE STATE. Never infer deletion
// from a failed check — doing so once made Terraform plan a re-create of three live context
// attributes whose writes were also failing. The accompanying error says WHY it failed, so
// the caller can separate a rejected credential from an outage.
// IT FOLLOWS nextToken, and it has to. Measured against the service: LIST is paginated
// — `GET /sdk/flows?maxResults=1` answers `{items:[…1…], nextToken:"…"}` — so a single-page read
// reports any record past the first page as ABSENT. That is the worst possible wrong answer here,
// because for the two domains with no GET-by-id route (context-variables and analytics-tags,
// both verified 403 on `GET …/{name}` the same day) this fallback is the ONLY read path: a false
// "absent" makes Terraform plan a create for a record that already exists, and the create then
// fails on a conflict. This workspace has held 200+ records at once, so it is not hypothetical.
// dsListAll already paged for the data sources and the destroy checks; this is the resource read
// path catching up.
func listFindErr(ctx context.Context, c *client.Client, collection, field, want string) listResult {
	next := ""
	// Same hard page cap and same reasoning as dsListAll: a server echoing one nextToken back
	// would spin forever, and truncating would manufacture the false "absent" above.
	for page := 0; page < 50; page++ {
		p := collection
		if next != "" {
			p += "?nextToken=" + url.QueryEscape(next)
		}
		res, err := c.Do(ctx, "GET", p, nil)
		if err != nil {
			return listResult{found: existsUnknown, res: res, err: err}
		}
		if res == nil {
			return listResult{found: existsUnknown,
				err: fmt.Errorf("GET %s returned neither a response nor an error", p)}
		}
		items, ok := res.Body["items"].([]any)
		if !ok {
			// An unexpected shape is inconclusive, not "absent" — and the status belongs in
			// the message because this branch is only reachable on a SUCCESS status (>=400
			// returns an error above), so the useful question is which success it was: a 204,
			// or a 200 whose body was not JSON at all and so left Body nil.
			return listResult{found: existsUnknown, res: res,
				err: fmt.Errorf("GET %s → %d: response carried no \"items\" array", p, res.Status)}
		}
		for _, it := range items {
			if m, ok := it.(map[string]any); ok {
				if v, _ := m[field].(string); v == want {
					return listResult{found: existsYes, item: m}
				}
			}
		}
		tok, _ := res.Body["nextToken"].(string)
		if tok == "" {
			// The ONLY way to conclude absence: a page that says there is no more data. Every
			// other exit below is existsUnknown, because "I stopped looking" is not "it is not
			// there" — and absence is the answer that makes Terraform plan a create.
			return listResult{found: existsNo}
		}
		if tok == next {
			return listResult{found: existsUnknown, res: res, err: fmt.Errorf(
				"GET %s returned the same nextToken twice, so the listing cannot be walked to the end",
				collection)}
		}
		next = tok
	}
	return listResult{found: existsUnknown,
		err: fmt.Errorf("GET %s did not terminate after 50 pages (nextToken loop?)", collection)}
}

// degradedReadWarning records that a read could not reach a verdict, quoting BOTH failures.
//
// The quoting is the point. "Could not verify X" on its own cannot be acted on: an expired
// token, a route that does not exist and a 502 all produce it, and they need three different
// responses from whoever reads the output. The client already formats the status and the
// first 400 bytes of the body into its error, so passing the error through is enough.
//
// getErr is nil only where the reader never ISSUES a GET-by-id at all, which today means
// knowledge-base documents alone. Analytics tags and context variables also have no GET-by-id
// ROUTE — it answers 403 — but they still attempt it and so still pass that 403 in as getErr,
// and their warnings do carry the "GET-by-id:" line.
func degradedReadWarning(diags *diag.Diagnostics, what string, getErr error, lr listResult) {
	detail := "The recorded state was KEPT rather than assuming the resource was deleted: a check " +
		"that failed says nothing about whether the resource exists. Re-run once the API is healthy.\n\n"
	if getErr != nil {
		detail += "GET-by-id: " + getErr.Error() + "\n"
	}
	diags.AddWarning("Could not verify "+what, detail+"LIST: "+lr.why())
}

// authDenialError fails a read whose credential was rejected, instead of degrading to a
// warning the way an unreadable route does.
//
// Why an error: a warning leaves `terraform plan` reporting "No changes" for a resource it
// never actually read. Scope, honestly — that only holds for a config built ENTIRELY out of
// the types that fall back to LIST. Every other resource's Read already fails on any
// non-404 error, 403 included (flow, slot_type, build, deployment), and every runnable
// example config under examples/ contains a flow. The realistic victim is a `terraform plan
// -refresh-only` drift check over a workspace-settings module (application +
// context_attribute + secret + analytics_tag): N warnings, then "No changes", with the
// refresh having silently no-opped.
// teamLevelDenial reports whether a 401 reading an account-level object (a role) is the service
// refusing a VALID token that lacks account rights, rather than a bad credential.
//
// Roles live at the account, not in a workspace, and the service answers a token that holds only a
// workspace role with a bare `401 Unauthorized` when it reads one (measured 2026-12-18 with a
// least-privilege plan token: every workspace object refreshed, the role alone answered 401). That
// 401 is byte-identical to a revoked token, so it cannot be judged on its own. One probe settles it:
// `GET /sdk/team`, with the same client and headers, answers a valid non-administrator caller with
// the administrator-only 403 (see requiresAdministrator) and an administrator with 200, while a bad
// token, region or workspace gets the same 401 again. Only the first two make this a denial of the
// object rather than of the credential.
func teamLevelDenial(ctx context.Context, c *client.Client, res *client.Response) bool {
	if res == nil || res.Status != http.StatusUnauthorized {
		return false
	}
	probe, err := c.Do(ctx, "GET", "/sdk/team", nil)
	if err == nil {
		return true
	}
	return requiresAdministrator(probe)
}

// teamLevelDenialWarning is the diagnostic for a read teamLevelDenial classified: state is kept,
// because the read is no evidence either way, and the reader is told what the token cannot see.
func teamLevelDenialWarning(diags *diag.Diagnostics, what string, err error) {
	detail := "The service answered `401` reading this " + what + ", but `GET /sdk/team` shows the token, " +
		"region and workspace are valid. Roles are account-level, and the service refuses them to a token " +
		"that holds only a workspace role, such as a least-privilege plan token.\n\n" +
		"State is left as-is, so this plan cannot detect drift on it. Run a plan with an administrator token " +
		"to check it."
	if err != nil {
		detail += "\n\nResponse: " + err.Error()
	}
	diags.AddWarning("Could not read "+what+" with this token", detail)
}

func authDenialError(diags *diag.Diagnostics, what string, err error) {
	detail := "The service refused the request as unauthenticated or unauthorized, so this read is " +
		"no evidence about the resource and is not reported as drift.\n\n" +
		"Check, in this order:\n\n" +
		"1. **Does `endpoint` name the same region as the token's Connect instance?** A token is " +
		"REGIONAL — it resolves to exactly one team, and a team is one Amazon Connect instance. " +
		"Presenting a valid token to another region's gateway returns this same `401`, " +
		"indistinguishable from a bad token (verified: a ca-central-1 token gets 401 from both " +
		"us-east-1 and us-west-2). `data.acxd_team` reports the instance ARN a token belongs to, and " +
		"the region is the fourth field of that ARN.\n" +
		"2. `api_token` (env ACXD_SDK_API_TOKEN) — is it a minted `acxd_live_…` key rather than a " +
		"browser JWT, and has it been revoked?\n" +
		"3. `workspace_id` (env ACXD_WORKSPACE_ID, or the resource's own) — does the token's team own " +
		"that workspace?"
	if err != nil {
		detail += "\n\nResponse: " + err.Error()
	}
	diags.AddError("ACXD API rejected the credential reading "+what, detail)
}

// tfStrings converts a Terraform string list to a plain []any for a request body,
// returning nil when nothing is set so the caller can omit the key entirely (sending an
// empty array would overwrite a server-side default).
func tfStrings(in []types.String) []any {
	if len(in) == 0 {
		return nil
	}
	out := make([]any, 0, len(in))
	for _, s := range in {
		out = append(out, s.ValueString())
	}
	return out
}

// putIfSet writes a string attribute into a request body only when the caller set it, so an omitted
// Optional attribute stays absent rather than becoming an empty string. Several domains here treat
// "" and absent differently — `description` on a live sync script rejects a non-ASCII value but
// accepts absence — so the distinction is not cosmetic.
func putIfSet(out map[string]any, key string, v types.String) {
	if !v.IsNull() && !v.IsUnknown() && v.ValueString() != "" {
		out[key] = v.ValueString()
	}
}

// putBoolIfSet is putIfSet for a bool, where the empty-string test does not apply: false is a real
// value a caller may mean, so only null/unknown are omitted.
func putBoolIfSet(out map[string]any, key string, v types.Bool) {
	if !v.IsNull() && !v.IsUnknown() {
		out[key] = v.ValueBool()
	}
}

// listStrings pulls plain strings out of a types.List, skipping null and unknown. Used where an
// Optional+Computed list must be held as types.List (a Go slice cannot represent an unknown list) but
// a request body wants values.
func listStrings(l types.List) []any {
	if l.IsNull() || l.IsUnknown() {
		return nil
	}
	out := make([]any, 0, len(l.Elements()))
	for _, e := range l.Elements() {
		if s, ok := e.(types.String); ok && !s.IsNull() && !s.IsUnknown() {
			out = append(out, s.ValueString())
		}
	}
	return out
}

// stringListValue builds a known types.List of strings, empty rather than null for an empty input so a
// Computed list is always resolved after apply.
func stringListValue(in []string) types.List {
	elems := make([]attr.Value, 0, len(in))
	for _, s := range in {
		elems = append(elems, types.StringValue(s))
	}
	return types.ListValueMust(types.StringType, elems)
}

// resolveServerList settles an Optional+Computed list attribute after a write or a read.
//
// The three cases matter separately, and getting them wrong produces three different framework errors:
//
//	server returned a list -> use it. This is drift detection and import hydration.
//	server said nothing, prior is UNKNOWN -> an empty list. A Computed attribute left unknown after
//	                                        apply is rejected outright.
//	server said nothing, prior is known -> KEEP THE PRIOR. Overwriting a configured
//	                                      `language_codes = ["en-US"]` with an empty list because the
//	                                      create response omitted the field is "element 0 has
//	                                      vanished" — which is exactly how this helper came to exist.
func resolveServerList(prior types.List, v any) types.List {
	if raw, ok := v.([]any); ok && len(raw) > 0 {
		out := make([]string, 0, len(raw))
		for _, e := range raw {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return stringListValue(out)
	}
	if prior.IsUnknown() {
		return stringListValue(nil)
	}
	return prior
}
