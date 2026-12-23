// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"strings"
	"testing"
)

// The service returns header values and an OAuth client secret when a data request is read (measured
// 2026-12-20). None of it may reach state through import or the data source; a placeholder reference
// names a secret rather than holding one, so it stays.
const webhookWithSecrets = `{
  "implementation": "external", "method": "POST", "url": "https://example.com",
  "headers": [
    {"key": "x-nlx-shared-secret", "value": "top-level-shared-secret-value"},
    {"key": "x-ref", "value": "{webhookKey:NLX.Secret}", "sensitive": true}
  ],
  "environments": {
    "production": {"url": "https://example.com/p", "headers": [{"key": "x-nlx-shared-secret", "value": "prod-shared-secret-value", "sensitive": false}]},
    "development": {"url": "https://example.com/d"}
  },
  "oauth": {"tokenEndpointUrl": "https://example.com/t", "clientId": "c", "clientSecret": "plaintext-oauth-secret", "clientAuthMethod": "client_secret_basic"}
}`

func decodeWebhook(t *testing.T, s string) map[string]any {
	t.Helper()
	var w map[string]any
	if err := json.Unmarshal([]byte(s), &w); err != nil {
		t.Fatal(err)
	}
	return w
}

func TestWithoutWebhookSecretsDropsValuesButKeepsReferences(t *testing.T) {
	in := decodeWebhook(t, webhookWithSecrets)
	out, _ := json.Marshal(withoutWebhookSecrets(in))
	got := string(out)
	for _, secret := range []string{"top-level-shared-secret-value", "prod-shared-secret-value", "plaintext-oauth-secret"} {
		if strings.Contains(got, secret) {
			t.Errorf("%q survived: %s", secret, got)
		}
	}
	for _, kept := range []string{`"{webhookKey:NLX.Secret}"`, `"key":"x-nlx-shared-secret"`, `"sensitive":true`, `"clientId":"c"`, `"url":"https://example.com/p"`} {
		if !strings.Contains(got, kept) {
			t.Errorf("%s was dropped: %s", kept, got)
		}
	}
	// The input is not modified: the caller may still need the service's response.
	if orig, _ := json.Marshal(in); !strings.Contains(string(orig), "prod-shared-secret-value") {
		t.Error("the input map was modified")
	}
	ref := decodeWebhook(t, `{"implementation":"oauth","oauth":{"clientSecret":" {s:NLX.Secret} "}}`)
	if b, _ := json.Marshal(withoutWebhookSecrets(ref)); !strings.Contains(string(b), "NLX.Secret") {
		t.Errorf("a client secret reference must be kept: %s", b)
	}
}

// Import goes through the same filter on both of its paths: the typed block and webhook_json.
func TestImportedWebhookCarriesNoSecretValues(t *testing.T) {
	var typed dataRequestModel
	hydrateImportedWebhook(&typed, decodeWebhook(t, webhookWithSecrets))
	if typed.Webhook == nil {
		t.Fatal("an external webhook must import into the typed block")
	}
	for _, h := range typed.Webhook.Headers {
		if v := h.Value.ValueString(); v != "" && !strings.Contains(v, "NLX.Secret") {
			t.Errorf("header %s imported its value", h.Key.ValueString())
		}
	}
	for name, env := range typed.Webhook.Environments {
		for _, h := range env.Headers {
			if !h.Value.IsNull() {
				t.Errorf("%s header %s imported its value", name, h.Key.ValueString())
			}
		}
	}
	if typed.Webhook.OAuth != nil && !typed.Webhook.OAuth.ClientSecret.IsNull() {
		t.Error("a plaintext OAuth client secret was imported")
	}

	var js dataRequestModel
	w := decodeWebhook(t, webhookWithSecrets)
	w["implementation"] = "mcp" // webhook_json path
	hydrateImportedWebhook(&js, w)
	if js.WebhookJSON.IsNull() || strings.Contains(js.WebhookJSON.ValueString(), "shared-secret-value") {
		t.Errorf("webhook_json import must exist and carry no header values: %s", js.WebhookJSON.ValueString())
	}
}

// The header references import keeps are exactly the documented forms. Anything else, including a
// slot-type reference, is treated as a value and dropped.
func TestPlaceholderOnlyRe(t *testing.T) {
	keep := []string{"{webhookKey:NLX.Secret}", " {s:NLX.Secret} ", "{Context.customerId}", "{customerId:NLX.Context}",
		"{System.utterance}", "{System.utterance:NLX.System}", "{getPolicy.data.id:NLX.Variable}"}
	drop := []string{"plaintext", "{x:NLX.AlphaNumeric}", "{x:NLX.Date}", "Bearer {s:NLX.Secret}", "{s:NLX.Secret}{t:NLX.Secret}",
		"{Context.}", "{Other.thing}", ""}
	for _, v := range keep {
		if !placeholderOnlyRe.MatchString(v) {
			t.Errorf("%q is a documented reference and must be kept", v)
		}
	}
	for _, v := range drop {
		if placeholderOnlyRe.MatchString(v) {
			t.Errorf("%q is not a documented reference and must be dropped", v)
		}
	}
}
