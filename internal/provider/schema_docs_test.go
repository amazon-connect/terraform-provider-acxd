// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

// Every attribute the provider exposes must carry a description, at every nesting depth.
//
// This is a documentation gate with teeth, because `docs/` is GENERATED: an attribute with an
// empty description does not render as "undocumented", it renders as a bare `- name (String)`
// bullet on the Registry page. That is indistinguishable from an attribute whose meaning is
// obvious, so the gap is invisible to whoever writes the docs and visible only to the person
// reading them, who has no way to find out what the field does. Twenty-one of the twenty-two
// this first caught were inside `acxd_application.settings`, up to four objects deep — exactly
// where a human review of the schema stops looking.
func TestProvider_EveryAttributeIsDocumented(t *testing.T) {
	p := New("test")()
	var missing []string
	collect := func(path string, a reflect.Value) {
		documented := false
		for _, name := range []string{"MarkdownDescription", "Description"} {
			f := a.FieldByName(name)
			if f.IsValid() && f.Kind() == reflect.String && strings.TrimSpace(f.String()) != "" {
				documented = true
			}
		}
		if !documented {
			missing = append(missing, path)
		}
	}

	for _, f := range p.Resources(t.Context()) {
		r := f()
		var md resource.MetadataResponse
		r.Metadata(t.Context(), resource.MetadataRequest{ProviderTypeName: "acxd"}, &md)
		var sr resource.SchemaResponse
		r.Schema(t.Context(), resource.SchemaRequest{}, &sr)
		for name, attr := range sr.Schema.Attributes {
			walkAttributes(md.TypeName+"."+name, reflect.ValueOf(attr), collect)
		}
	}
	for _, f := range p.DataSources(t.Context()) {
		d := f()
		var md datasource.MetadataResponse
		d.Metadata(t.Context(), datasource.MetadataRequest{ProviderTypeName: "acxd"}, &md)
		var sr datasource.SchemaResponse
		d.Schema(t.Context(), datasource.SchemaRequest{}, &sr)
		for name, attr := range sr.Schema.Attributes {
			walkAttributes("data."+md.TypeName+"."+name, reflect.ValueOf(attr), collect)
		}
	}

	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("%d attribute(s) render as a bare bullet on the Registry page because they have "+
			"neither Description nor MarkdownDescription:\n  %s",
			len(missing), strings.Join(missing, "\n  "))
	}
}

// walkAttributes calls visit for the attribute at path and for every attribute nested beneath
// it, passing the concrete attribute struct (schema.StringAttribute, schema.ListNestedAttribute,
// …) as a reflect.Value.
//
// Reflection, not the fwschema interfaces: GetNestedObject() returns a type from the framework's
// internal/ tree, so nested attributes cannot be reached through the exported interface at all.
// It also cannot be outgrown — the failure mode of a type switch over the attribute types this
// provider happens to use today is to silently stop checking the day a new one appears, which
// is the regression both callers exist to prevent.
func walkAttributes(path string, v reflect.Value, visit func(path string, attr reflect.Value)) {
	switch v.Kind() {
	case reflect.Interface, reflect.Pointer:
		if !v.IsNil() {
			walkAttributes(path, v.Elem(), visit)
		}
	case reflect.Struct:
		// A NestedAttributeObject is a container, not an attribute: it has no description and
		// no Default of its own, so only structs that declare those fields are visited.
		if v.FieldByName("MarkdownDescription").IsValid() {
			visit(path, v)
		}
		// Attributes is the nested-attribute map; NestedObject wraps one a level down.
		for _, name := range []string{"Attributes", "NestedObject"} {
			if f := v.FieldByName(name); f.IsValid() {
				walkAttributes(path, f, visit)
			}
		}
	case reflect.Map:
		for _, k := range v.MapKeys() {
			walkAttributes(path+"."+k.String(), v.MapIndex(k), visit)
		}
	}
}
