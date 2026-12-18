// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// Contract tests for OAuth data requests (SDK v0.8.0): the typed `oauth` block and
// `oauth_data_request_id`, and the plan-time rules both front doors share. The wire shape is the SDK
// model's WebhookOAuthConfig, live-verified by TestAccDataRequest_oauth.

// oauthJSON is an OAuth webhook in the SDK's own spelling, the form a `webhook_json` config writes.
const oauthJSON = `{"implementation":"oauth","oauth":{"clientAuthMethod":"client_secret_basic",` +
	`"clientId":"zzprobe-client","clientSecret":"{zzprobeOauthSecret:NLX.Secret}",` +
	`"scopes":"read write","tokenEndpointUrl":"https://example.com/oauth/token"}}`

// oauthTyped is oauthJSON as the typed block.
func oauthTyped() *webhookModel {
	return &webhookModel{
		Implementation: types.StringValue("oauth"),
		OAuth: &webhookOAuthModel{
			GrantType:        types.StringNull(),
			TokenEndpointURL: types.StringValue("https://example.com/oauth/token"),
			ClientID:         types.StringValue("zzprobe-client"),
			ClientSecret:     types.StringValue("{zzprobeOauthSecret:NLX.Secret}"),
			Scopes:           types.StringValue("read write"),
			ClientAuthMethod: types.StringValue("client_secret_basic"),
		},
	}
}

// linkedExternalTyped is an external webhook that takes its token from an OAuth data request.
func linkedExternalTyped() *webhookModel {
	return &webhookModel{
		Implementation:     types.StringValue("external"),
		Method:             types.StringValue("GET"),
		URL:                types.StringValue("https://example.com/webhook/"),
		OAuthDataRequestID: types.StringValue("zzprobeOauthToken"),
	}
}

func oauthJSONView(t *testing.T, s string) oauthView {
	t.Helper()
	var wh map[string]any
	if err := json.Unmarshal([]byte(s), &wh); err != nil {
		t.Fatal(err)
	}
	return oauthViewFromJSON(wh)
}

// Moving a config from `webhook_json` to the typed block must be a no-op on the wire.
func TestOAuth_TypedAndJSONAreByteIdentical(t *testing.T) {
	fromJSON, err := buildWebhookBody(nil, types.StringValue(oauthJSON))
	if err != nil {
		t.Fatal(err)
	}
	fromTyped, err := buildWebhookBody(oauthTyped(), types.StringNull())
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(fromJSON)
	b, _ := json.Marshal(fromTyped)
	if string(a) != string(b) {
		t.Errorf("front doors differ:\n json:  %s\n typed: %s", a, b)
	}
}

// An unset grant_type is omitted, not defaulted: the service fills in client_credentials itself.
func TestOAuth_ToAPIOmitsUnsetFields(t *testing.T) {
	w := oauthTyped()
	w.OAuth.Scopes = types.StringNull()
	body, err := w.toAPI()
	if err != nil {
		t.Fatal(err)
	}
	o := body["oauth"].(map[string]any)
	for _, k := range []string{"grantType", "scopes"} {
		if _, ok := o[k]; ok {
			t.Errorf("unset %s was sent: %v", k, o)
		}
	}
	if _, ok := body["oauthDataRequestId"]; ok {
		t.Error("an unset oauth_data_request_id was sent")
	}
	link, _ := linkedExternalTyped().toAPI()
	if link["oauthDataRequestId"] != "zzprobeOauthToken" {
		t.Errorf("oauth_data_request_id must be sent as oauthDataRequestId, got %v", link)
	}
}

func TestOAuth_SchemaShape(t *testing.T) {
	wh := dataRequestWebhookAttr(t).(schema.SingleNestedAttribute)
	o, ok := wh.Attributes["oauth"].(schema.SingleNestedAttribute)
	if !ok {
		t.Fatalf("webhook.oauth must be a single nested attribute, got %T", wh.Attributes["oauth"])
	}
	if !o.IsOptional() {
		t.Error("webhook.oauth must be Optional, or every webhook would need one")
	}
	// Required where the service rejects a missing value; grant_type is Optional because the service
	// fills it in.
	for name, required := range map[string]bool{
		"grant_type": false, "token_endpoint_url": true, "client_id": true,
		"client_secret": true, "scopes": false, "client_auth_method": true,
	} {
		a, ok := o.Attributes[name]
		if !ok {
			t.Errorf("webhook.oauth.%s is missing", name)
			continue
		}
		if a.IsRequired() != required {
			t.Errorf("webhook.oauth.%s: Required = %v, want %v", name, a.IsRequired(), required)
		}
	}
	secret := o.Attributes["client_secret"].(schema.StringAttribute)
	if !secret.Sensitive {
		t.Error("client_secret must be Sensitive, as the model's WebhookOAuthClientSecret is")
	}
	// stringOneOf echoes the rejected value into its diagnostic, which must never happen to a secret.
	if len(secret.Validators) != 0 {
		t.Error("client_secret must carry no validator that echoes its value")
	}
	for _, name := range []string{"grant_type", "client_auth_method"} {
		if len(o.Attributes[name].(schema.StringAttribute).Validators) == 0 {
			t.Errorf("webhook.oauth.%s must validate its enum at plan time", name)
		}
	}
	if _, ok := wh.Attributes["oauth_data_request_id"].(schema.StringAttribute); !ok {
		t.Errorf("webhook.oauth_data_request_id must be a string, got %T", wh.Attributes["oauth_data_request_id"])
	}
}

