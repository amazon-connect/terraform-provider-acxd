// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
)

// ---------------------------------------------------------------------------
// Compile-time interface assertions.
//
// These cost nothing and catch a whole bug class at build time: a resource that
// silently lacks ImportState is unmanageable for anything already deployed, which
// is how the 10 live knowledge-base articles became unimportable. Every resource
// the provider registers must appear here.
// ---------------------------------------------------------------------------
var (
	_ resource.ResourceWithImportState = &flowResource{}
	_ resource.ResourceWithImportState = &dataRequestResource{}
	_ resource.ResourceWithImportState = &applicationResource{}
	_ resource.ResourceWithImportState = &slotTypeResource{}
	_ resource.ResourceWithImportState = &knowledgeBaseResource{}
	_ resource.ResourceWithImportState = &kbArticleResource{}
	_ resource.ResourceWithImportState = &buildResource{}
	_ resource.ResourceWithImportState = &deploymentResource{}
	_ resource.ResourceWithImportState = &kbDocumentResource{}
	// The five typed replacements for the old fields_json passthrough. ImportState on
	// each matters: these are workspace-level resources a user very likely already has.
	_ resource.ResourceWithImportState = &contextAttributeResource{}
	_ resource.ResourceWithImportState = &analyticsTagResource{}
	_ resource.ResourceWithImportState = &guardrailResource{}
	_ resource.ResourceWithImportState = &modalityResource{}
	_ resource.ResourceWithImportState = &secretResource{}

	// SamplingConfig is a Smithy union with no Terraform equivalent, so
	// acxd_evaluation flattens it and rejects the both-set case at plan time.
	// Cross-field rules that would otherwise fail mid-apply: exactly-one-front-door
	// (application, context_attribute), object-needs-properties (modality), and
	// detection-method-needs-its-companion-field (guardrail).
	_ resource.ResourceWithValidateConfig = &applicationResource{}
	_ resource.ResourceWithValidateConfig = &contextAttributeResource{}
	_ resource.ResourceWithValidateConfig = &modalityResource{}
	_ resource.ResourceWithValidateConfig = &guardrailResource{}
	_ resource.ResourceWithValidateConfig = &dataRequestResource{}

	// Data sources must all be Configure-able or they get a nil client at Read.
	_ datasource.DataSourceWithConfigure = &flowDataSource{}
	_ datasource.DataSourceWithConfigure = &applicationDataSource{}
	_ datasource.DataSourceWithConfigure = &applicationsDataSource{}
	_ datasource.DataSourceWithConfigure = &knowledgeBaseDataSource{}
	_ datasource.DataSourceWithConfigure = &dataRequestDataSource{}
	_ datasource.DataSourceWithConfigure = &slotTypeDataSource{}

	// The id-XOR-name lookups are only safe if the mutual exclusion is enforced.
	_ datasource.DataSourceWithValidateConfig = &applicationDataSource{}
	_ datasource.DataSourceWithValidateConfig = &knowledgeBaseDataSource{}
)

// testAccProtoV6ProviderFactories wires the in-process provider for acceptance
// tests, so no separate binary/dev_override is needed.
var testAccProtoV6ProviderFactories = map[string]func() (tfprotov6.ProviderServer, error){
	"acxd": providerserver.NewProtocol6WithError(New("test")()),
}

// testAccPreCheck fails fast (rather than producing a confusing API error) when the
// credentials an acceptance test needs are absent.
func testAccPreCheck(t *testing.T) {
	t.Helper()
	// Accepts the pre-rename NLX_ spelling for the same reason the provider does, and names
	// both in the failure: requiring only ACXD_* produced "ACXD_WORKSPACE_ID must be set" for
	// a shell that had NLX_WORKSPACE_ID exported, which reads like a bug in the harness.
	// Fail closed before any credential check: a shell holding PRODUCTION credentials is one
	// `make testacc` away from a suite that creates and destroys real resources. See
	// acc_prod_guard_test.go for why this allowlists known non-prod gateways instead of
	// pattern-matching "prod" (the production hostname contains no such substring).
	refuseProdMutation(t)
	for _, k := range []string{"ACXD_SDK_API_TOKEN", "ACXD_WORKSPACE_ID"} {
		if v, _ := lookupEnvWithLegacy(k); v == "" {
			t.Fatalf("%s must be set for acceptance tests (the deprecated %s is also accepted)",
				k, strings.Replace(k, "ACXD_", "NLX_", 1))
		}
	}
}

