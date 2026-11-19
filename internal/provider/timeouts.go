// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Per-resource operation timeouts for the three code paths that poll the service.
//
// These exist because the polling deadlines used to be hardcoded at 5 minutes with no way to
// change them. Our application builds in about fifteen seconds, so we never hit it — but a caller with a
// much larger application would, and when they did the apply would fail with no recourse at all: no flag,
// no environment variable, no retry. A hard failure a user cannot work around is worse than a slow
// one they can.
//
// Hand-rolled rather than taking `terraform-plugin-framework-timeouts`, for the same reason
// `stringOneOf` and the front-door validators are hand-rolled: this provider pins a small,
// known-compatible dependency set (framework/testing/plugin-go) and does not add a module for
// something this small. The HCL shape is deliberately identical to the official one, so a config
// written against either reads the same:
//
//	timeouts {
// create = "30m"
// delete = "10m"
//	}
//
// Values are Go duration strings ("30s", "10m", "1h"), validated at PLAN time so a typo is a
// config error rather than a surprise mid-apply.

// One model per shape, not one model with optional fields. The framework requires the struct to
// match the schema object EXACTLY — a struct carrying `delete` against a schema that only declares
// `create` fails at apply with "Struct defines fields not found in object: delete". That constraint
// is welcome here: it means the type system enforces the rule that a resource must not advertise a
// timeout it does not honor.
type timeoutsCreateModel struct {
	Create types.String `tfsdk:"create"`
}

type timeoutsDeleteModel struct {
	Delete types.String `tfsdk:"delete"`
}

// timeoutsCreateSchema declares a `timeouts { create = … }` block for a resource that polls on
// create. `defaults` is quoted in the docs so the reader knows what they are overriding.
func timeoutsCreateSchema(defaults string) schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional: true,
		Attributes: map[string]schema.Attribute{
			"create": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "How long to wait for the operation to reach a terminal state, as a Go " +
					"duration (`30s`, `10m`, `1h`). Default " + defaults + ".",
				Validators: []validator.String{durationString{}},
			},
		},
		MarkdownDescription: "Operation timeouts. Raise `create` for a large application: a build scales with the " +
			"number of flows, the default is " + defaults + ", and exceeding it fails the apply.",
	}
}

// timeoutsDeleteSchema declares a `timeouts { delete = … }` block for a resource that polls on
// delete.
func timeoutsDeleteSchema(defaults string) schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional: true,
		Attributes: map[string]schema.Attribute{
			"delete": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "How long to wait for the delete to complete, as a Go duration " +
					"(`30s`, `10m`, `1h`). Default " + defaults + ".",
				Validators: []validator.String{durationString{}},
			},
		},
		MarkdownDescription: "Operation timeouts. Default for `delete` is " + defaults + ".",
	}
}

// durationString validates a Go duration at plan time.
type durationString struct{}

func (durationString) Description(context.Context) string { return "a Go duration such as 30m or 1h" }
func (d durationString) MarkdownDescription(ctx context.Context) string {
	return d.Description(ctx)
}

func (durationString) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	// Null = unset (use the default); unknown = not resolvable yet. Judging either would make
	// legitimate configs unplannable.
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	v := req.ConfigValue.ValueString()
	dur, err := time.ParseDuration(v)
	if err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid timeout",
			fmt.Sprintf("%q is not a Go duration. Use a unit suffix, e.g. %q, %q or %q.", v, "90s", "30m", "1h"))
		return
	}
	if dur <= 0 {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid timeout",
			fmt.Sprintf("%q must be positive; a zero or negative timeout would fail immediately.", v))
	}
}

// parseTimeout returns the configured duration, or fallback when unset. Unparseable and
// non-positive values fall back too: the plan-time validator has already reported them as config
// errors, and failing the apply again here would only bury that clearer diagnostic.
func parseTimeout(v types.String, fallback time.Duration) time.Duration {
	if v.IsNull() || v.IsUnknown() || v.ValueString() == "" {
		return fallback
	}
	dur, err := time.ParseDuration(v.ValueString())
	if err != nil || dur <= 0 {
		return fallback
	}
	return dur
}

func timeoutCreate(t *timeoutsCreateModel, fallback time.Duration) time.Duration {
	if t == nil {
		return fallback
	}
	return parseTimeout(t.Create, fallback)
}

func timeoutDelete(t *timeoutsDeleteModel, fallback time.Duration) time.Duration {
	if t == nil {
		return fallback
	}
	return parseTimeout(t.Delete, fallback)
}
