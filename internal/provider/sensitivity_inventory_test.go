// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	dschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	fwprovider "github.com/hashicorp/terraform-plugin-framework/provider"
	pschema "github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	rschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
)

// The COMPLETE inventory of attributes marked Sensitive, across resources, data sources and the
// provider block, including nested ones.
//
// WHY AN EXACT SET RATHER THAN AN ALLOWLIST. TestProvider_SensitiveAttributes checks that four known
// attributes are still marked, which catches a removed marking and nothing else. It cannot notice a
// NEW attribute that carries credential material and was never marked — the regression that actually
// costs something, and the one a reviewer is least likely to spot in a diff.
//
// Comparing the exact set makes both directions fail. Adding a Sensitive attribute fails until it is
// listed here, which forces a sentence about why it is secret; removing a marking fails too. Neither
// can land silently.
//
// It also walks NESTED attributes and DATA SOURCES, which the older test does not: the shared secrets
// on a webhook live at `webhook.headers[].value`, two levels down, and a data source persists to state
// exactly like a resource.
func TestSensitiveAttributeInventory(t *testing.T) {
	want := map[string]string{
		// --- provider configuration -------------------------------------------------
		"acxd.api_token": "the only credential; sent as x-api-key and non-expiring",

		// --- free-form passthroughs: the provider cannot inspect what a caller merges in ---
		"acxd_context_variable.fields_json": "deprecated free-form blob merged verbatim into the body",
		"acxd_data_request.webhook_json":    "free-form webhook config (flow-module, MCP); headers[] hold auth material",

		// --- typed attributes that hold credential material individually -------------
		"acxd_data_request.webhook.headers[].value":                "webhook shared secrets",
		"acxd_data_request.webhook.environments{}.headers[].value": "per-environment webhook shared secrets",
		"acxd_secret.value": "the secret itself; write-only at the API",
		// A reference, not the secret (plan time refuses a plaintext value), but the model marks it @sensitive.
		"acxd_data_request.webhook.oauth.client_secret": "OAuth client secret reference; a plaintext secret here would be stored and returned on every read",

		// --- write-only twins: Terraform never stores these in plan or state ----------
		// Still Sensitive, because the value is shown nowhere and must not appear in plan output
		// either. TestWriteOnlyAttributeInventory pins the write-only side.
		"acxd_secret.value_wo":                                        "the secret itself, as a write-only argument",
		"acxd_data_request.webhook.headers[].value_wo":                "webhook shared secrets, as a write-only argument",
		"acxd_data_request.webhook.environments{}.headers[].value_wo": "per-environment webhook shared secrets, as a write-only argument",

		// --- a long-lived credential the service issues and keeps ---------------------
		"acxd_live_sync_script.api_key": "the key the browser SDK uses to reach this script; stable, so safe as Computed",

		// --- short-lived bearer credentials returned by the service ------------------
		"acxd_knowledge_base_document.upload_url":         "pre-signed S3 POST: authorizes a write to the KB bucket",
		"acxd_knowledge_base_document.upload_fields_json": "pre-signed POST policy + signature",

		// --- data sources persist to state the same way resources do -----------------
		"data.acxd_data_request.webhook_json": "mirrors the resource; cannot opt out of fetching the field",
	}

	got := map[string]bool{}
	for _, name := range collectSensitive(t) {
		got[name] = true
	}

	for name := range want {
		if !got[name] {
			t.Errorf("%s is NO LONGER marked Sensitive.\n"+
				"It was marked because: %s.\n"+
				"If that is deliberate, remove it from this inventory in the same commit and say why.",
				name, want[name])
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("%s is marked Sensitive but is not in this inventory.\n"+
				"Add it, with a short reason. The inventory is what SECURITY.md's \"what lands in "+
				"Terraform state\" section is written from — an unlisted sensitive attribute means a "+
				"credential in state that adopters were never told about.", name)
		}
	}
}

// secretishName matches attribute names that usually carry credential material. A second net, for the
// case the inventory cannot cover: an attribute added WITHOUT the Sensitive marking, which the exact-set
// comparison never sees because it only enumerates what is already marked.
var secretishName = regexp.MustCompile(`(?i)secret|token|password|passwd|credential|api_?key|private_?key|signature|bearer`)

// Names that match the heuristic but are legitimately not secret. Each needs a reason, so the
// exemption is a decision rather than a way to silence the check.
var notActuallySecret = map[string]string{
	"acxd_data_request.webhook.oauth.token_endpoint_url": "the authorization server's public token URL; the token it issues is never stored",
}