func TestOAuthFindings_ValidConfigIsSilent(t *testing.T) {
	for name, v := range map[string]oauthView{
		"typed oauth":        oauthTyped().oauthView(),
		"json oauth":         oauthJSONView(t, oauthJSON),
		"typed linked":       linkedExternalTyped().oauthView(),
		"json linked mcp":    oauthJSONView(t, `{"implementation":"mcp","mcp":{"serverUrl":"https://m"},"oauthDataRequestId":"zzprobeOauthToken"}`),
		"external, no oauth": liveWebhookTyped().oauthView(),
		"whitespace around the reference": oauthJSONView(t,
			`{"implementation":"oauth","oauth":{"clientAuthMethod":"client_secret_post","clientId":"c","clientSecret":" {my_secret:NLX.Secret} ","tokenEndpointUrl":"HTTPS://example.com/t"}}`),
	} {
		if got := oauthFindings(v); len(got) != 0 {
			t.Errorf("%s: a valid webhook produced findings:\n%s", name, fmSummaries(got))
		}
	}
}

func TestOAuthFindings_Rules(t *testing.T) {
	const ok = `"clientAuthMethod":"client_secret_basic","clientId":"c","tokenEndpointUrl":"https://example.com/t"`
	cases := []struct {
		name, json string
		want       string // "E: <summary>" or "W: <summary>"
	}{
		{"oauth with no oauth block", `{"implementation":"oauth"}`,
			"E: OAuth webhook has no OAuth settings"},
		{"oauth block on an external webhook", `{"implementation":"external","url":"https://x","oauth":{` + ok + `,"clientSecret":"{s:NLX.Secret}"}}`,
			"W: OAuth settings on a webhook that is not an OAuth one"},
		{"plaintext client secret", `{"implementation":"oauth","oauth":{` + ok + `,"clientSecret":"hunter2-plaintext"}}`,
			"E: OAuth client secret is not a secret reference"},
		{"another placeholder type", `{"implementation":"oauth","oauth":{` + ok + `,"clientSecret":"{s:NLX.Context}"}}`,
			"E: OAuth client secret is not a secret reference"},
		{"the documentation's other syntax", `{"implementation":"oauth","oauth":{` + ok + `,"clientSecret":"{{secrets.s}}"}}`,
			"E: OAuth client secret is not a secret reference"},
		{"http token endpoint", `{"implementation":"oauth","oauth":{"clientAuthMethod":"client_secret_basic","clientId":"c","clientSecret":"{s:NLX.Secret}","tokenEndpointUrl":"http://example.com/t"}}`,
			"E: OAuth token endpoint is not HTTPS"},
		{"link id with a hyphen", `{"implementation":"external","url":"https://x","oauthDataRequestId":"not-valid"}`,
			"E: OAuth data request id is not valid"},
		{"link id too short", `{"implementation":"external","url":"https://x","oauthDataRequestId":"ab"}`,
			"E: OAuth data request id is not valid"},
		{"link on an oauth request", `{"implementation":"oauth","oauth":{` + ok + `,"clientSecret":"{s:NLX.Secret}"},"oauthDataRequestId":"other"}`,
			"W: OAuth link on a data request that does not use it"},
		{"Authorization header beside a link", `{"implementation":"external","url":"https://x","oauthDataRequestId":"tok",` +
			`"environments":{"production":{"url":"https://x","headers":[{"key":"authorization","value":"Bearer x"}]}}}`,
			"W: Authorization header is replaced by the OAuth token"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := fmSummaries(oauthFindings(oauthJSONView(t, c.json)))
			if !strings.Contains(got, c.want) {
				t.Errorf("want %q, got:\n%s", c.want, got)
			}
		})
	}
}

// A plaintext secret is the likeliest mistake, so the diagnostic must not print it.
func TestOAuthFindings_NeverPrintTheSecret(t *testing.T) {
	const secret = "hunter2-plaintext-oauth-secret"
	w := oauthTyped()
	w.OAuth.ClientSecret = types.StringValue(secret)
	got := oauthFindings(w.oauthView())
	if len(got) != 1 || !got[0].fatal {
		t.Fatalf("want one error, got:\n%s", fmSummaries(got))
	}
	if strings.Contains(got[0].summary+got[0].detail, secret) {
		t.Errorf("the diagnostic printed the secret: %s", got[0].detail)
	}
	if !strings.Contains(got[0].detail, "webhook.oauth.client_secret") {
		t.Errorf("the typed block's diagnostic must name `webhook.oauth.client_secret`, got: %s", got[0].detail)
	}
}

