// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"reflect"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestKBResponseWire(t *testing.T) {
	obj := types.ObjectValueMust(kbResponseAttrTypes, map[string]attr.Value{
		"k": types.Int64Value(12), "min_confidence_score": types.Float64Value(40), "summarize": types.BoolValue(true),
		"temperature": types.Float64Unknown(), "top_p": types.Float64Null(),
	})
	// Every known field is sent, so a partial update never lets the service reset one.
	want := map[string]any{"k": int64(12), "minConfidenceScore": float64(40), "summarize": true}
	if got := kbResponseToWire(obj); !reflect.DeepEqual(got, want) {
		t.Errorf("to wire: got %#v, want %#v", got, want)
	}
	if kbResponseToWire(types.ObjectNull(kbResponseAttrTypes)) != nil {
		t.Error("an omitted response must send nothing")
	}
	served := map[string]any{"k": float64(12), "minConfidenceScore": float64(40), "summarize": true, "temperature": 0.2, "topP": 0.9}
	got := kbResponseResolve(obj, served)
	if v := got.Attributes()["temperature"].(types.Float64); v.ValueFloat64() != 0.2 {
		t.Errorf("an unknown planned field must come from the service, got %v", v)
	}
	if v := got.Attributes()["top_p"].(types.Float64); !v.IsNull() {
		t.Errorf("a null planned field must stay null as planned, got %v", v)
	}
	if !kbResponseFromWire(nil).IsNull() || !kbResponseFromWire(map[string]any{}).IsNull() {
		t.Error("no response settings must read as null")
	}
}