// skipUnlessAcc keeps `go test ./...` green for everyone: acceptance tests mutate a
// real ACXD workspace, so they only run when TF_ACC is set (the Terraform convention).
func skipUnlessAcc(t *testing.T) {
	t.Helper()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("acceptance test skipped; set TF_ACC=1 (plus ACXD_SDK_API_TOKEN and ACXD_WORKSPACE_ID) to run")
	}
}

// TestProvider_Schema is a real unit test (no credentials, always runs): it validates
// every resource schema through the framework, which catches malformed schemas,
// bad plan-modifier wiring, and attributes that are both Required and Computed.
func TestProvider_Schema(t *testing.T) {
	p := New("test")()
	if p == nil {
		t.Fatal("New() returned nil provider")
	}
	// Resources() must be non-empty and every factory must produce a resource whose
	// Schema() call succeeds without diagnostics.
	resources := p.Resources(t.Context())
	if len(resources) == 0 {
		t.Fatal("provider registers no resources")
	}
	for i, f := range resources {
		r := f()
		if r == nil {
			t.Fatalf("resource factory %d returned nil", i)
		}
		var schemaResp resource.SchemaResponse
		r.Schema(t.Context(), resource.SchemaRequest{}, &schemaResp)
		if schemaResp.Diagnostics.HasError() {
			var md resource.MetadataResponse
			r.Metadata(t.Context(), resource.MetadataRequest{ProviderTypeName: "acxd"}, &md)
			t.Errorf("resource %s schema has errors: %v", md.TypeName, schemaResp.Diagnostics.Errors())
			continue
		}
		// ValidateImplementation is what actually catches Required+Computed, bad
		// nested-attribute wiring, and plan modifiers attached to the wrong type;
		// Schema() alone reports almost nothing.
		var md resource.MetadataResponse
		r.Metadata(t.Context(), resource.MetadataRequest{ProviderTypeName: "acxd"}, &md)
		if diags := schemaResp.Schema.ValidateImplementation(t.Context()); diags.HasError() {
			t.Errorf("resource %s schema fails ValidateImplementation: %v", md.TypeName, diags.Errors())
		}
	}
}

// TestProvider_DataSourceSchemas mirrors TestProvider_Schema for the read side. The
// six data sources were written against the same shapes as the resources but were
// never registered until integration, so nothing had ever called their Schema().
func TestProvider_DataSourceSchemas(t *testing.T) {
	p := New("test")()
	dataSources := p.DataSources(t.Context())
	if len(dataSources) == 0 {
		t.Fatal("provider registers no data sources")
	}
	seen := map[string]bool{}
	for i, f := range dataSources {
		d := f()
		if d == nil {
			t.Fatalf("data source factory %d returned nil", i)
		}
		var md datasource.MetadataResponse
		d.Metadata(t.Context(), datasource.MetadataRequest{ProviderTypeName: "acxd"}, &md)
		if seen[md.TypeName] {
			t.Errorf("data source %s registered twice", md.TypeName)
		}
		seen[md.TypeName] = true

		var sr datasource.SchemaResponse
		d.Schema(t.Context(), datasource.SchemaRequest{}, &sr)
		if sr.Diagnostics.HasError() {
			t.Errorf("data source %s schema has errors: %v", md.TypeName, sr.Diagnostics.Errors())
			continue
		}
		if diags := sr.Schema.ValidateImplementation(t.Context()); diags.HasError() {
			t.Errorf("data source %s schema fails ValidateImplementation: %v", md.TypeName, diags.Errors())
		}
	}
}

// TestProvider_NoDuplicateResourceTypes guards the registration list itself: a
// copy-pasted factory or a type name collision between two files would otherwise
// only surface when Terraform loaded the plugin.
func TestProvider_NoDuplicateResourceTypes(t *testing.T) {
	p := New("test")()
	seen := map[string]bool{}
	for _, f := range p.Resources(t.Context()) {
		var md resource.MetadataResponse
		f().Metadata(t.Context(), resource.MetadataRequest{ProviderTypeName: "acxd"}, &md)
		if seen[md.TypeName] {
			t.Errorf("resource %s registered twice", md.TypeName)
		}
		seen[md.TypeName] = true
	}
}

