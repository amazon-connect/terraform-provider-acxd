// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	dsschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Per-resource workspace scoping: the thing that makes a single apply able to create a workspace and
// populate it.
//
// WHY THIS EXISTS. `workspace_id` used to live only in the provider block, which made one apply
// impossible — not by ACXD's choice but by Terraform's. Provider configuration may not depend on a
// managed resource's computed attribute, so this is a hard error, verified rather than assumed:
//
//	provider "acxd" { workspace_id = acxd_workspace.ws.id }
//	Error: Invalid ACXD provider configuration
// workspace_id is required: set `workspace_id` in the provider block ...
//
// (That message is itself a trap — the attribute WAS set, it just was not knowable yet. It has since
// been reworded.) `-target` does not help; it hides the dependency rather than removing it, and a
// data source cannot help either, since the workspace does not exist at plan time.
//
// So `workspace_id` moves onto the resources, where it is an ordinary attribute and therefore an
// ordinary dependency edge. The provider's value becomes a DEFAULT for resources that omit it.
//
// THE PRECEDENT IS `project` IN THE GOOGLE PROVIDER, and it is worth following closely because the
// shape has been load-tested for a decade: optional on every resource, inherited from the provider
// when absent, and recorded in state either way so you can always see where an object actually
// lives. Two behaviors fall out of that and both are deliberate:
//
// - Optional AND Computed. Omitted means "inherit", not "empty", and Create writes the resolved
// value back. Without Computed, state would say null and could not answer "which workspace is
// this in?" — the one question a tenancy boundary must always be able to answer.
// - RequiresReplace. There is no move-between-workspaces operation in the API, and there could not
// be a safe one: a workspace is the tenancy boundary, so changing it means a different object
// entirely. Terraform must destroy and recreate rather than PATCH.

// workspaceIDAttribute is the schema attribute added to every resource. Shared rather than copied so
// the sixteen cannot drift, which is the same reason hydration goes through one helper per resource.
func workspaceIDAttribute() schema.StringAttribute {
	return schema.StringAttribute{
		Optional: true,
		Computed: true,
		MarkdownDescription: "Workspace this resource lives in, sent as `x-workspace-id`. Defaults to " +
			"the provider's `workspace_id`; set it here to place this resource in a different " +
			"workspace, which is how one configuration can span several — including a workspace " +
			"created by `acxd_workspace` **in the same apply**.\n\n" +
			"**Changing this forces replacement.** The API has no move-between-workspaces operation, " +
			"and a workspace is the tenancy boundary, so a different workspace means a different " +
			"object. Terraform destroys and recreates rather than updating in place.",
		PlanModifiers: []planmodifier.String{
			// RequiresReplace before UseStateForUnknown: an explicit change must be seen as a
			// replacement, while an omitted value must keep the workspace already recorded in state
			// instead of showing "known after apply" on every plan forever.
			stringplanmodifier.RequiresReplace(),
			stringplanmodifier.UseStateForUnknown(),
		},
	}
}

// teamLevelWorkspaceIDAttribute is `workspace_id` for the resources that live at the account rather than
// in a workspace: acxd_role and acxd_programmatic_user. For them the attribute does not place the
// object anywhere; it only chooses the `x-workspace-id` header their requests carry. So changing it is
// not a replacement, and Update records it without an API call.
//
// It still matters. A token scoped to one workspace, such as a least-privilege plan token, is refused
// with `401` on any request that carries no `x-workspace-id` (reported by the accelerator's CI plan,
// 2026-12-19), and with neither this nor the provider's `workspace_id` set, none is sent. Forcing a
// replacement just to add the header made the fix a role or user swap.
func teamLevelWorkspaceIDAttribute(what string) schema.StringAttribute {
	return schema.StringAttribute{
		Optional: true,
		Computed: true,
		MarkdownDescription: "Workspace whose id this " + what + "'s requests carry as `x-workspace-id`. Defaults to " +
			"the provider's `workspace_id`. A " + what + " belongs to the account, not to a workspace, so this does " +
			"not place it anywhere, and changing it updates state in place with no API call.\n\n" +
			"Set it when plans run with a token scoped to one workspace, such as a least-privilege plan token. " +
			"Such a token is refused with `401` on any request that carries no `x-workspace-id`, and with " +
			"neither this nor the provider's `workspace_id` set, none is sent.",
		PlanModifiers: []planmodifier.String{
			stringplanmodifier.UseStateForUnknown(),
		},
	}
}

// workspaceIDDataSourceAttribute is the read-only counterpart. Optional, never Computed: a data
// source has no state to inherit into, so an omitted value simply means "the provider's workspace".
func workspaceIDDataSourceAttribute() dsschema.StringAttribute {
	return dsschema.StringAttribute{
		Optional: true,
		MarkdownDescription: "Workspace to read from, sent as `x-workspace-id`. Defaults to the " +
			"provider's `workspace_id`.",
	}
}

// scopedClient returns the client this resource's requests must go through: its own workspace when it
// declares one, the provider's otherwise.
//
// Unknown counts as "not declared". During the plan that creates a workspace, a dependent resource's
// workspace_id is unknown, and no request is made at plan time — by apply it is resolved. Treating
// unknown as "inherit" rather than as an error is what keeps the one-apply path working.
func scopedClient(base *client.Client, ws types.String) *client.Client {
	if base == nil || ws.IsNull() || ws.IsUnknown() || ws.ValueString() == "" {
		return base
	}
	return base.ForWorkspace(ws.ValueString())
}

// resolveWorkspaceID returns the value to write into state: the resource's own if it declared one,
// otherwise the provider's, resolved so that state always records where the object actually is.
//
// Returns null only when neither exists, which Do() then rejects with a message naming both places
// the value can come from. Writing null rather than "" matters: a Computed attribute left unknown
// fails the apply with "provider produced inconsistent result after apply".
func resolveWorkspaceID(base *client.Client, ws types.String) types.String {
	if !ws.IsNull() && !ws.IsUnknown() && ws.ValueString() != "" {
		return ws
	}
	if base != nil && base.WorkspaceID() != "" {
		return types.StringValue(base.WorkspaceID())
	}
	return types.StringNull()
}
