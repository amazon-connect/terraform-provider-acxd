// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"sort"
	"strconv"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// rolePermissionsDataSource reads the catalogue of permission ids `acxd_role` accepts.
//
// WHY IT EXISTS: without it there was no way to discover a valid `permission_id` from Terraform, and
// `acxd_role.permissions[].permission_id`'s own description used to point at this data source before it
// was built — the docs promised something that did not exist. About 200 values on the account tested, none of
// them guessable.
//
// THESE ARE NOT IAM ACTIONS, which is the single most common misreading. `ds:*` ids are ACXD's own
// permission strings, evaluated by ACXD's policy evaluator; nothing here reaches IAM, appears in an
// IAM policy, or is scopable by an SCP. The `ds:` prefix predates the AWS-ification.
//
// TWO NAMINGS (live, 2026-10). The role API reads permissions back with SDK-facing ids (`ds:*Flow`,
// `ds:*Application*`, `ds:*DataRequest`, …) while this catalogue still returns the older internal ids
// (`ds:*Tree`/`ds:*Intent`, `ds:*Bot`, `ds:*Variable`, …). See acxd_role's permission_id description.
//
// TWO WIRE-SHAPE ODDITIES, both handled here and both worth reporting upstream.
//
// 1. `categories` IS UNDECLARED. The model says:
//
//	structure GetRolePermissionsResponse {
//
// @required
// permissions: Document
//
//	}
//
// but the service returns `{"categories": …, "permissions": …}`. A generated SDK client binds members
// by name, so it would silently drop `categories` entirely. This provider reads the raw body, so it
// can expose it — but the model should declare it.
//
// 2. BOTH ARE OBJECTS KEYED BY STRINGIFIED INTEGERS, not arrays:
//
//	"permissions": {"0": {...}, "1": {...}, …, "196": {...}}
//
// That is a list serialised as a map. `permissions` is typed `Document`, so nothing is technically
// violated, but it means no consumer can treat it as the list it plainly is. Note the model already
// has `RolePermissionList` for a role's OWN permissions and the catalogue reuses neither it nor
// `RolePermission`.
//
// Both shapes are accepted below — numeric-keyed object and real array — so that this data source
// keeps working if the service is fixed. That is not defensive clutter: the fix is the outcome we are
// asking for, and it should not break the provider when it lands.
type rolePermissionsDataSource struct{ c *client.Client }

// NewRolePermissionsDataSource returns the data.acxd_role_permissions factory.
func NewRolePermissionsDataSource() datasource.DataSource { return &rolePermissionsDataSource{} }

type rolePermissionEntryModel struct {
	PermissionID  types.String `tfsdk:"permission_id"`
	Name          types.String `tfsdk:"name"`
	Description   types.String `tfsdk:"description"`
	CategoryID    types.String `tfsdk:"category_id"`
	SubcategoryID types.String `tfsdk:"subcategory_id"`
}

type roleCategoryEntryModel struct {
	CategoryID  types.String `tfsdk:"category_id"`
	Name        types.String `tfsdk:"name"`
	Description types.String `tfsdk:"description"`
}

type rolePermissionsDataSourceModel struct {
	WorkspaceID types.String `tfsdk:"workspace_id"`
	ID          types.String `tfsdk:"id"`
	Type        types.String `tfsdk:"type"`

	PermissionIDs []types.String             `tfsdk:"permission_ids"`
	Permissions   []rolePermissionEntryModel `tfsdk:"permissions"`
	Categories    []roleCategoryEntryModel   `tfsdk:"categories"`
}

func (d *rolePermissionsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_role_permissions"
}

