package lookups

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var _ datasource.DataSourceWithConfigure = (*projectDataSource)(nil)

type projectDataSource struct {
	lookupDataSource
}

type projectResponse struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
}

type projectModel struct {
	ID         types.String `tfsdk:"id"`
	ProjectRef types.String `tfsdk:"project_ref"`
	Name       types.String `tfsdk:"name"`
	Slug       types.String `tfsdk:"slug"`
}

// NewProject returns the scion_project data source.
func NewProject() datasource.DataSource {
	return &projectDataSource{}
}

func (d *projectDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project"
}

func (d *projectDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads one existing Scion project by UUID. Set exactly one of id or project_ref.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Optional: true, Computed: true,
				Description: "Canonical project UUID. Set directly or resolve it from project_ref.",
			},
			"project_ref": schema.StringAttribute{
				Optional:    true,
				Description: "Hosted project reference in UUID__slug form.",
			},
			"name": schema.StringAttribute{Computed: true},
			"slug": schema.StringAttribute{Computed: true},
		},
	}
}

func (d *projectDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model projectModel
	if !d.readConfig(ctx, req, resp, &model) {
		return
	}
	id, err := projectLookupID(model)
	if err != nil {
		resp.Diagnostics.AddError("Invalid Scion project lookup", err.Error())
		return
	}

	var result projectResponse
	if err := d.reader.Get(ctx, "/projects/"+id, &result); err != nil {
		resp.Diagnostics.AddError("Cannot read Scion project", fmt.Sprintf("Project %s: %v. A 404 can also mean the project is not visible to this credential.", id, err))
		return
	}
	if err := verifyID("project", id, result.ID); err != nil {
		resp.Diagnostics.AddError("Unexpected Scion project", err.Error())
		return
	}

	model.ID = types.StringValue(result.ID)
	model.Name = types.StringValue(result.Name)
	model.Slug = types.StringValue(result.Slug)
	resp.Diagnostics.Append(resp.State.Set(ctx, &model)...)
}

func projectLookupID(model projectModel) (string, error) {
	if model.ID.IsNull() == model.ProjectRef.IsNull() {
		return "", errors.New("set exactly one of id and project_ref")
	}
	if !model.ID.IsNull() {
		id := model.ID.ValueString()
		if !canonicalUUID.MatchString(id) {
			return "", errors.New("id must be a lowercase project UUID; use project_ref for UUID__slug")
		}
		return id, nil
	}
	ref := model.ProjectRef.ValueString()
	if !strings.Contains(ref, "__") {
		return "", errors.New("project_ref must use UUID__slug")
	}
	return projectUUID(ref)
}
