// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"reflect"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// A declared metadata object always sends both keys: the service ignores `metadata: {}` and keeps what
// it holds, and only an explicit empty path and tags clear it (measured live 2026-12-23).
func TestFlowMetadataToWire_SendsBothKeys(t *testing.T) {
	obj := func(p types.String, tags types.List) types.Object {
		return types.ObjectValueMust(flowMetadataAttrTypes, map[string]attr.Value{"path": p, "tags": tags})
	}
	cases := []struct {
		name string
		in   types.Object
		want map[string]any
	}{
		{"metadata = {} clears", obj(types.StringNull(), types.ListNull(types.StringType)), map[string]any{"path": "", "tags": []any{}}},
		{"path only sends empty tags", obj(types.StringValue("a/b"), types.ListNull(types.StringType)), map[string]any{"path": "a/b", "tags": []any{}}},
		{"both", obj(types.StringValue("a"), stringListValue([]string{"t"})), map[string]any{"path": "a", "tags": []any{"t"}}},
	}
	for _, c := range cases {
		if got := flowMetadataToWire(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %#v, want %#v", c.name, got, c.want)
		}
	}
	if got := flowMetadataToWire(types.ObjectNull(flowMetadataAttrTypes)); got != nil {
		t.Errorf("omitted metadata must send nothing, got %#v", got)
	}
}
