package provider

import (
	"context"
	"errors"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"terraform-provider-saasutils/internal/confluenceapi"
)

var (
	_ resource.Resource                = &resourceConfluencePage{}
	_ resource.ResourceWithConfigure   = &resourceConfluencePage{}
	_ resource.ResourceWithImportState = &resourceConfluencePage{}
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
		Description: "Manages a Confluence Cloud page through the REST API v2. " +
			"On creation, an existing page with the same title in the space is adopted " +
			"(and overwritten) instead of failing, as long as it sits under the configured parent. " +
			"A manual edit of the page (new version in Confluence) is detected and reverted on the next apply.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Page id.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"space": schema.StringAttribute{
				Required:      true,
				Description:   "Key of the space holding the page.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"parent": schema.StringAttribute{
				Optional:    true,
				Description: "Id of the parent page or folder. Defaults to the space home page.",
			},
			"title": schema.StringAttribute{
				Required:    true,
				Description: "Page title, unique within the space.",
				Validators:  []validator.String{stringvalidator.LengthBetween(1, 255)},
			},
			"body": schema.StringAttribute{
				Required:    true,
				Description: "Page body, in Confluence storage format.",
			},
			"version": schema.Int64Attribute{
				Computed:    true,
				Description: "Page version number.",
			},
			"url": schema.StringAttribute{
				Computed:      true,
				Description:   "Browser URL of the page.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *resourceConfluencePage) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	data, ok := req.ProviderData.(*providerData)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("Expected *providerData, got %T", req.ProviderData))
		return
	}
	r.client = data.Confluence
}

func (r *resourceConfluencePage) checkClient(diags interface{ AddError(string, string) }) bool {
	if r.client == nil {
		diags.AddError("Confluence not configured", "The saasutils provider needs a `confluence` block to manage saasutils_confluence_page.")
		return false
	}
	return true
}

func pageRequest(m *confluencePageModel, spaceID, parentID string, version int) confluenceapi.PageRequest {
	req := confluenceapi.PageRequest{
		Status:   "current",
		Title:    m.Title.ValueString(),
		SpaceID:  spaceID,
		ParentID: parentID,
		Body:     &confluenceapi.Storage{Value: m.Body.ValueString(), Representation: "storage"},
	}
	if version > 0 {
		req.Version = &confluenceapi.Version{Number: version}
	}
	return req
}

// setComputed copies the server-side attributes of a page into the model
// (space must already be set). The body is kept as configured: Confluence
// normalizes the storage format.
func (r *resourceConfluencePage) setComputed(m *confluencePageModel, p *confluenceapi.Page) {
	m.ID = types.StringValue(p.ID)
	m.Version = types.Int64Value(int64(p.VersionNumber()))
	m.URL = types.StringValue(r.client.PageURL(m.Space.ValueString(), p.ID))
}

func (r *resourceConfluencePage) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if !r.checkClient(&resp.Diagnostics) {
		return
	}
	var plan confluencePageModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	spaceID, err := r.client.GetSpaceID(ctx, plan.Space.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to resolve Confluence space", err.Error())
		return
	}
	parentID := plan.Parent.ValueString()

	var page *confluenceapi.Page
	existing, err := r.client.FindPage(ctx, spaceID, plan.Title.ValueString())
	switch {
	case errors.Is(err, confluenceapi.ErrNotFound):
		page, err = r.client.CreatePage(ctx, pageRequest(&plan, spaceID, parentID, 0))
		if err != nil {
			resp.Diagnostics.AddError("Failed to create Confluence page", err.Error())
			return
		}
	case err != nil:
		resp.Diagnostics.AddError("Failed to look up Confluence page", err.Error())
		return
	default:
		if parentID != "" && existing.ParentID != parentID {
			resp.Diagnostics.AddError("Confluence page already exists elsewhere",
				fmt.Sprintf("Page %q (id %s) already exists in space %s under parent %s, not under %s.",
					existing.Title, existing.ID, plan.Space.ValueString(), existing.ParentID, parentID))
			return
		}
		page, err = r.client.UpdatePage(ctx, existing.ID,
			pageRequest(&plan, spaceID, existing.ParentID, existing.VersionNumber()+1))
		if err != nil {
			resp.Diagnostics.AddError("Failed to update existing Confluence page", err.Error())
			return
		}
	}

	r.setComputed(&plan, page)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *resourceConfluencePage) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if !r.checkClient(&resp.Diagnostics) {
		return
	}
	var state confluencePageModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	page, err := r.client.GetPage(ctx, state.ID.ValueString())
	if errors.Is(err, confluenceapi.ErrNotFound) || (err == nil && page.Status != "current") {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Failed to read Confluence page", err.Error())
		return
	}

	// Import: nothing is known but the id.
	if state.Space.IsNull() {
		key, err := r.client.GetSpaceKey(ctx, page.SpaceID)
		if err != nil {
			resp.Diagnostics.AddError("Failed to resolve Confluence space", err.Error())
			return
		}
		state.Space = types.StringValue(key)
	}
	if !state.Parent.IsNull() || state.Body.IsNull() {
		state.Parent = types.StringValue(page.ParentID)
	}
	// Someone edited the page in Confluence: expose its body so that the
	// next plan restores the configured one.
	if state.Body.IsNull() || state.Version.ValueInt64() != int64(page.VersionNumber()) {
		state.Body = types.StringValue(page.StorageValue())
	}
	state.Title = types.StringValue(page.Title)
	r.setComputed(&state, page)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *resourceConfluencePage) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if !r.checkClient(&resp.Diagnostics) {
		return
	}
	var plan, state confluencePageModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// The version must follow the one in Confluence, not the one in state.
	current, err := r.client.GetPage(ctx, state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read Confluence page", err.Error())
		return
	}
	parentID := plan.Parent.ValueString()
	if parentID == "" {
		parentID = current.ParentID
	}

	page, err := r.client.UpdatePage(ctx, current.ID,
		pageRequest(&plan, current.SpaceID, parentID, current.VersionNumber()+1))
	if err != nil {
		resp.Diagnostics.AddError("Failed to update Confluence page", err.Error())
		return
	}

	r.setComputed(&plan, page)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *resourceConfluencePage) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if !r.checkClient(&resp.Diagnostics) {
		return
	}
	var state confluencePageModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.DeletePage(ctx, state.ID.ValueString()); err != nil {
		resp.Diagnostics.AddError("Failed to delete Confluence page", err.Error())
	}
}

func (r *resourceConfluencePage) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}
