// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
)

// A COMPUTED id KEEPS ITS VALUE ACROSS AN IN-PLACE UPDATE. Without UseStateForUnknown the framework
// plans a server-assigned id as "known after apply" on every update, although an update never
// changes it, and that unknown flows into everything that references the id: an in-place update of
// acxd_knowledge_base (found live 2026-12-18) planned an update of each of its articles too. Replacement
// still assigns a new id, because UseStateForUnknown has no prior state to keep then.
func TestEveryComputedIDKeepsItsValueAcrossUpdates(t *testing.T) {
	want := stringplanmodifier.UseStateForUnknown().Description(t.Context())
	p := New("test")()
	for _, f := range p.Resources(t.Context()) {
		r := f()
		var md resource.MetadataResponse
		r.Metadata(t.Context(), resource.MetadataRequest{ProviderTypeName: "acxd"}, &md)
		var sr resource.SchemaResponse
		r.Schema(t.Context(), resource.SchemaRequest{}, &sr)
		a, ok := sr.Schema.Attributes["id"].(schema.StringAttribute)
		if !ok || !a.Computed || a.Optional || a.Required {
			continue
		}
		found := false
		for _, m := range a.PlanModifiers {
			if m.Description(t.Context()) == want {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: computed id has no UseStateForUnknown, so every in-place update plans it, and anything referencing it, as unknown", md.TypeName)
		}
	}
}