func (d *rolePermissionsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The catalogue of permission ids for `acxd_role.permissions[].permission_id`, " +
			"about 200 values for `studio`, none of them guessable.\n\n" +
			"**These are not IAM actions.** `ds:*` strings are ACXD's own permission identifiers, evaluated by " +
			"ACXD; they never reach IAM and cannot be scoped by an IAM policy or SCP.\n\n" +
			"**As of 2026-10 this catalogue still lists the service's older ids** for flows, applications, " +
			"data requests, slot types, modalities and live sync scripts (`ds:CreateTree`, `ds:CreateBot`, " +
			"`ds:CreateVariable`, …). `acxd_role` must use the newer ids the role API returns " +
			"(`ds:CreateFlow`, `ds:CreateApplication`, `ds:CreateDataRequest`, …); the mapping is in " +
			"`acxd_role`'s documentation. Ids outside those families, such as `ds:ViewAnalytics` or " +
			"`ds:CreateKnowledgeBase`, are the same in both.\n\n" +
			"**The catalogue does not say which permissions depend on others** — entries carry only id, " +
			"name, description and category. The service enforces dependencies when a role is used, not " +
			"when it is created; see `acxd_role`.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "`role-permissions-<type>`. Present because Terraform expects data sources to have an `id`.",
			},
			"type": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "Which product surface to list, defaulting to `studio`. **`voicecompass` and " +
					"`voiceinsights` are declared in the model but rejected by this operation** with " +
					"`must be equal to one of the allowed values` — even though " +
					"`acxd_role` will happily create a role of either type, so the inconsistency is the " +
					"service's. `studio` is the only value that returns a catalogue today.",
				Validators: []validator.String{stringOneOf(roleTypes...)},
			},
			"permission_ids": schema.ListAttribute{
				Computed:    true,
				ElementType: types.StringType,
				MarkdownDescription: "Just the ids, sorted, for membership checks — " +
					"`contains(data.acxd_role_permissions.all.permission_ids, \"ds:CreateFlow\")`.",
			},
			"permissions": schema.ListNestedAttribute{
				Computed: true,
				MarkdownDescription: "Every permission, in the order the service returned it. `name` and " +
					"`description` are the console's own wording, which is the best available documentation for " +
					"what a permission actually grants.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"permission_id": schema.StringAttribute{Computed: true, MarkdownDescription: "The permission id, e.g. `ds:ViewAnalytics`. For the renamed families, `acxd_role` takes the newer id; see the data source description."},
						"name":          schema.StringAttribute{Computed: true, MarkdownDescription: "Human label, e.g. `Create Intent`."},
						"description":   schema.StringAttribute{Computed: true, MarkdownDescription: "What it grants, e.g. `Grants permission to create an intent`."},
						"category_id": schema.StringAttribute{Computed: true,
							MarkdownDescription: "Grouping id, joinable to `categories[].category_id`. **Casing is " +
								"not consistent** — `knowledgebases` is all lower-case while its siblings are " +
								"`knowledgebaseArticles` and `knowledgebaseDocuments`, and there is both `contextatt` " +
								"and `conversationTests`. Filter against `categories` rather than guessing: a wrong id " +
								"yields an empty list with no error."},
						"subcategory_id": schema.StringAttribute{Computed: true, MarkdownDescription: "Sub-grouping, typically `read` or `write`."},
					},
				},
			},
			"categories": schema.ListNestedAttribute{
				Computed: true,
				MarkdownDescription: "The category descriptions, in service order. **The SDK model does not " +
					"declare this field** — `GetRolePermissionsResponse` has only `permissions` — so a generated " +
					"client would drop it. It is surfaced here because it is the only place the grouping is " +
					"explained.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"category_id": schema.StringAttribute{Computed: true, MarkdownDescription: "Category id, e.g. `intents`."},
						"name":        schema.StringAttribute{Computed: true, MarkdownDescription: "Human label, e.g. `Intents`."},
						"description": schema.StringAttribute{Computed: true, MarkdownDescription: "What the category covers."},
					},
				},
			},
		},
	}
}

