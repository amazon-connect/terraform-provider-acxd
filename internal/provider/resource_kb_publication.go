// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

// kbPublicationResource publishes a knowledge base, which is what makes its content searchable.
//
// WHY THIS MATTERS MORE THAN IT LOOKS. Creating a knowledge base and filling it with articles does not
// make it usable: `PublishKnowledgeBase` is documented as triggering indexing, and until it runs the
// content is not live. So a configuration with `acxd_knowledge_base` and
// `acxd_knowledge_base_article` alone builds something that looks complete and answers nothing. This
// resource is the KB's equivalent of `acxd_application_build` plus `acxd_application_deployment`.
//
// THE PRECONDITION THAT COSTS AN HOUR IF NOBODY WRITES IT DOWN: the knowledge base must have a
// language configured. Measured across three attempts:
//
//	KB with no mainLanguageCode/languageCodes, one article  -> publish 201, publication ends `failed`
//	same, waiting for creationStatus SUCCEEDED first        -> publish 201, publication ends `failed`
//	KB with mainLanguageCode + languageCodes                -> publish 201, publication ends `published`
//
// The failure is ASYNCHRONOUS and carries no detail — the publication record has exactly
// deploymentId, knowledgeBaseId, status, version, updatedBy, so `status: failed` is the whole
// diagnosis. Two of those three probes looked like a broken service until the third one worked, which
// is why Create translates a `failed` into an error that names the likely cause rather than passing
// the bare status through.
//
// IMMUTABLE, LIKE A BUILD. The model has no Update and no Delete for a publication, so every attribute
// is ForceNew and `content_hash` is the republish trigger — the same shape, and the same reasoning, as
// `acxd_application_build`.

import (
	"context"
	"fmt"
	"time"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"strings"
)

type kbPublicationModel struct {
	ID              types.String `tfsdk:"id"`
	WorkspaceID     types.String `tfsdk:"workspace_id"`
	KnowledgeBaseID types.String `tfsdk:"knowledge_base_id"`
	DeploymentID    types.String `tfsdk:"deployment_id"`
	ContentHash     types.String `tfsdk:"content_hash"`
	Version         types.String `tfsdk:"version"`
	Description     types.String `tfsdk:"description"`
	Status          types.String `tfsdk:"status"`

	Timeouts *timeoutsCreateModel `tfsdk:"timeouts"`
}

type kbPublicationResource struct{ c *client.Client }

// NewKBPublicationResource returns the acxd_knowledge_base_publication factory.
func NewKBPublicationResource() resource.Resource { return &kbPublicationResource{} }

func (r *kbPublicationResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_knowledge_base_publication"
}

func (r *kbPublicationResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Publishes an `acxd_knowledge_base`, which triggers indexing and is what makes " +
			"its articles searchable. **A knowledge base and its articles alone are not live** — without a " +
			"publication the content answers nothing.\n\n" +
			"**The knowledge base must have `main_language_code` and `language_codes` set** before publishing. " +
			"Publication is asynchronous and its status does not include a failure reason, so a missing " +
			"language surfaces only as `status: failed` — which is why this provider names the likely " +
			"cause in its error instead of passing the bare status through.\n\n" +
			"Immutable, like a build: every attribute is ForceNew and `content_hash` is the republish " +
			"trigger. The API has no update or delete for a publication.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Same as `deployment_id`. Import id is `knowledgeBaseId/deploymentId`.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"knowledge_base_id": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "Knowledge base to publish (e.g. `acxd_knowledge_base.kb.id`). ForceNew. " +
					"It must have a language configured before publishing — see the resource description.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"content_hash": schema.StringAttribute{
				Required: true,
				// The republish trigger, the same device acxd_application_build uses. Hash the ARTICLES:
				// hashing only the KB's name means adding an article never republishes, and the index
				// silently goes stale while the configuration looks correct.
				MarkdownDescription: "Hash of whatever should trigger a republish. **Include the articles** — " +
					"hashing only the knowledge base's own attributes means adding an article never " +
					"republishes and the index silently goes stale. ForceNew.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			// Optional+Computed because the service assigns a label (`v.1.0`) when none is sent. As
			// Optional alone, Read stored that label, the next plan wanted it back to null, and
			// RequiresReplace turned every apply into a republish. Found by the live acceptance run.
			"version": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Version label recorded on the publication, e.g. `v1.2.0`. When omitted, the service assigns one. ForceNew.",
				Validators:          []validator.String{stringMaxLen(64)},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplace(),
				},
			},
			"description": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Publication description, up to 200 printable ASCII characters. ForceNew.",
				Validators:          []validator.String{stringMaxLen(200)},
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"deployment_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Server publication id (UUID).",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"status": schema.StringAttribute{
				Computed: true,
				MarkdownDescription: "`scheduled` | `published` | `failed`. A create that ends `failed` is " +
					"surfaced as an error rather than stored, since a failed publication means the content is " +
					"not live.",
			},
			"timeouts": timeoutsCreateSchema("10m"),
		},
	}
}

