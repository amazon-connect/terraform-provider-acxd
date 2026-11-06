// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

// The polling deadlines were hardcoded at 5 minutes with no way to raise them, which made an
// oversized build an unrecoverable apply failure. These lock the resolution rules, including the
// ones that matter when a user gets it wrong.
func TestResolveTimeout(t *testing.T) {
	const fallback = 5 * time.Minute

	cases := []struct {
		name string
		in   *timeoutsCreateModel
		want time.Duration
	}{
		{"no timeouts block at all", nil, fallback},
		{"block present but empty", &timeoutsCreateModel{Create: types.StringNull()}, fallback},
		{"empty string", &timeoutsCreateModel{Create: types.StringValue("")}, fallback},
		{"configured value wins", &timeoutsCreateModel{Create: types.StringValue("30m")}, 30 * time.Minute},
		{"seconds", &timeoutsCreateModel{Create: types.StringValue("90s")}, 90 * time.Second},
		{"hours", &timeoutsCreateModel{Create: types.StringValue("2h")}, 2 * time.Hour},
		// Unparseable and non-positive values fall back rather than failing the apply: the
		// plan-time validator has already reported them, and erroring again here would bury
		// that diagnostic under a less useful one.
		{"garbage falls back", &timeoutsCreateModel{Create: types.StringValue("soon")}, fallback},
		{"no unit falls back", &timeoutsCreateModel{Create: types.StringValue("30")}, fallback},
		{"zero falls back", &timeoutsCreateModel{Create: types.StringValue("0s")}, fallback},
		{"negative falls back", &timeoutsCreateModel{Create: types.StringValue("-5m")}, fallback},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := timeoutCreate(c.in, fallback); got != c.want {
				t.Errorf("timeoutCreate = %v, want %v", got, c.want)
			}
		})
	}

	t.Run("delete resolves from its own model", func(t *testing.T) {
		if got := timeoutDelete(&timeoutsDeleteModel{Delete: types.StringValue("1m")}, fallback); got != time.Minute {
			t.Errorf("delete = %v, want 1m", got)
		}
		// A resource that polls only on delete must not accept a `create` knob it would ignore;
		// the separate model types are what make that a compile-time guarantee.
		if got := timeoutDelete(nil, fallback); got != fallback {
			t.Errorf("nil delete model = %v, want the fallback", got)
		}
	})
}

// The retry must fire for the "exceeded the limit" 500 and for nothing else: retrying a genuine
// validation failure four times just makes a fast, clear error slow.
func TestIsLimitExceeded500(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"the conversationTrees 500", errTest(`500: {"message":"exceeded the limit of conversationTrees items"}`), true},
		{"the intents variant", errTest(`500: {"message":"exceeded the limit of intents items"}`), true},
		// slot types hit the same limit under a third name; a flow-only match missed this and
		// the first parallel apply failed on it.
		{"the slots variant", errTest(`500: {"message":"exceeded the limit of slots items"}`), true},
		{"a bad flow id must NOT retry", errTest(`400: {"message":"flowId is not in the expected format."}`), false},
		{"a bad node map must NOT retry", errTest(`400: {"message":"nodes is not in the expected format."}`), false},
		{"a conflict must NOT retry", errTest(`409: {"message":"ConflictException"}`), false},
		{"an unrelated limit must NOT retry", errTest(`500: {"message":"exceeded the limit of deployments items"}`), false},
		{"nil", nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := isLimitExceeded500(c.err); got != c.want {
				t.Errorf("isLimitExceeded500 = %v, want %v", got, c.want)
			}
		})
	}
}