func TestSecretishNamesAreMarkedSensitive(t *testing.T) {
	sensitive := map[string]bool{}
	for _, n := range collectSensitive(t) {
		sensitive[n] = true
	}
	for _, name := range collectAllAttributes(t) {
		leaf := name[strings.LastIndexAny(name, ".")+1:]
		if !secretishName.MatchString(leaf) || sensitive[name] {
			continue
		}
		if why, ok := notActuallySecret[name]; ok {
			t.Logf("%s is exempt: %s", name, why)
			continue
		}
		t.Errorf("%s is named like credential material but is NOT marked Sensitive.\n"+
			"Mark it and add it to TestSensitiveAttributeInventory, or add it to notActuallySecret "+
			"with a reason.", name)
	}
}

// --- schema walking ---------------------------------------------------------
//
// Kept generic over the three schema packages, which are separate types with identical shapes. The
// duplication below is the framework's, not ours: rschema.Attribute and dschema.Attribute share no
// interface that exposes nested attributes.

func collectSensitive(t *testing.T) []string {
	t.Helper()
	out := append([]string(nil), walkProvider(t, true)...)
	sort.Strings(out)
	return out
}

func collectAllAttributes(t *testing.T) []string {
	t.Helper()
	out := walkProvider(t, false)
	sort.Strings(out)
	return out
}

// walkProvider returns every attribute path in the provider, or only the Sensitive ones.
func walkProvider(t *testing.T, onlySensitive bool) []string {
	t.Helper()
	ctx := context.Background()
	p := New("test")()
	var out []string

	var ps fwprovider.SchemaResponse
	p.Schema(ctx, fwprovider.SchemaRequest{}, &ps)
	walkProviderAttrs("acxd.", ps.Schema.Attributes, onlySensitive, &out)

	for _, f := range p.Resources(ctx) {
		r := f()
		var md resource.MetadataResponse
		r.Metadata(ctx, resource.MetadataRequest{ProviderTypeName: "acxd"}, &md)
		var sr resource.SchemaResponse
		r.Schema(ctx, resource.SchemaRequest{}, &sr)
		walkResourceAttrs(md.TypeName+".", sr.Schema.Attributes, onlySensitive, &out)
	}
	for _, f := range p.DataSources(ctx) {
		d := f()
		var md datasource.MetadataResponse
		d.Metadata(ctx, datasource.MetadataRequest{ProviderTypeName: "acxd"}, &md)
		var sr datasource.SchemaResponse
		d.Schema(ctx, datasource.SchemaRequest{}, &sr)
		walkDataSourceAttrs("data."+md.TypeName+".", sr.Schema.Attributes, onlySensitive, &out)
	}
	return out
}

func walkProviderAttrs(prefix string, attrs map[string]pschema.Attribute, onlySensitive bool, out *[]string) {
	for k, a := range attrs {
		name := prefix + k
		if !onlySensitive || a.IsSensitive() {
			*out = append(*out, name)
		}
		switch n := a.(type) {
		case pschema.SingleNestedAttribute:
			walkProviderAttrs(name+".", n.Attributes, onlySensitive, out)
		case pschema.ListNestedAttribute:
			walkProviderAttrs(name+"[].", n.NestedObject.Attributes, onlySensitive, out)
		}
	}
}

func walkResourceAttrs(prefix string, attrs map[string]rschema.Attribute, onlySensitive bool, out *[]string) {
	for k, a := range attrs {
		name := prefix + k
		if !onlySensitive || a.IsSensitive() {
			*out = append(*out, name)
		}
		switch n := a.(type) {
		case rschema.SingleNestedAttribute:
			walkResourceAttrs(name+".", n.Attributes, onlySensitive, out)
		case rschema.ListNestedAttribute:
			walkResourceAttrs(name+"[].", n.NestedObject.Attributes, onlySensitive, out)
		case rschema.SetNestedAttribute:
			walkResourceAttrs(name+"[].", n.NestedObject.Attributes, onlySensitive, out)
		case rschema.MapNestedAttribute:
			walkResourceAttrs(name+"{}.", n.NestedObject.Attributes, onlySensitive, out)
		}
	}
}

func walkDataSourceAttrs(prefix string, attrs map[string]dschema.Attribute, onlySensitive bool, out *[]string) {
	for k, a := range attrs {
		name := prefix + k
		if !onlySensitive || a.IsSensitive() {
			*out = append(*out, name)
		}
		switch n := a.(type) {
		case dschema.SingleNestedAttribute:
			walkDataSourceAttrs(name+".", n.Attributes, onlySensitive, out)
		case dschema.ListNestedAttribute:
			walkDataSourceAttrs(name+"[].", n.NestedObject.Attributes, onlySensitive, out)
		case dschema.SetNestedAttribute:
			walkDataSourceAttrs(name+"[].", n.NestedObject.Attributes, onlySensitive, out)
		case dschema.MapNestedAttribute:
			walkDataSourceAttrs(name+"{}.", n.NestedObject.Attributes, onlySensitive, out)
		}
	}
}