func (r *kbPublicationResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

func (r *kbPublicationResource) base(m *kbPublicationModel) string {
	return "/sdk/knowledge-bases/" + m.KnowledgeBaseID.ValueString()
}

func (r *kbPublicationResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m kbPublicationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body := map[string]any{}
	putIfSet(body, "version", m.Version)
	putIfSet(body, "description", m.Description)

	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "POST", r.base(&m)+"/publish", body)
	if err != nil {
		resp.Diagnostics.AddError("Publish knowledge_base failed", err.Error())
		return
	}
	id := firstString(res.Body, "deploymentId")
	if id == "" {
		resp.Diagnostics.AddError("Publish knowledge_base failed",
			"the service returned no deploymentId, so the publication cannot be tracked")
		return
	}
	m.DeploymentID = types.StringValue(id)
	m.ID = m.DeploymentID
	m.Status = sdkString(res.Body["status"])
	if m.Version.IsUnknown() {
		m.Version = sdkString(res.Body["version"])
	}

	status, err := r.poll(ctx, c, &m, timeoutCreate(m.Timeouts, 10*time.Minute))
	if err != nil {
		resp.Diagnostics.AddError("Knowledge base publication did not settle", err.Error())
		return
	}
	if status != "" {
		m.Status = types.StringValue(status)
	}
	// A FAILED PUBLICATION IS AN APPLY FAILURE, not a stored status. The alternative — recording
	// `failed` and returning success — leaves a configuration that applies cleanly while the knowledge
	// base answers nothing, which is the worst outcome available here. The record survives server-side
	// either way; Terraform just does not claim it worked.
	if strings.EqualFold(status, "failed") {
		resp.Diagnostics.AddError("Knowledge base publication failed",
			"The publication was accepted and then ended `failed`. The publication status does not "+
				"include a failure reason. A cause seen before is **the knowledge base has no language "+
				"configured**: check that `main_language_code` and `language_codes` are set on the "+
				"`acxd_knowledge_base` this publishes, then re-apply.\n\n"+
				"Publication id "+m.DeploymentID.ValueString()+" for knowledge base "+
				m.KnowledgeBaseID.ValueString()+".")
		return
	}
	// STILL SCHEDULED IS NOT PUBLISHED. poll returns the last status it saw when the create timeout
	// runs out, and this used to fall through to success, so an apply could report a publication
	// that never finished. Found by the CSE security scan.
	if strings.EqualFold(status, "scheduled") || status == "" {
		resp.Diagnostics.AddError("Knowledge base publication did not finish",
			fmt.Sprintf("Publication %s for knowledge base %s was still %q when the create timeout "+
				"ran out, so the provider cannot report it published. It may still finish: check it in "+
				"the console. To wait longer, raise `timeouts.create` on this resource, then apply again.",
				m.DeploymentID.ValueString(), m.KnowledgeBaseID.ValueString(), m.Status.ValueString()))
		return
	}
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// poll waits for the publication to stop being `scheduled`.
func (r *kbPublicationResource) poll(ctx context.Context, c *client.Client, m *kbPublicationModel, budget time.Duration) (string, error) {
	deadline := time.Now().Add(budget)
	last := m.Status.ValueString()
	for {
		res, err := c.Do(ctx, "GET", r.base(m)+"/publications/"+m.DeploymentID.ValueString(), nil)
		if err == nil && res != nil {
			if v := firstString(res.Body, "version"); v != "" && (m.Version.IsNull() || m.Version.IsUnknown()) {
				m.Version = types.StringValue(v)
			}
			if s := firstString(res.Body, "status"); s != "" {
				last = s
				if !strings.EqualFold(s, "scheduled") {
					return s, nil
				}
			}
		}
		if time.Now().After(deadline) {
			return last, nil
		}
		select {
		case <-ctx.Done():
			return last, ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

func (r *kbPublicationResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m kbPublicationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", r.base(&m)+"/publications/"+m.DeploymentID.ValueString(), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.State.RemoveResource(ctx)
			return
		}
		if isAuthDenial(res, err) {
			authDenialError(&resp.Diagnostics, "knowledge_base_publication "+m.DeploymentID.ValueString(), err)
			return
		}
		resp.Diagnostics.AddError("Read knowledge_base_publication failed", err.Error())
		return
	}
	m.ID = m.DeploymentID
	m.Status = refreshOptionalString(m.Status, res.Body["status"])
	m.Version = refreshOptionalString(m.Version, res.Body["version"])
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// Update is unreachable: a publication is immutable and every attribute is ForceNew. Explicit so that
// dropping a RequiresReplace fails loudly rather than silently doing nothing.
func (r *kbPublicationResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Unexpected knowledge base publication update",
		"a publication is immutable and every attribute is ForceNew, so reaching Update is a provider bug. "+
			"Change content_hash to publish again.")
}

// Delete forgets the publication. The API has no delete for one, so nothing is called and the record
// stays server-side — said plainly, because a silent no-op is otherwise indistinguishable from a
// delete that worked. Un-publishing is not something this API offers.
func (r *kbPublicationResource) Delete(_ context.Context, _ resource.DeleteRequest, _ *resource.DeleteResponse) {
}

// ImportState accepts `knowledgeBaseId/deploymentId`. Both halves are UUIDs, so a plain split is safe
// — unlike the knowledge-base DOCUMENT, whose id is an S3 key that may contain slashes.
func (r *kbPublicationResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	kbID, depID, ok := strings.Cut(req.ID, "/")
	if !ok || kbID == "" || depID == "" {
		resp.Diagnostics.AddError("Invalid import id",
			"Expected \"knowledgeBaseId/deploymentId\", got "+req.ID)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("knowledge_base_id"), kbID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("deployment_id"), depID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), depID)...)
}
