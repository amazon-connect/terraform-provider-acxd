// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// OAuth data requests (SDK v0.8.0).
//
// An `oauth` data request holds OAuth 2.0 client-credentials settings and is never called as a
// webhook itself. An `external` or `mcp` data request names it in `oauthDataRequestId`, and at
// conversation time the service fetches an access token with those settings and sends it as that
// request's `Authorization: Bearer` header.
//
// The service checks little on write (live-verified 2026-12-18). It rejects a missing
// tokenEndpointUrl, clientAuthMethod or clientSecret, an unknown grantType or clientAuthMethod, and an
// oauthDataRequestId outside ^[A-Za-z0-9]+$. It ACCEPTS, and stores as written:
//
//   - a plaintext clientSecret, which it then returns on every GET and LIST;
//   - an `http://` token endpoint, which the Amazon Connect documentation says must be HTTPS;
//   - an oauthDataRequestId naming a data request that does not exist, and one set on an `oauth`
//     request itself;
//   - an `oauth` block on an `external` request;
//   - `implementation = "oauth"` with no `oauth` block, rejected only with the unrelated message
//     "webhook.code is required."
//
// The rules in oauthFindings move those cases to plan time. The fatal ones are a plaintext secret,
// which would be readable by anyone who can read the data request and fails at conversation time
// anyway; a non-HTTPS token endpoint, which the documentation forbids; and a missing `oauth` block,
// which the service rejects.

// oauthSecretRefRe is the form the service resolves a client secret from: a reference to an ACXD
// secret, `{name:NLX.Secret}`, with surrounding whitespace allowed. Anything else fails the token
// fetch at conversation time.
var oauthSecretRefRe = regexp.MustCompile(`^\s*\{[A-Za-z0-9\-_. ]+:NLX\.Secret\}\s*$`)

// oauthDataRequestIDRe is the model's DataRequestId pattern, which the service enforces on
// oauthDataRequestId.
var oauthDataRequestIDRe = regexp.MustCompile(`^[A-Za-z0-9]{3,100}$`)

func webhookOAuthSchemaAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional: true,
		MarkdownDescription: "OAuth 2.0 client-credentials settings, for `implementation = \"oauth\"`. An `oauth` data request " +
			"is not called itself: other data requests name it in `oauth_data_request_id`, and the service fetches an access " +
			"token with these settings and sends it as their `Authorization: Bearer` header.",
		Attributes: map[string]schema.Attribute{
			"grant_type": schema.StringAttribute{
				Optional:   true,
				Validators: []validator.String{stringOneOf(webhookOAuthGrantTypes...)},
				MarkdownDescription: "OAuth 2.0 grant type. Only `client_credentials` is supported, and the service uses it " +
					"when this is unset.",
			},
			"token_endpoint_url": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "Token endpoint of the authorization server. Must be an `https://` URL, up to 2048 " +
					"characters. Unlike `url`, the service does not check that the host resolves when the data request is written.",
			},
			"client_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Client identifier issued by the authorization server, up to 2048 characters.",
			},
			"client_secret": schema.StringAttribute{
				Required:  true,
				Sensitive: true,
				MarkdownDescription: "A **reference** to the client secret, written `{<name>:NLX.Secret}` where `<name>` is an " +
					"`acxd_secret`, for example `\"{${acxd_secret.oauth.name}:NLX.Secret}\"`. Never the secret itself: the service " +
					"stores this value as written and returns it to anyone who can read the data request, and at conversation " +
					"time it fails a value that is not a reference. The provider refuses one at plan time.",
			},
			"scopes": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Space-separated scopes to request, up to 2048 characters. Unset requests no scopes.",
			},
			"client_auth_method": schema.StringAttribute{
				Required:   true,
				Validators: []validator.String{stringOneOf(webhookOAuthClientAuthMethods...)},
				MarkdownDescription: "How the client credentials are sent to the token endpoint: `client_secret_basic` (an HTTP " +
					"Basic `Authorization` header) or `client_secret_post` (form fields in the request body).",
			},
		},
	}
}

func webhookOAuthLinkSchemaAttribute() schema.StringAttribute {
	return schema.StringAttribute{
		Optional: true,
		MarkdownDescription: "The `data_request_id` of an `oauth` data request. The service then sends that request's " +
			"access token as this request's `Authorization: Bearer` header, in place of any `Authorization` header set here. " +
			"Set it on an `external` data request (or an `mcp` one, through `webhook_json`), not on an `oauth` one. The " +
			"service does not check the reference when the data request is written, and a request naming a missing or " +
			"non-`oauth` data request fails at conversation time, so refer to the resource " +
			"(`acxd_data_request.<name>.data_request_id`) rather than writing the id.",
	}
}

