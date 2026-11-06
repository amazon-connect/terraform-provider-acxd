// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	rschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
)

// The COMPLETE set of write-only attributes, and the shape every one of them must have.
//
// Write-only attributes are how a secret stays out of Terraform state, so losing one is a silent
// regression back to a cleartext secret in state. The exact set makes removal fail, and the shape
// check makes a half-finished pair fail: each `x_wo` must be Sensitive (it must not print in plan
// output either), must sit next to the `x` it replaces (kept for Terraform < 1.11), and must have
// an `x_wo_version`, without which a rotation never reaches the service.
func TestWriteOnlyAttributeInventory(t *testing.T) {
	want := []string{
		"acxd_data_request.webhook.environments{}.headers[].value_wo",
		"acxd_data_request.webhook.headers[].value_wo",
		"acxd_secret.value_wo",
	}

	got := map[string]rschema.Attribute{}
	siblings := map[string]map[string]rschema.Attribute{}
	p := New("test")()
	for _, f := range p.Resources(context.Background()) {
		r := f()
		var md resource.MetadataResponse
		r.Metadata(context.Background(), resource.MetadataRequest{ProviderTypeName: "acxd"}, &md)
		var sr resource.SchemaResponse
		r.Schema(context.Background(), resource.SchemaRequest{}, &sr)
		walkWriteOnly(md.TypeName+".", sr.Schema.Attributes, got, siblings)
	}

	var names []string
	for n := range got {
		names = append(names, n)
	}
	sort.Strings(names)
	if strings.Join(names, "\n") != strings.Join(want, "\n") {
		t.Fatalf("write-only attributes changed.\n got: %v\nwant: %v\n"+
			"A write-only attribute is what keeps a secret out of state: removing one puts it back in "+
			"cleartext, so update this list only deliberately.", names, want)
	}

	for _, name := range names {
		a := got[name]
		if !a.IsSensitive() {
			t.Errorf("%s is write-only but not Sensitive: it would print in plan output", name)
		}
		if a.IsRequired() {
			t.Errorf("%s is Required: it must be Optional so Terraform < 1.11 can use the non-write-only twin", name)
		}
		dot := strings.LastIndex(name, ".")
		parent, leaf := name[:dot+1], name[dot+1:]
		base := strings.TrimSuffix(leaf, "_wo")
		sib := siblings[parent]
		if v, ok := sib[base]; !ok {
			t.Errorf("%s has no `%s` twin for Terraform < 1.11", name, base)
		} else if !v.IsSensitive() {
			t.Errorf("%s%s is the twin of a write-only secret but is not Sensitive", parent, base)
		}
		if v, ok := sib[leaf+"_version"]; !ok {
			t.Errorf("%s has no `%s_version`: without it a rotation is invisible to plan and never sent", name, leaf)
		} else if v.IsWriteOnly() || v.IsSensitive() {
			t.Errorf("%s%s_version must be a plain, visible attribute: it is what plan diffs on", parent, leaf)
		}
	}
}

// walkWriteOnly records every write-only attribute by path, and every attribute by parent path so
// the pair checks can look up siblings.
func walkWriteOnly(prefix string, attrs map[string]rschema.Attribute, got map[string]rschema.Attribute, siblings map[string]map[string]rschema.Attribute) {
	if siblings[prefix] == nil {
		siblings[prefix] = map[string]rschema.Attribute{}
	}
	for k, a := range attrs {
		siblings[prefix][k] = a
		if a.IsWriteOnly() {
			got[prefix+k] = a
		}
		switch n := a.(type) {
		case rschema.SingleNestedAttribute:
			walkWriteOnly(prefix+k+".", n.Attributes, got, siblings)
		case rschema.ListNestedAttribute:
			walkWriteOnly(prefix+k+"[].", n.NestedObject.Attributes, got, siblings)
		case rschema.SetNestedAttribute:
			walkWriteOnly(prefix+k+"[].", n.NestedObject.Attributes, got, siblings)
		case rschema.MapNestedAttribute:
			walkWriteOnly(prefix+k+"{}.", n.NestedObject.Attributes, got, siblings)
		}
	}
}
