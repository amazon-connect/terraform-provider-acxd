// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import "regexp"

// The provider promises that header values never reach Terraform state through a read, and does not
// rely on the service for it. The service has gone both ways: it returned none when this provider was
// written; it returned every webhook header's `value`, including headers marked `sensitive`, and an
// OAuth `clientSecret` as stored (measured 2026-12-20, for an administrator and for the predefined
// read-only role alike); and since 2026-12-29 (measured in ca-central-1) it leaves a header value out
// again unless the value is exactly one `{name:NLX.<Type>}` reference.
//
// That rule also leaves out the bare `{Context.name}` and `{System.name}` references, so an import
// cannot bring those back, although placeholderOnlyRe would keep them.
//
// So every path that turns a READ into state goes through withoutWebhookSecrets first: import of
// acxd_data_request and the acxd_data_request data source. A resource's own plan never needs the
// service's copy, because configuration supplies those values (write-only, ideally), and Read does not
// refresh the webhook. A value that is only a placeholder reference, `{name:NLX.Secret}` and the like,
// is kept: it names a secret rather than holding one, and dropping it would lose real configuration.

// placeholderOnlyRe matches a header value that is exactly one of the documented references: a secret
// `{name:NLX.Secret}`, a context variable `{Context.name}` or `{name:NLX.Context}`, a system value
// `{System.name}` or `{System.name:NLX.System}`, or a data request field `{request.path:NLX.Variable}`.
// Up to 1.6.0 it matched any `{name:NLX.<Type>}`, which kept slot references no header resolves and
// dropped the `{Context.name}` and `{System.name}` forms, so an import planned a change to put them back.
var placeholderOnlyRe = regexp.MustCompile(`^\s*\{(?:[A-Za-z0-9\-_. ]+:NLX\.(?:Secret|Context|System|Variable)|(?:Context|System)\.[A-Za-z0-9\-_.]+)\}\s*$`)

// withoutWebhookSecrets returns a copy of a webhook with header values and a plaintext OAuth client
// secret removed. The input is not modified.
func withoutWebhookSecrets(w map[string]any) map[string]any {
	if w == nil {
		return nil
	}
	out := make(map[string]any, len(w))
	for k, v := range w {
		out[k] = v
	}
	if hs, ok := w["headers"].([]any); ok {
		out["headers"] = headersWithoutValues(hs)
	}
	if envs, ok := w["environments"].(map[string]any); ok {
		cp := make(map[string]any, len(envs))
		for name, raw := range envs {
			env, ok := raw.(map[string]any)
			if !ok {
				cp[name] = raw
				continue
			}
			e := make(map[string]any, len(env))
			for k, v := range env {
				e[k] = v
			}
			if hs, ok := env["headers"].([]any); ok {
				e["headers"] = headersWithoutValues(hs)
			}
			cp[name] = e
		}
		out["environments"] = cp
	}
	if o, ok := w["oauth"].(map[string]any); ok {
		cp := make(map[string]any, len(o))
		for k, v := range o {
			cp[k] = v
		}
		if s, ok := cp["clientSecret"].(string); ok && !oauthSecretRefRe.MatchString(s) { // only a secret reference is a valid client secret
			delete(cp, "clientSecret")
		}
		out["oauth"] = cp
	}
	return out
}

func headersWithoutValues(hs []any) []any {
	out := make([]any, len(hs))
	for i, raw := range hs {
		h, ok := raw.(map[string]any)
		if !ok {
			out[i] = raw
			continue
		}
		cp := make(map[string]any, len(h))
		for k, v := range h {
			cp[k] = v
		}
		if s, ok := cp["value"].(string); ok && !placeholderOnlyRe.MatchString(s) {
			delete(cp, "value")
		}
		out[i] = cp
	}
	return out
}