// TestProvider_SensitiveAttributes guards the secret-leak defect found:
// the insurance-agent webhook shared secret was sitting in cleartext in terraform.tfstate
// because webhook_json/fields_json were not marked Sensitive. This test fails if
// anyone un-marks them.
// Superseded in coverage by TestSensitiveAttributeInventory, which compares the EXACT set of
// Sensitive attributes across resources, data sources, the provider block and nested attributes.
// Kept because it carries the reasoning for these four specifically, and a named test failing on
// `acxd_secret.value` reads better in CI output than a set difference.
func TestProvider_SensitiveAttributes(t *testing.T) {
	cases := []struct {
		typeName string
		attr     string
	}{
		{"acxd_data_request", "webhook_json"},
		// acxd_secret is now typed (resource_secret.go), so the secret material lives in
		// its own `value` attribute rather than inside a free-form blob. That is strictly
		// better: the provider can mark exactly the secret, and `value` is write-only.
		{"acxd_secret", "value"},
		// A pre-signed POST url + fields are a bearer credential for writing into
		// the knowledge-base bucket, so they leak the same way a webhook secret does.
		{"acxd_knowledge_base_document", "upload_url"},
		{"acxd_knowledge_base_document", "upload_fields_json"},
	}
	p := New("test")()
	schemas := map[string]resource.SchemaResponse{}
	for _, f := range p.Resources(t.Context()) {
		r := f()
		var md resource.MetadataResponse
		r.Metadata(t.Context(), resource.MetadataRequest{ProviderTypeName: "acxd"}, &md)
		var sr resource.SchemaResponse
		r.Schema(t.Context(), resource.SchemaRequest{}, &sr)
		schemas[md.TypeName] = sr
	}
	for _, c := range cases {
		sr, ok := schemas[c.typeName]
		if !ok {
			t.Errorf("resource %s not registered", c.typeName)
			continue
		}
		attr, ok := sr.Schema.Attributes[c.attr]
		if !ok {
			t.Errorf("%s has no attribute %s", c.typeName, c.attr)
			continue
		}
		if !attr.IsSensitive() {
			t.Errorf("%s.%s must be Sensitive: it carries secret material and would be "+
				"printed in plan output", c.typeName, c.attr)
		}
	}
}

// TestProvider_SensitiveDataSourceAttributes is the read-side twin of the above. A
// data source persists to state exactly like a resource, and unlike the resource it
// cannot opt out of fetching the field, so data.acxd_data_request.webhook_json is the
// easier of the two ways to leak the shared secret.
func TestProvider_SensitiveDataSourceAttributes(t *testing.T) {
	cases := []struct {
		typeName string
		attr     string
	}{
		{"acxd_data_request", "webhook_json"},
	}
	p := New("test")()
	schemas := map[string]datasource.SchemaResponse{}
	for _, f := range p.DataSources(t.Context()) {
		d := f()
		var md datasource.MetadataResponse
		d.Metadata(t.Context(), datasource.MetadataRequest{ProviderTypeName: "acxd"}, &md)
		var sr datasource.SchemaResponse
		d.Schema(t.Context(), datasource.SchemaRequest{}, &sr)
		schemas[md.TypeName] = sr
	}
	for _, c := range cases {
		sr, ok := schemas[c.typeName]
		if !ok {
			t.Errorf("data source %s not registered", c.typeName)
			continue
		}
		attr, ok := sr.Schema.Attributes[c.attr]
		if !ok {
			t.Errorf("data.%s has no attribute %s", c.typeName, c.attr)
			continue
		}
		if !attr.IsSensitive() {
			t.Errorf("data.%s.%s must be Sensitive: it carries the webhook shared secret", c.typeName, c.attr)
		}
	}
}

