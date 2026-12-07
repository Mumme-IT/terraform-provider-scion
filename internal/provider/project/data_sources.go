package project

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type projectDataSource struct {
	client *hub.Client
	route  string
	name   string
}

var _ datasource.DataSourceWithConfigure = (*projectDataSource)(nil)

// NewProjectsDataSource constructs the scion_projects data source.
func NewProjectsDataSource() datasource.DataSource {
	return &projectDataSource{route: "projects", name: "_projects"}
}

// NewExportInventoryDataSource constructs the scion_project_export_inventory data source.
func NewExportInventoryDataSource() datasource.DataSource {
	return &projectDataSource{route: "export-inventory", name: "_project_export_inventory"}
}

// NewImportChecklistDataSource constructs the scion_project_import_checklist data source.
func NewImportChecklistDataSource() datasource.DataSource {
	return &projectDataSource{route: "import-checklist", name: "_project_import_checklist"}
}

func (d *projectDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + d.name
}

func (d *projectDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = configuredClient(d.client, req.ProviderData, &resp.Diagnostics)
}

func (d *projectDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	switch d.route {
	case "projects":
		resp.Schema = projectsSchema()
	case "export-inventory":
		resp.Schema = exportInventorySchema()
	case "import-checklist":
		resp.Schema = importChecklistSchema()
	}
}

func (d *projectDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if !requireClient(d.client, &resp.Diagnostics) {
		return
	}
	if d.route == "projects" {
		d.readProjects(ctx, req, resp)
		return
	}

	var id types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("project_id"), &id)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !validID(id.ValueString()) {
		resp.Diagnostics.AddAttributeError(path.Root("project_id"), "Invalid project UUID", "Use a canonical lowercase project UUID.")
		return
	}
	request := hub.Request{Method: http.MethodGet, Segments: []string{"projects", id.ValueString(), d.route}}
	switch d.route {
	case "export-inventory":
		d.readExportInventory(ctx, req, resp, request)
	case "import-checklist":
		d.readImportChecklist(ctx, resp, request)
	}
}

type projectsState struct {
	IsTemplate types.Bool       `tfsdk:"is_template"`
	Projects   []projectSummary `tfsdk:"projects"`
}

type projectSummary struct {
	ID         string       `tfsdk:"id"`
	Name       string       `tfsdk:"name"`
	Slug       string       `tfsdk:"slug"`
	OwnerID    types.String `tfsdk:"owner_id"`
	IsTemplate bool         `tfsdk:"is_template"`
}

func projectsSchema() schema.Schema {
	return schema.Schema{
		Description: "Lists projects visible to this credential. This filtered list is not proof that another project does not exist.",
		Attributes: map[string]schema.Attribute{
			"is_template": schema.BoolAttribute{Optional: true, Description: "Selects templates only when true. The default lists non-template projects."},
			"projects": computedList(map[string]schema.Attribute{
				"id": computedString(), "name": computedString(), "slug": computedString(), "owner_id": computedString(),
				"is_template": schema.BoolAttribute{Computed: true},
			}),
		},
	}
}

func (d *projectDataSource) readProjects(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model projectsState
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if model.IsTemplate.IsUnknown() {
		resp.Diagnostics.AddAttributeError(path.Root("is_template"), "Unknown project filter", "Resolve the template filter before listing projects.")
		return
	}
	projects, err := d.listProjects(ctx, model.IsTemplate.ValueBool())
	if err != nil {
		resp.Diagnostics.AddError("Cannot list Scion projects", err.Error())
		return
	}
	model.Projects = projects
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
}

func (d *projectDataSource) listProjects(ctx context.Context, template bool) ([]projectSummary, error) {
	query := url.Values{"isTemplate": {strconv.FormatBool(template)}}
	projects := make([]projectSummary, 0)
	seenCursors := make(map[string]bool)
	seenIDs := make(map[string]bool)
	total := -1
	for {
		var page struct {
			Projects   []projectRecord `json:"projects"`
			NextCursor string          `json:"nextCursor"`
			TotalCount *int            `json:"totalCount"`
		}
		res, err := d.client.Do(ctx, hub.Request{Method: http.MethodGet, Segments: []string{"projects"}, Query: query}, &page)
		if err != nil {
			return nil, err
		}
		if err := expectStatus(res, http.StatusOK); err != nil {
			return nil, err
		}
		if page.Projects == nil || page.TotalCount == nil || *page.TotalCount < 0 ||
			(total >= 0 && total != *page.TotalCount) {
			return nil, errors.New("the Hub returned an incomplete or changing project list; retry the read")
		}
		total = *page.TotalCount
		for _, record := range page.Projects {
			if err := checkProject(record, record.ID); err != nil {
				return nil, err
			}
			if seenIDs[record.ID] || record.isTemplate() != template {
				return nil, errors.New("the Hub returned a duplicate project or a project outside the requested filter")
			}
			seenIDs[record.ID] = true
			projects = append(projects, projectSummary{
				ID: record.ID, Name: record.Name, Slug: record.Slug,
				OwnerID: optionalString(record.OwnerID), IsTemplate: record.isTemplate(),
			})
		}
		if page.NextCursor == "" && len(projects) == total {
			return projects, nil
		}
		if page.NextCursor == "" || seenCursors[page.NextCursor] || len(page.Projects) == 0 || len(projects) >= total {
			return nil, errors.New("the Hub returned inconsistent project pagination; retry the read")
		}
		seenCursors[page.NextCursor] = true
		query.Set("cursor", page.NextCursor)
	}
}

func computedString() schema.StringAttribute { return schema.StringAttribute{Computed: true} }

func computedStrings() schema.ListAttribute {
	return schema.ListAttribute{Computed: true, ElementType: types.StringType}
}

func computedList(attributes map[string]schema.Attribute) schema.ListNestedAttribute {
	return schema.ListNestedAttribute{Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: attributes}}
}

func computedObject(attributes map[string]schema.Attribute) schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{Computed: true, Attributes: attributes}
}
