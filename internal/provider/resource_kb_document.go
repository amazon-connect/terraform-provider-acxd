// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

// kbDocumentResource manages a knowledge-base document REGISTRATION.
//
// Hand-modeled from the Smithy model (knowledgeBaseDocuments.smithy) rather than from observed traffic.
// Exercised live: TestAccKBDocument drives create → empty-plan
// against the service, standing up its own throwaway `documents`-type knowledge base because
// the example-insurance application uses an `articles` KB. There is no import step — this domain
// has no GET-by-id route at all, which is also why its read collapses every failure into
// existsUnknown (see Read).
//
// Scope note: PutKnowledgeBaseDocument only *registers* the document and hands
// back a pre-signed S3 POST (url + form fields). Terraform manages the
// registration + its metadata; pushing the bytes is a separate step the operator
// (or a local-exec / null_resource) performs with the exported `upload_url` and
// `upload_fields_json`. That is why a freshly created document reports
// `upload_status = "PENDING"`.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type kbDocumentResource struct{ c *client.Client }

func NewKBDocumentResource() resource.Resource { return &kbDocumentResource{} }

type kbDocumentModel struct {
	ID              types.String `tfsdk:"id"`
	WorkspaceID     types.String `tfsdk:"workspace_id"`
	KnowledgeBaseID types.String `tfsdk:"knowledge_base_id"`
	DocumentID      types.String `tfsdk:"document_id"`
	ContentType     types.String `tfsdk:"content_type"`
	MetadataJSON    types.String `tfsdk:"customer_metadata_json"`
	UploadStatus    types.String `tfsdk:"upload_status"`
	UploadURL       types.String `tfsdk:"upload_url"`
	UploadFields    types.String `tfsdk:"upload_fields_json"`
	CreatedAt       types.String `tfsdk:"created_at"`
	UpdatedAt       types.String `tfsdk:"updated_at"`
}

func (r *kbDocumentResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_knowledge_base_document"
}

func (r *kbDocumentResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A knowledge base document registration (sub-resource of a KB). Import id is `knowledgeBaseId/documentId`. " +
			"Terraform manages the registration and its metadata; upload the bytes yourself with `upload_url`+`upload_fields_json`.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Composite id `knowledge_base_id/document_id`.",
				// Deterministic from the two ids: keep the known state value, otherwise a
				// bare Computed id re-plans as "known after apply" forever (same phantom
				// diff fixed on acxd_flow / acxd_data_request).
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"knowledge_base_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Parent KB UUID (e.g. `acxd_knowledge_base.kb.id`). ForceNew — a document lives under one KB.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"document_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Caller-supplied document id (max 255 chars); it is the S3 object key. ForceNew.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"content_type": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "MIME type of the document (e.g. `application/pdf`). Must match the `Content-Type` used for the actual upload.",
			},
			"customer_metadata_json": schema.StringAttribute{
				Optional: true,
				// `customerMetadata` is a Smithy `Document` — a genuinely open shape — so
				// it stays a JSON passthrough rather than being hand-modeled.
				MarkdownDescription: "Free-form customer metadata as a JSON object. The service does not constrain its shape.",
				PlanModifiers:       []planmodifier.String{jsonSemanticEquality{}},
			},
			"upload_status": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "`PENDING` | `UPLOADED` | `DELETED`. A newly registered document is `PENDING` until the bytes are POSTed.",
			},
			"upload_url": schema.StringAttribute{
				Computed: true,
				// A pre-signed S3 POST url is a bearer credential for writing into the KB
				// bucket. Sensitive keeps it out of CLI output (state still holds it in
				// cleartext — use an encrypted backend), matching webhook_json/fields_json.
				Sensitive:           true,
				MarkdownDescription: "Pre-signed upload URL returned by the last write. Short-lived and re-issued on every create/update. Sensitive: it authorizes a write.",
			},
			"upload_fields_json": schema.StringAttribute{
				Computed:            true,
				Sensitive:           true,
				MarkdownDescription: "Pre-signed POST form fields as JSON (policy + signature). Sensitive: it authorizes a write.",
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Server creation timestamp, as reported by ListKnowledgeBaseDocuments.",
			},
			"updated_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Server timestamp of the document's last change, as reported by ListKnowledgeBaseDocuments. Read-only. Null when the service does not report it.",
			},
		},
	}
}