// toAPI serializes the block into WebhookOAuthConfig, omitting unset fields under the same contract as
// webhookModel.toAPI. An unset grant_type is omitted rather than defaulted: the service fills in
// `client_credentials` itself, and omitting it keeps the typed and JSON front doors byte-identical.
func (o *webhookOAuthModel) toAPI() map[string]any {
	out := map[string]any{}
	for key, v := range map[string]types.String{
		"grantType":        o.GrantType,
		"tokenEndpointUrl": o.TokenEndpointURL,
		"clientId":         o.ClientID,
		"clientSecret":     o.ClientSecret,
		"scopes":           o.Scopes,
		"clientAuthMethod": o.ClientAuthMethod,
	} {
		if s, ok := knownString(v); ok {
			out[key] = s
		}
	}
	return out
}

// webhookOAuthFromAPI is toAPI's inverse, used only on import.
func webhookOAuthFromAPI(v any) *webhookOAuthModel {
	m, ok := v.(map[string]any)
	if !ok || len(m) == 0 {
		return nil
	}
	return &webhookOAuthModel{
		GrantType:        dsString(m, "grantType"),
		TokenEndpointURL: dsString(m, "tokenEndpointUrl"),
		ClientID:         dsString(m, "clientId"),
		ClientSecret:     dsString(m, "clientSecret"),
		Scopes:           dsString(m, "scopes"),
		ClientAuthMethod: dsString(m, "clientAuthMethod"),
	}
}

// oauthView is the part of a webhook the OAuth rules read, from either front door, so the typed block
// and `webhook_json` are held to one rule set. Like flowModuleView it records only KNOWN values: an
// unknown one cannot trip a rule.
type oauthView struct {
	names          oauthNames
	implementation string
	hasBlock       bool
	tokenURL       string
	hasTokenURL    bool
	// secretOK is meaningful only when hasSecret. The secret's value itself is never kept, so no
	// diagnostic can print it.
	hasSecret, secretOK bool
	link                string
	hasLink             bool
	// authHeader is set when the webhook sets an Authorization header of its own.
	authHeader bool
}

type oauthNames struct {
	implementation, block, tokenURL, secret, link string
}

// Attribute names for diagnostics, not credentials: gosec's G101 matches "secret" and "token" in them.
var (
	// #nosec G101 -- attribute names, not credentials.
	typedOAuthNames = oauthNames{
		implementation: "webhook.implementation", block: "webhook.oauth",
		tokenURL: "webhook.oauth.token_endpoint_url", secret: "webhook.oauth.client_secret",
		link: "webhook.oauth_data_request_id",
	}
	// #nosec G101 -- attribute names, not credentials.
	jsonOAuthNames = oauthNames{
		implementation: "webhook_json.implementation", block: "webhook_json.oauth",
		tokenURL: "webhook_json.oauth.tokenEndpointUrl", secret: "webhook_json.oauth.clientSecret",
		link: "webhook_json.oauthDataRequestId",
	}
)

func (w *webhookModel) oauthView() oauthView {
	v := oauthView{names: typedOAuthNames}
	v.implementation, _ = knownString(w.Implementation)
	if o := w.OAuth; o != nil {
		v.hasBlock = true
		v.tokenURL, v.hasTokenURL = knownString(o.TokenEndpointURL)
		if s, ok := knownString(o.ClientSecret); ok {
			v.hasSecret, v.secretOK = true, oauthSecretRefRe.MatchString(s)
		}
	}
	v.link, v.hasLink = knownString(w.OAuthDataRequestID)
	isAuth := func(h webhookHeaderModel) bool {
		k, ok := knownString(h.Key)
		return ok && strings.EqualFold(k, "authorization")
	}
	v.authHeader = slices.ContainsFunc(w.Headers, isAuth)
	for _, env := range w.Environments {
		v.authHeader = v.authHeader || slices.ContainsFunc(env.Headers, isAuth)
	}
	return v
}