// A value computed during this apply is unknown at plan time and must not trip a rule.
func TestOAuthFindings_UnknownValuesAreNotJudged(t *testing.T) {
	w := oauthTyped()
	w.OAuth.ClientSecret = types.StringUnknown()
	w.OAuth.TokenEndpointURL = types.StringUnknown()
	if got := oauthFindings(w.oauthView()); len(got) != 0 {
		t.Errorf("unknown values produced findings:\n%s", fmSummaries(got))
	}
	l := linkedExternalTyped()
	l.OAuthDataRequestID = types.StringUnknown()
	if got := oauthFindings(l.oauthView()); len(got) != 0 {
		t.Errorf("an unknown link produced findings:\n%s", fmSummaries(got))
	}
}

// OAuth webhooks are fully modeled, so they import into the typed block, with every field.
func TestImportedOAuthWebhookIsTyped(t *testing.T) {
	var wh map[string]any
	if err := json.Unmarshal([]byte(oauthJSON), &wh); err != nil {
		t.Fatal(err)
	}
	wh["sendContext"] = true // the service adds it
	var m dataRequestModel
	hydrateImportedWebhook(&m, wh)
	if m.Webhook == nil || !m.WebhookJSON.IsNull() {
		t.Fatalf("want the typed block, got typed=%v json=%v", m.Webhook != nil, m.WebhookJSON)
	}
	if m.Webhook.OAuth == nil || m.Webhook.OAuth.ClientSecret.ValueString() != "{zzprobeOauthSecret:NLX.Secret}" ||
		m.Webhook.OAuth.Scopes.ValueString() != "read write" || !m.Webhook.OAuth.GrantType.IsNull() {
		t.Errorf("oauth block not imported as sent: %+v", m.Webhook.OAuth)
	}
	back, err := m.Webhook.toAPI()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(back)
	if !strings.Contains(string(b), `"oauth":{"clientAuthMethod":"client_secret_basic","clientId":"zzprobe-client",`+
		`"clientSecret":"{zzprobeOauthSecret:NLX.Secret}","scopes":"read write","tokenEndpointUrl":"https://example.com/oauth/token"}`) {
		t.Errorf("an imported oauth webhook does not serialize back as it came: %s", b)
	}

	var linked dataRequestModel
	hydrateImportedWebhook(&linked, map[string]any{
		"implementation": "external", "method": "GET", "url": "https://example.com/webhook/", "oauthDataRequestId": "zzprobeOauthToken",
	})
	if linked.Webhook == nil || linked.Webhook.OAuthDataRequestID.ValueString() != "zzprobeOauthToken" {
		t.Errorf("a linked external webhook must import into the typed block with its link, got %+v", linked.Webhook)
	}
}

// Through Terraform against a fake API: the plan-time rule blocks a plaintext secret, and a valid pair
// reaches the API in the SDK's spelling and re-plans clean.
func TestOAuthTyped_EndToEnd(t *testing.T) {
	requireTerraformBinary(t)
	fake := newFakeACXD()
	srv := httptest.NewServer(fake)
	defer srv.Close()

	cfg := func(secret string) string {
		return woProviderBlock(srv.URL) + `
resource "acxd_secret" "s" {
  name  = "zzprobeOauthSecret"
  value = "not-a-real-secret-oauth-e2e"
}
resource "acxd_data_request" "token" {
  data_request_id = "zzprobeOauthToken"
  type            = "object"
  webhook = {
    implementation = "oauth"
    oauth = {
      token_endpoint_url = "https://example.com/oauth/token"
      client_id          = "zzprobe-client"
      client_secret      = ` + secret + `
      client_auth_method = "client_secret_post"
    }
  }
}
resource "acxd_data_request" "api" {
  data_request_id = "zzprobeOauthApi"
  type            = "object"
  webhook = {
    implementation        = "external"
    method                = "GET"
    url                   = "https://example.com/webhook/"
    oauth_data_request_id = acxd_data_request.token.data_request_id
  }
}`
	}
	const ref = `"{${acxd_secret.s.name}:NLX.Secret}"`

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			// First, not last: the post-test destroy reuses the final step's config, which must be valid.
			{
				Config:      cfg(`"plaintext-oauth-secret"`),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`OAuth client secret is not a secret reference`),
			},
			{
				Config: cfg(ref),
				Check: func(*terraform.State) error {
					for _, want := range []string{
						`"oauth":{"clientAuthMethod":"client_secret_post","clientId":"zzprobe-client","clientSecret":"{zzprobeOauthSecret:NLX.Secret}","tokenEndpointUrl":"https://example.com/oauth/token"}`,
						`"oauthDataRequestId":"zzprobeOauthToken"`,
					} {
						if !fake.sawInWrites(want) {
							return fmt.Errorf("the API never received %s; writes: %v", want, fake.received)
						}
					}
					return nil
				},
			},
			{Config: cfg(ref), PlanOnly: true},
		},
	})
}
