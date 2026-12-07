package startsettings

import (
	"context"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewPreStartHooksDataSource returns the metadata inventory for one hook scope.
func NewPreStartHooksDataSource() datasource.DataSource {
	return &preStartHookDataSource{list: true}
}

// NewPreStartHookDataSource returns the metadata lookup for a scoped hook UUID.
func NewPreStartHookDataSource() datasource.DataSource {
	return &preStartHookDataSource{}
}

type preStartHookDataSource struct {
	list   bool
	client *hub.Client
}

var _ datasource.DataSourceWithConfigure = (*preStartHookDataSource)(nil)

type hookListState struct {
	Scope     types.String   `tfsdk:"scope"`
	ProjectID types.String   `tfsdk:"project_id"`
	Hooks     []hookMetadata `tfsdk:"hooks"`
}

type hookItemState struct {
	Scope     types.String `tfsdk:"scope"`
	ProjectID types.String `tfsdk:"project_id"`
	hookMetadata
}

func (d *preStartHookDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_pre_start_hook"
	if d.list {
		resp.TypeName += "s"
	}
}

func (d *preStartHookDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attributes := map[string]schema.Attribute{
		"scope":      schema.StringAttribute{Required: true, Description: "Explicit hook scope: hub or project."},
		"project_id": schema.StringAttribute{Optional: true, Description: "Canonical lowercase project UUID. Required for project scope and omitted for hub scope."},
	}
	metadata := map[string]schema.Attribute{
		"id":     schema.StringAttribute{Computed: true, Description: "Canonical lowercase hook UUID."},
		"name":   schema.StringAttribute{Computed: true, Description: "Name of the pre-start hook."},
		"slug":   schema.StringAttribute{Computed: true, Description: "Slug of the pre-start hook."},
		"status": schema.StringAttribute{Computed: true, Description: "Observed status: active or archived."},
	}
	description := "Reads metadata for a Scion pre-start hook. Script contents are never stored."
	if d.list {
		description = "Lists Scion pre-start hooks in one scope. Project lists do not include the inherited hub hook. Script contents are never stored."
		attributes["hooks"] = schema.ListNestedAttribute{
			Computed:     true,
			Description:  "Hooks in the order returned by the Hub.",
			NestedObject: schema.NestedAttributeObject{Attributes: metadata},
		}
	} else {
		for name, attribute := range metadata {
			attributes[name] = attribute
		}
		attributes["id"] = schema.StringAttribute{Required: true, Description: "Canonical lowercase UUID of the hook in the selected scope."}
	}
	resp.Schema = schema.Schema{Description: description, Attributes: attributes}
}

func (d *preStartHookDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*hub.Client)
	if !ok || client == nil {
		resp.Diagnostics.AddError("Unexpected Scion provider configuration", "This data source requires a configured Hub client.")
		return
	}
	d.client = client
}

func (d *preStartHookDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var scope, projectID types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("scope"), &scope)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("project_id"), &projectID)...)
	if resp.Diagnostics.HasError() {
		return
	}
	switch scope.ValueString() {
	case "hub":
		if !projectID.IsNull() {
			resp.Diagnostics.AddAttributeError(path.Root("project_id"), "Invalid hub hook selector", "Omit project_id for hub scope.")
		}
	case "project":
		if !validUUID(projectID.ValueString()) {
			resp.Diagnostics.AddAttributeError(path.Root("project_id"), "Invalid project UUID", "Supply a nonzero, canonical lowercase project UUID in project_id.")
		}
	default:
		resp.Diagnostics.AddAttributeError(path.Root("scope"), "Invalid pre-start hook scope", "Set scope to hub or project.")
	}
	if resp.Diagnostics.HasError() {
		return
	}
	if d.client == nil {
		resp.Diagnostics.AddError("Cannot read Scion pre-start hook metadata", "Configure the Scion provider before contacting the Hub.")
		return
	}

	if d.list {
		hooks, err := listHooks(ctx, d.client, scope.ValueString(), projectID.ValueString())
		if err != nil {
			resp.Diagnostics.AddError("Cannot list Scion pre-start hook metadata", err.Error())
			return
		}
		resp.Diagnostics.Append(resp.State.Set(ctx, hookListState{Scope: scope, ProjectID: projectID, Hooks: hooks})...)
		return
	}

	var id types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("id"), &id)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !validUUID(id.ValueString()) {
		resp.Diagnostics.AddAttributeError(path.Root("id"), "Invalid pre-start hook UUID", "Supply a nonzero, canonical lowercase hook UUID.")
		return
	}
	hook, err := readHook(ctx, d.client, scope.ValueString(), projectID.ValueString(), id.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Cannot read Scion pre-start hook metadata", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, hookItemState{Scope: scope, ProjectID: projectID, hookMetadata: hook})...)
}