// TestProvider_NoSchemaDefaults asserts that no resource attribute declares a framework
// `Default`, at any nesting depth.
//
// Not a style rule — a correctness one, and it is the one this provider gets wrong most
// easily. A Default is re-applied on EVERY plan whose *config* value is null, overwriting the
// prior state value the framework had already carried forward (fwserver.PlanResourceChange →
// fwschemadata.TransformDefaults keys on the config alone, never on prior state). Almost every
// Optional+Computed attribute here is hydrated from the service on Read, so a Default means:
// adopt or import a record whose server-side value differs from the constant, omit the
// attribute in config, and the next plan silently proposes changing it back — a PATCH for a
// value the user never wrote. `acxd_data_request.type` was added and reverted for exactly that
// (it is one of six enum values; a console-made `number` would have been rewritten to
// `object`), and eight more were rejected on the same grounds, two of them destructive:
// `acxd_slot_type.sensitive` would turn redaction OFF on a PII slot, and `acxd_flow.slot_types[].sensitive`
// would REPLACE a live flow.
//
// The defaults this provider does have all live on the WRITE path (body() picks the constant
// when the config is silent), which is safe because it never contradicts stored state.
//
// If you need a real one, prove the attribute is never hydrated from a server response, then
// add it here with that reasoning. An empty list is the claim; this test is the lock.
func TestProvider_NoSchemaDefaults(t *testing.T) {
	// path → why it is safe. Deliberately empty.
	allowed := map[string]string{}

	p := New("test")()
	for _, f := range p.Resources(t.Context()) {
		r := f()
		var md resource.MetadataResponse
		r.Metadata(t.Context(), resource.MetadataRequest{ProviderTypeName: "acxd"}, &md)
		var sr resource.SchemaResponse
		r.Schema(t.Context(), resource.SchemaRequest{}, &sr)
		for name, attr := range sr.Schema.Attributes {
			walkAttributes(md.TypeName+"."+name, reflect.ValueOf(attr), func(path string, a reflect.Value) {
				// A `Default` field is an interface (defaults.String, defaults.Bool, …);
				// non-nil means one was declared.
				f := a.FieldByName("Default")
				if !f.IsValid() || f.Kind() != reflect.Interface || f.IsNil() {
					return
				}
				if _, ok := allowed[path]; ok {
					return
				}
				t.Errorf("%s declares a schema Default. A Default overrides prior state on every "+
					"plan where config is null, so it silently proposes changes to a value the "+
					"service owns. Resolve the default on the write path instead, or add %s to "+
					"`allowed` with proof the attribute is never hydrated from a server response.",
					path, path)
			})
		}
	}
}

// TestLookupEnvWithLegacy pins the rename's compatibility shim. Without it, every shell profile
// and CI job written before the nlx -> acxd rename fails with "workspace_id is required", which
// names nothing the reader can act on.
func TestLookupEnvWithLegacy(t *testing.T) {
	t.Run("current name wins", func(t *testing.T) {
		t.Setenv("ACXD_WORKSPACE_ID", "new")
		t.Setenv("NLX_WORKSPACE_ID", "old")
		if v, legacy := lookupEnvWithLegacy("ACXD_WORKSPACE_ID"); v != "new" || legacy != "" {
			t.Errorf("got (%q,%q), want (new,\"\"): the current spelling must not warn", v, legacy)
		}
	})
	t.Run("legacy name is honoured and reported", func(t *testing.T) {
		t.Setenv("ACXD_WORKSPACE_ID", "")
		t.Setenv("NLX_WORKSPACE_ID", "old")
		v, legacy := lookupEnvWithLegacy("ACXD_WORKSPACE_ID")
		if v != "old" {
			t.Errorf("value = %q, want old: a pre-rename shell must keep working", v)
		}
		if legacy != "NLX_WORKSPACE_ID" {
			t.Errorf("legacyUsed = %q, want NLX_WORKSPACE_ID: the caller cannot warn without it", legacy)
		}
	})
	t.Run("neither set", func(t *testing.T) {
		t.Setenv("ACXD_WORKSPACE_ID", "")
		t.Setenv("NLX_WORKSPACE_ID", "")
		if v, legacy := lookupEnvWithLegacy("ACXD_WORKSPACE_ID"); v != "" || legacy != "" {
			t.Errorf("got (%q,%q), want empty", v, legacy)
		}
	})
	t.Run("a name with no ACXD_ prefix has no legacy form", func(t *testing.T) {
		if _, legacy := lookupEnvWithLegacy("TF_ACC"); legacy != "" {
			t.Errorf("legacyUsed = %q, want empty: only ACXD_* variables were renamed", legacy)
		}
	})
}
