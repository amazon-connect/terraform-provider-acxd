// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// The wrapped shape versions up to 1.1.0 documented must fail at plan time, with the fix in the
// message; the flat shape the service accepts, and anything the validator cannot judge, must pass.
func TestFlatBehaviorJSON(t *testing.T) {
	cases := []struct {
		name, in string
		wantErr  string
	}{
		{"flat message", `{"message":"no legal advice"}`, ""},
		{"flat route", `{"flowId":"f-1"}`, ""},
		{"flat mask", `{"maskChar":"*","maskText":"[redacted]"}`, ""},
		{"not an object", `["message"]`, ""},
		{"invalid JSON is left to the request builder", `{`, ""},
		{"wrapped modify", `{"modifyBehavior":{"message":"no legal advice"}}`, `{"message":"no legal advice"}`},
		{"wrapped route", `{"routeBehavior":{"flowId":"f-1"}}`, `"modifyBehavior"`},
		{"wrapped mask, empty", `{"maskBehavior":{}}`, `jsonencode({ message = "…" })`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := validator.StringRequest{Path: path.Root("behavior_json"), ConfigValue: types.StringValue(c.in)}
			resp := &validator.StringResponse{}
			flatBehaviorJSON{}.ValidateString(context.Background(), req, resp)
			if c.wantErr == "" {
				if resp.Diagnostics.HasError() {
					t.Fatalf("unexpected error: %v", resp.Diagnostics)
				}
				return
			}
			if !resp.Diagnostics.HasError() {
				t.Fatal("wrapped behavior was accepted")
			}
			detail := resp.Diagnostics.Errors()[0].Detail()
			if c.name == "wrapped route" {
				if strings.Contains(detail, c.wantErr) {
					t.Fatalf("message names the wrong wrapper: %s", detail)
				}
				return
			}
			if !strings.Contains(detail, c.wantErr) {
				t.Fatalf("message %q does not show the fix %s", detail, c.wantErr)
			}
		})
	}
	for _, v := range []types.String{types.StringNull(), types.StringUnknown()} {
		resp := &validator.StringResponse{}
		flatBehaviorJSON{}.ValidateString(context.Background(), validator.StringRequest{ConfigValue: v}, resp)
		if resp.Diagnostics.HasError() {
			t.Fatalf("%v must not be judged: %v", v, resp.Diagnostics)
		}
	}
}