func oauthViewFromJSON(wh map[string]any) oauthView {
	v := oauthView{names: jsonOAuthNames}
	v.implementation, _ = wh["implementation"].(string)
	if o, ok := wh["oauth"].(map[string]any); ok {
		v.hasBlock = true
		if s, ok := o["tokenEndpointUrl"].(string); ok && s != "" {
			v.tokenURL, v.hasTokenURL = s, true
		}
		if s, ok := o["clientSecret"].(string); ok && s != "" {
			v.hasSecret, v.secretOK = true, oauthSecretRefRe.MatchString(s)
		}
	}
	if s, ok := wh["oauthDataRequestId"].(string); ok && s != "" {
		v.link, v.hasLink = s, true
	}
	hasAuth := func(raw any) bool {
		hs, _ := raw.([]any)
		return slices.ContainsFunc(hs, func(h any) bool {
			m, _ := h.(map[string]any)
			k, _ := m["key"].(string)
			return strings.EqualFold(k, "authorization")
		})
	}
	v.authHeader = hasAuth(wh["headers"])
	if envs, ok := wh["environments"].(map[string]any); ok {
		for _, e := range envs {
			if m, ok := e.(map[string]any); ok {
				v.authHeader = v.authHeader || hasAuth(m["headers"])
			}
		}
	}
	return v
}

// oauthFindings checks a webhook's OAuth configuration at plan time. See the file header for which
// rules are fatal and why.
func oauthFindings(v oauthView) []flowFinding {
	n := v.names
	var out []flowFinding
	switch {
	case v.implementation == "oauth" && !v.hasBlock:
		out = append(out, flowFinding{
			fatal:   true,
			summary: "OAuth webhook has no OAuth settings",
			detail: fmt.Sprintf("%s is `oauth`, but `%s` is not set. Add it with the token endpoint, client id, client "+
				"secret reference and client auth method. The service rejects the data request without it, with the "+
				"unrelated message \"webhook.code is required.\"", n.implementation, n.block),
		})
	case v.hasBlock && v.implementation != "" && v.implementation != "oauth":
		out = append(out, flowFinding{
			summary: "OAuth settings on a webhook that is not an OAuth one",
			detail: fmt.Sprintf("`%s` is set, but %s is %q. The service stores it, but it is only used by "+
				"`implementation = \"oauth\"`. To send an OAuth token with this request, create an `oauth` data request "+
				"and set `%s` to its id instead.", n.block, n.implementation, v.implementation, n.link),
		})
	}
	if v.hasSecret && !v.secretOK {
		// Deliberately does not print the value: it may well be the secret itself.
		out = append(out, flowFinding{
			fatal:   true,
			summary: "OAuth client secret is not a secret reference",
			detail: fmt.Sprintf("%s must be a reference to an ACXD secret, written `{<name>:NLX.Secret}`, for example "+
				"`\"{${acxd_secret.oauth.name}:NLX.Secret}\"`, not the secret itself. The service stores the value as "+
				"written and returns it to anyone who can read the data request, and at conversation time it fails any "+
				"value that is not a reference. Store the secret in an `acxd_secret` and refer to it.", n.secret),
		})
	}
	if v.hasTokenURL && !strings.HasPrefix(strings.ToLower(v.tokenURL), "https://") {
		out = append(out, flowFinding{
			fatal:   true,
			summary: "OAuth token endpoint is not HTTPS",
			detail: fmt.Sprintf("%s must be an `https://` URL: the client secret is sent to it. The service accepts "+
				"other URLs when the data request is written, but the Amazon Connect documentation requires HTTPS.", n.tokenURL),
		})
	}
	if v.hasLink {
		if !oauthDataRequestIDRe.MatchString(v.link) {
			out = append(out, flowFinding{
				fatal:   true,
				summary: "OAuth data request id is not valid",
				detail: fmt.Sprintf("%s is %q, but a data request id is 3 to 100 letters and digits. The service "+
					"rejects the data request otherwise.", n.link, v.link),
			})
		}
		if v.implementation != "" && v.implementation != "external" && v.implementation != "mcp" {
			out = append(out, flowFinding{
				summary: "OAuth link on a data request that does not use it",
				detail: fmt.Sprintf("%s is set, but %s is %q. The service attaches an OAuth token only to `external` "+
					"and `mcp` data requests, so this has no effect.", n.link, n.implementation, v.implementation),
			})
		}
		if v.authHeader {
			out = append(out, flowFinding{
				summary: "Authorization header is replaced by the OAuth token",
				detail: fmt.Sprintf("%s is set, so the service sends the linked OAuth data request's access token as "+
					"the `Authorization` header and drops the `Authorization` header configured here. Remove it.", n.link),
			})
		}
	}
	return out
}
