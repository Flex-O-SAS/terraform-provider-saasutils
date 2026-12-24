package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"terraform-provider-saasutils/internal/confluenceapi"
)

var (
	_ resource.Resource                = &resourceConfluencePage{}
	_ resource.ResourceWithConfigure   = &resourceConfluencePage{}
	_ resource.ResourceWithImportState = &resourceConfluencePage{}
	_ resource.ResourceWithModifyPlan  = &resourceConfluencePage{}
	_ resource.ResourceWithMoveState   = &resourceConfluencePage{}
)

func NewConfluencePageResource() resource.Resource {
	return &resourceConfluencePage{}
}

type resourceConfluencePage struct {
	client *confluenceapi.Client
}

type confluencePageModel struct {
	ID      types.String `tfsdk:"id"`
	Space   types.String `tfsdk:"space"`
	Parent  types.String `tfsdk:"parent"`
	Title   types.String `tfsdk:"title"`
	Body    types.String `tfsdk:"body"`
	Version types.Int64  `tfsdk:"version"`
	URL     types.String `tfsdk:"url"`
}

func (r *resourceConfluencePage) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_confluence_page"
}

func (r *resourceConfluencePage) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A page of Confluence Cloud, managed with the REST API v2. Manual edits of the page are overwritten. " +
			"Import an existing page with its id, or take over a confluence_content of mirogta/confluence with a moved block.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"space": schema.StringAttribute{
				Required:      true,
				Description:   "Key of the space. Changing it recreates the page.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"parent": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Id of the parent page or folder. Defaults to the home page of the space.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"title": schema.StringAttribute{
				Required:    true,
				Description: "Title of the page, unique in the space.",
			},
			"body": schema.StringAttribute{
				Required: true,
				Description: "Body of the page, in the Confluence storage format. Confluence rewrites the body it receives: " +
					"the state keeps the configured one until the page gets a new version.",
			},
			"version": schema.Int64Attribute{Computed: true},
			"url":     schema.StringAttribute{Computed: true},
		},
	}
}

func (r *resourceConfluencePage) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	data, ok := req.ProviderData.(*providerData)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Provider Data Type",
			fmt.Sprintf("Expected *providerData, got: %T", req.ProviderData),
		)
		return
	}

	// nil when the confluence block is missing, or has values only known
	// during apply: requireClient reports it.
	r.client = data.Confluence
}

func (r *resourceConfluencePage) requireClient(diags *diag.Diagnostics) bool {
	if r.client == nil {
		diags.AddError(
			"confluence provider block not configured",
			"The saasutils_confluence_page resource requires the provider's confluence { ... } block to be set with all fields.",
		)
	}
	return r.client != nil
}

func (r *resourceConfluencePage) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// MoveState takes over a confluence_content of the mirogta/confluence provider.
// The attributes kept the same names and types, so its state is read with the
// schema of this resource, which ignores the extra ones (type and labels).
func (r *resourceConfluencePage) MoveState(ctx context.Context) []resource.StateMover {
	var current resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &current)

	return []resource.StateMover{{
		SourceSchema: &current.Schema,
		StateMover: func(_ context.Context, req resource.MoveStateRequest, resp *resource.MoveStateResponse) {
			// The provider address is not checked: OpenTofu only sends
			// "confluence". Without a state, the framework reports the error.
			if req.SourceTypeName == "confluence_content" && req.SourceState != nil {
				resp.TargetState.Raw = req.SourceState.Raw
			}
		},
	}}
}

// ModifyPlan drops an update that would only change the whitespace around the
// body: Confluence trims it, so an imported page would be rewritten for nothing.
func (r *resourceConfluencePage) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	var plan, state confluencePageModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || plan.Body.IsUnknown() {
		return
	}
	if plan.Space.Equal(state.Space) && plan.Parent.Equal(state.Parent) && plan.Title.Equal(state.Title) &&
		strings.TrimSpace(plan.Body.ValueString()) == strings.TrimSpace(state.Body.ValueString()) {
		resp.Diagnostics.Append(resp.Plan.Set(ctx, &state)...)
	}
}

// setComputed copies what Confluence decides. The body is left out, see Read.
func (m *confluencePageModel) setComputed(p *confluenceapi.Page) {
	m.ID = types.StringValue(p.ID)
	m.Parent = types.StringValue(p.ParentID)
	m.Version = types.Int64Value(p.Version)
	m.URL = types.StringValue(p.URL)
}

func (m *confluencePageModel) page() *confluenceapi.Page {
	return &confluenceapi.Page{
		ID:       m.ID.ValueString(),
		ParentID: m.Parent.ValueString(),
		Title:    m.Title.ValueString(),
		Body:     m.Body.ValueString(),
	}
}

func (r *resourceConfluencePage) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan confluencePageModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !r.requireClient(&resp.Diagnostics) {
		return
	}

	page := plan.page()
	var err error
	if page.SpaceID, err = r.client.SpaceID(ctx, plan.Space.ValueString()); err != nil {
		resp.Diagnostics.AddError("Unable to find the Confluence space", err.Error())
		return
	}
	created, err := r.client.CreatePage(ctx, page)
	if err != nil {
		resp.Diagnostics.AddError("Unable to create the Confluence page", err.Error())
		return
	}

	plan.setComputed(created)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *resourceConfluencePage) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state confluencePageModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.requireClient(&resp.Diagnostics) {
		return
	}

	page, err := r.client.ReadPage(ctx, state.ID.ValueString())
	if errors.Is(err, confluenceapi.ErrNotFound) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to read the Confluence page", err.Error())
		return
	}
	space, err := r.client.SpaceKey(ctx, page.SpaceID)
	if err != nil {
		resp.Diagnostics.AddError("Unable to read the Confluence space", err.Error())
		return
	}

	// Same version: nobody edited the page, a different body only comes from
	// the rewriting done by Confluence.
	if state.Version.ValueInt64() != page.Version {
		state.Body = types.StringValue(page.Body)
	}
	state.Space = types.StringValue(space)
	state.Title = types.StringValue(page.Title)
	state.setComputed(page)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *resourceConfluencePage) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan confluencePageModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !r.requireClient(&resp.Diagnostics) {
		return
	}

	updated, err := r.client.UpdatePage(ctx, plan.page())
	if err != nil {
		resp.Diagnostics.AddError("Unable to update the Confluence page", err.Error())
		return
	}

	plan.setComputed(updated)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *resourceConfluencePage) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state confluencePageModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.requireClient(&resp.Diagnostics) {
		return
	}

	if err := r.client.DeletePage(ctx, state.ID.ValueString()); err != nil && !errors.Is(err, confluenceapi.ErrNotFound) {
		resp.Diagnostics.AddError("Unable to delete the Confluence page", err.Error())
	}
}