func (r *kbDocumentResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

func (r *kbDocumentResource) collection(m *kbDocumentModel) string {
	return "/sdk/knowledge-bases/" + m.KnowledgeBaseID.ValueString() + "/documents"
}

func (r *kbDocumentResource) itemPath(m *kbDocumentModel) string {
	return r.collection(m) + "/" + m.DocumentID.ValueString()
}

func (m *kbDocumentModel) body() (map[string]any, error) {
	out := map[string]any{"contentType": m.ContentType.ValueString()}
	if !m.MetadataJSON.IsNull() && m.MetadataJSON.ValueString() != "" {
		md, err := mergeJSON(m.MetadataJSON.ValueString())
		if err != nil {
			return nil, fmt.Errorf("customer_metadata_json is not a valid JSON object: %w", err)
		}
		out["customerMetadata"] = md
	}
	return out, nil
}

// put registers (or re-registers) the document. PutKnowledgeBaseDocument is
// @idempotent, so Create and Update share it. prior is the zero model on a create.
func (r *kbDocumentResource) put(ctx context.Context, m *kbDocumentModel, prior kbDocumentModel) error {
	body, err := m.body()
	if err != nil {
		return err
	}
	// A PUT without customerMetadata keeps it, and null is ignored; `{}` is what clears it.
	if _, set := body["customerMetadata"]; !set && prior.MetadataJSON.ValueString() != "" {
		body["customerMetadata"] = map[string]any{}
	}
	res, err := scopedClient(r.c, m.WorkspaceID).Do(ctx, "PUT", r.itemPath(m), body)
	if err != nil {
		return err
	}
	m.ID = types.StringValue(m.KnowledgeBaseID.ValueString() + "/" + m.DocumentID.ValueString())
	m.UploadURL = sdkString(res.Body["url"])
	m.UploadFields = sdkJSONString(res.Body["fields"])
	return nil
}

// WHY THE resolveWorkspaceID CALLS HERE LOOK HAND-PLACED. Every other resource resolves the effective
// workspace once, from a `c := scopedClient(...)` local at the top of each CRUD method. This one does
// not have that local: its requests go through put/findInList/itemPath helpers that scope themselves
// from the model, so a mechanical pass that keyed on the local skipped this file entirely — it scoped
// Delete (which does have one) and nothing else.
//
// The cost was a real bug, caught by the acceptance suite and not by any unit test: `workspace_id`
// stayed UNKNOWN through apply, and the framework rejects that outright —
// "Provider returned invalid result object after apply ... All values must be known after apply, so
// this is always a bug in the provider". TestEveryResourceResolvesWorkspaceID now fails if any state
// write here loses the resolve again.

func (r *kbDocumentResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m kbDocumentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.put(ctx, &m, kbDocumentModel{}); err != nil {
		resp.Diagnostics.AddError("Create knowledge_base_document failed", err.Error())
		return
	}
	// Every Computed attribute must be resolved before the state write, or the
	// framework rejects the apply ("Provider returned invalid result object after
	// apply"). Registration precedes the byte upload, hence PENDING.
	m.UploadStatus = types.StringValue("PENDING")
	m.CreatedAt = types.StringNull()
	m.UpdatedAt = types.StringNull()
	// Pick up the server-reported status/timestamp when the listing already shows the
	// document; best-effort, never fatal (the registration itself succeeded).
	if lr := r.findInList(ctx, &m); lr.found == existsYes {
		applyDocumentSummary(&m, lr.item)
	}
	m.WorkspaceID = resolveWorkspaceID(scopedClient(r.c, m.WorkspaceID), m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// Read uses LIST-and-filter, not GET-by-id: GetKnowledgeBaseDocument returns only a
// freshly minted pre-signed DOWNLOAD url (no attributes), so it would churn state on
// every refresh while telling us nothing. The listing carries uploadStatus,
// contentType, customerMetadata and createdAt.
func (r *kbDocumentResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m kbDocumentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	lr := r.findInList(ctx, &m)
	switch lr.found {
	case existsNo:
		resp.State.RemoveResource(ctx)
		return
	case existsUnknown:
		// LIST is the ONLY read this resource has, so its failure is the whole read. One
		// cause has to be split out before the rest: a rejected credential is not an
		// inconclusive read of a document, it is the provider being unable to read anything,
		// and answering that with a warning leaves the plan reporting "No changes".
		if lr.authDenied() {
			authDenialError(&resp.Diagnostics, "knowledge_base_document "+m.DocumentID.ValueString(), lr.err)
			return
		}
		// Everything else is genuinely inconclusive, so we cannot tell whether the document
		// is gone. PRESERVE STATE — never infer deletion from an inconclusive check (the
		// lesson the context-attributes outage taught us; see the `existence` tri-state in
		// refresh_helpers.go and the outage note in resource_context_variable.go Read).
		degradedReadWarning(&resp.Diagnostics,
			"knowledge_base_document "+m.DocumentID.ValueString(), nil, lr)
		m.WorkspaceID = resolveWorkspaceID(scopedClient(r.c, m.WorkspaceID), m.WorkspaceID)
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
		return
	}
	sum := lr.item
	// uploadStatus DELETED is an authoritative "it's gone" (the record lingers as a
	// tombstone), unlike a failed check — so drop it from state and let the next apply
	// re-register. Re-registering only mints a new upload URL; it destroys nothing.
	if st, _ := sum["uploadStatus"].(string); st == "DELETED" {
		resp.State.RemoveResource(ctx)
		return
	}
	m.ID = types.StringValue(m.KnowledgeBaseID.ValueString() + "/" + m.DocumentID.ValueString())
	applyDocumentSummary(&m, sum)
	// REFRESHED UNCONDITIONALLY, which is a fix rather than a style choice. These two used to be
	// hydrated only `if m.ContentType.IsNull() || … == ""`, on the reasoning that an IMPORT starts with
	// no config and would otherwise show a spurious first diff. True — but that branch was also the
	// ONLY refresh, so in the steady state, where a value is present, neither attribute was ever
	// re-read. An edit made in the console was invisible and `terraform plan` said "No changes".
	// Caught by TestAccExternalDrift/acxd_knowledge_base_document.
	//
	// refreshOptionalString serves both purposes at once: a null prior takes the server's value (the
	// import case), and a set prior also takes it (the drift case). refreshDeclaredJSON does the same
	// for the metadata blob while projecting onto the keys the config declares, so server-added
	// defaults still cannot manufacture a permanent diff.
	m.ContentType = refreshOptionalString(m.ContentType, sum["contentType"])
	if m.MetadataJSON.IsNull() || m.MetadataJSON.ValueString() == "" {
		// Import: take it verbatim. An empty object is what clearing it leaves behind, and means unset.
		if md, ok := sum["customerMetadata"].(map[string]any); !ok || len(md) > 0 {
			m.MetadataJSON = sdkJSONString(sum["customerMetadata"])
		}
	} else {
		m.MetadataJSON = refreshDeclaredJSON(m.MetadataJSON, sum["customerMetadata"])
	}
	// upload_url / upload_fields_json are write-time artifacts: an imported document has
	// none, and Computed-null is the honest answer (a new apply re-issues them).
	if m.UploadURL.IsUnknown() {
		m.UploadURL = types.StringNull()
	}
	if m.UploadFields.IsUnknown() {
		m.UploadFields = types.StringNull()
	}
	m.WorkspaceID = resolveWorkspaceID(scopedClient(r.c, m.WorkspaceID), m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *kbDocumentResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m kbDocumentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var prior kbDocumentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.put(ctx, &m, prior); err != nil {
		resp.Diagnostics.AddError("Update knowledge_base_document failed", err.Error())
		return
	}
	// Carry the prior Computed values forward: they're UNKNOWN in the plan and the
	// framework refuses an unknown value after apply.
	m.UploadStatus = prior.UploadStatus
	m.CreatedAt = prior.CreatedAt
	m.UpdatedAt = prior.UpdatedAt
	if m.UpdatedAt.IsUnknown() {
		m.UpdatedAt = types.StringNull()
	}
	if m.UploadStatus.IsNull() || m.UploadStatus.IsUnknown() {
		m.UploadStatus = types.StringValue("PENDING")
	}
	if lr := r.findInList(ctx, &m); lr.found == existsYes {
		applyDocumentSummary(&m, lr.item)
	}
	m.WorkspaceID = resolveWorkspaceID(scopedClient(r.c, m.WorkspaceID), m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *kbDocumentResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m kbDocumentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	if res, err := c.Do(ctx, "DELETE", r.itemPath(&m), nil); err != nil {
		if res == nil || res.Status != 404 {
			resp.Diagnostics.AddError("Delete knowledge_base_document failed", err.Error())
		}
	}
}

// ImportState accepts `knowledgeBaseId/documentId`. Split on the FIRST slash only:
// the KB id is a UUID (never contains one) while a documentId is an S3 key that
// legitimately can (`manuals/2026/policy.pdf`).
func (r *kbDocumentResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	kbID, docID, ok := strings.Cut(req.ID, "/")
	if !ok || kbID == "" || docID == "" {
		resp.Diagnostics.AddError(
			"Invalid import id",
			"Expected \"knowledgeBaseId/documentId\" (e.g. \"3f1c…-…/manuals/policy.pdf\"), got "+req.ID)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("knowledge_base_id"), kbID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("document_id"), docID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
}

// findInList locates the document in the KB's listing. The existence tri-state lets Read
// distinguish "absent" from "couldn't tell".
//
// It returns the failure as well, which matters more here than anywhere else: this domain has
// no GET-by-id read at all, so LIST is the only read there is. Collapsing every error into
// existsUnknown made a 401, a 500 and a refused connection produce the same unactionable
// warning, and hid the one case that is not inconclusive at all — a rejected credential.
func (r *kbDocumentResource) findInList(ctx context.Context, m *kbDocumentModel) listResult {
	res, err := scopedClient(r.c, m.WorkspaceID).Do(ctx, "GET", r.collection(m), nil)
	if err != nil {
		return listResult{found: existsUnknown, res: res, err: err}
	}
	if res == nil {
		return listResult{found: existsUnknown,
			err: fmt.Errorf("GET %s returned neither a response nor an error", r.collection(m))}
	}
	items, ok := res.Body["items"].([]any)
	if !ok {
		return listResult{found: existsUnknown, res: res, // unexpected shape — inconclusive, not "absent"
			err: fmt.Errorf("GET %s → %d: response carried no \"items\" array", r.collection(m), res.Status)}
	}
	for _, it := range items {
		sum, ok := it.(map[string]any)
		if !ok {
			continue
		}
		if id, _ := sum["documentId"].(string); id == m.DocumentID.ValueString() {
			return listResult{found: existsYes, item: sum}
		}
	}
	return listResult{found: existsNo}
}

// applyDocumentSummary refreshes the server-owned (Computed) attributes from a list summary.
func applyDocumentSummary(m *kbDocumentModel, sum map[string]any) {
	if st, _ := sum["uploadStatus"].(string); st != "" {
		m.UploadStatus = types.StringValue(st)
	}
	// The documents LIST used to return raw storage records, timestamps named `createdTimestamp` and
	// `lastUpdatedTimestamp` (verified live 2026-09-13). A service fix renamed
	// them to the model's `createdAt` and `updatedAt`: live in ca-central-1 since 2026-12-15, in all
	// nine Regions since 2026-12-16, verified live 2026-12-16. Read the model names first and keep the
	// old ones as a fallback for a Region or endpoint still on the old shape. `updatedAt` joined
	// KnowledgeBaseDocumentSummary in public SDK v0.8.0.
	if ts := sdkTimestampToString(firstStringAny(sum, "createdAt", "createdTimestamp")); !ts.IsNull() {
		m.CreatedAt = ts
	}
	if ts := sdkTimestampToString(firstStringAny(sum, "updatedAt", "lastUpdatedTimestamp")); !ts.IsNull() {
		m.UpdatedAt = ts
	}
}

// --- shared helpers for the Smithy-modeled resources ------------------------

// sdkJSONString re-marshals a decoded Smithy `Document` (or any nested value) back
// into a JSON string for a passthrough attribute. Absent/null → StringNull, so a
// Computed attribute is *resolved* (the framework rejects unknown after apply) and
// an Optional one stays absent rather than becoming a literal "null" diff.
func sdkJSONString(v any) types.String {
	if v == nil {
		return types.StringNull()
	}
	b, err := json.Marshal(v)
	if err != nil {
		return types.StringNull()
	}
	return types.StringValue(string(b))
}

// sdkTimestampToString renders a Smithy Timestamp as RFC-3339. The SDK is
// inconsistent about the wire form — some ops return an ISO-8601 string, others
// epoch seconds as a JSON number (Smithy's default for timestamps) — so accept both
// and keep one stable representation in state, otherwise a refresh flips the value
// back and forth and shows a diff on an unchanged resource.
func sdkTimestampToString(v any) types.String {
	switch t := v.(type) {
	case string:
		if t == "" {
			return types.StringNull()
		}
		return types.StringValue(t)
	case float64:
		sec, frac := int64(t), t-float64(int64(t))
		return types.StringValue(time.Unix(sec, int64(frac*1e9)).UTC().Format(time.RFC3339))
	case json.Number:
		if f, err := t.Float64(); err == nil {
			return sdkTimestampToString(f)
		}
		return types.StringValue(t.String())
	default:
		return types.StringNull()
	}
}

// sdkString returns a decoded JSON string, or StringNull when absent/empty/not a string.
func sdkString(v any) types.String {
	if s, ok := v.(string); ok && s != "" {
		return types.StringValue(s)
	}
	return types.StringNull()
}