func (d *rolePermissionsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

// indexedEntries normalises the wire shape into a slice.
//
// Accepts BOTH forms, because the service returns the first and should return the second:
//
//	{"0": {...}, "1": {...}} numeric-keyed object — what it actually sends
//	[{...}, {...}] a real JSON array — what a list ought to look like
//
// The keys of the object form are sorted NUMERICALLY, not lexically: string ordering would put "10"
// before "2" and silently scramble the catalogue.
func indexedEntries(v any) []map[string]any {
	switch t := v.(type) {
	case []any:
		out := make([]map[string]any, 0, len(t))
		for _, e := range t {
			if m, ok := e.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			ni, erri := strconv.Atoi(keys[i])
			nj, errj := strconv.Atoi(keys[j])
			if erri == nil && errj == nil {
				return ni < nj
			}
			return keys[i] < keys[j] // non-numeric keys: lexical, so ordering stays deterministic
		})
		out := make([]map[string]any, 0, len(keys))
		for _, k := range keys {
			if m, ok := t[k].(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

func (d *rolePermissionsDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m rolePermissionsDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// `type` is a REQUIRED query parameter — omitting it is a 400
	// (`#/required: must have required property 'type'`), not an unfiltered listing. Defaulting here
	// rather than making the attribute Required keeps the common case a bare data-source block.
	roleType := "studio"
	if v, ok := configuredString(m.Type); ok {
		roleType = v
	}

	c := scopedClient(d.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", "/sdk/roles/permissions?type="+roleType, nil)
	if err != nil {
		// A data source errors rather than degrading: it has no prior state to protect, and
		// interpolating an empty catalogue into a role definition would silently grant nothing.
		resp.Diagnostics.AddError("Read acxd_role_permissions data source failed",
			fmt.Sprintf("GET /sdk/roles/permissions?type=%s: %v\n\n"+
				"Only `studio` returns a catalogue today; `voicecompass` and `voiceinsights` are declared "+
				"in the model but rejected by this operation.", roleType, err))
		return
	}
	if res == nil {
		resp.Diagnostics.AddError("Read acxd_role_permissions data source failed",
			"the request returned neither a response nor an error")
		return
	}

	// Empty, non-nil throughout: an empty result must be [] so `length()` and `contains()` work
	// instead of erroring on a null.
	perms := make([]rolePermissionEntryModel, 0)
	ids := make([]types.String, 0)
	for _, e := range indexedEntries(res.Body["permissions"]) {
		id, _ := e["permissionId"].(string)
		if id == "" {
			continue // nothing a config could reference
		}
		perms = append(perms, rolePermissionEntryModel{
			PermissionID:  types.StringValue(id),
			Name:          dsString(e, "name"),
			Description:   dsString(e, "description"),
			CategoryID:    dsString(e, "categoryId"),
			SubcategoryID: dsString(e, "subcategoryId"),
		})
		ids = append(ids, types.StringValue(id))
	}
	if len(perms) == 0 {
		resp.Diagnostics.AddError("Read acxd_role_permissions returned no permissions",
			fmt.Sprintf("GET /sdk/roles/permissions?type=%s succeeded but yielded no usable entries. "+
				"Rather than hand back an empty catalogue — which would make every membership check "+
				"silently false — this is reported as an error. The response's `permissions` field may have "+
				"changed shape; this provider accepts both a numeric-keyed object and a JSON array.",
				roleType))
		return
	}

	cats := make([]roleCategoryEntryModel, 0)
	for _, e := range indexedEntries(res.Body["categories"]) {
		cid, _ := e["categoryId"].(string)
		if cid == "" {
			continue
		}
		cats = append(cats, roleCategoryEntryModel{
			CategoryID:  types.StringValue(cid),
			Name:        dsString(e, "name"),
			Description: dsString(e, "description"),
		})
	}

	// Ids sorted for a stable, greppable membership list; `permissions` deliberately keeps the
	// service's order, which groups by category and is more readable in a plan.
	sort.Slice(ids, func(i, j int) bool { return ids[i].ValueString() < ids[j].ValueString() })

	m.ID = types.StringValue("role-permissions-" + roleType)
	m.PermissionIDs = ids
	m.Permissions = perms
	m.Categories = cats
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
