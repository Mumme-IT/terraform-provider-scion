package lookups

import (
	"context"
	"errors"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var _ datasource.DataSourceWithConfigure = (*templateDataSource)(nil)

type templateDataSource struct {
	lookupDataSource
}

type templateResponse struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Slug      string `json:"slug"`
	Harness   string `json:"harness"`
	Scope     string `json:"scope"`
	ScopeID   string `json:"scopeId"`
	ProjectID string `json:"projectId"` // Deprecated; only used to detect conflicts.
	Status    string `json:"status"`
}

type templateModel struct {
	ID        types.String `tfsdk:"id"`
	ProjectID types.String `tfsdk:"project_id"`
	Name      types.String `tfsdk:"name"`
	Slug      types.String `tfsdk:"slug"`
	Harness   types.String `tfsdk:"harness"`
	Scope     types.String `tfsdk:"scope"`
	ScopeID   types.String `tfsdk:"scope_id"`
	Status    types.String `tfsdk:"status"`
}

// NewTemplate returns the scion_template data source.
func NewTemplate() datasource.DataSource {
	return &templateDataSource{}
}

func (d *templateDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_template"
}

func (d *templateDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads one published global or project-scoped agent template by UUID.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Required: true, Description: "Template UUID."},
			"project_id": schema.StringAttribute{
				Optional:    true,
				Description: "Target project UUID or UUID__slug reference. Required for project-scoped templates.",
			},
			"name":     schema.StringAttribute{Computed: true},
			"slug":     schema.StringAttribute{Computed: true},
			"harness":  schema.StringAttribute{Computed: true},
			"scope":    schema.StringAttribute{Computed: true},
			"scope_id": schema.StringAttribute{Computed: true},
			"status":   schema.StringAttribute{Computed: true},
		},
	}
}

func (d *templateDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model templateModel
	if !d.readConfig(ctx, req, resp, &model) {
		return
	}
	id := model.ID.ValueString()
	if !canonicalUUID.MatchString(id) {
		resp.Diagnostics.AddError("Invalid Scion template lookup", "id must be a lowercase template UUID.")
		return
	}
	var projectID string
	if !model.ProjectID.IsNull() {
		var err error
		projectID, err = projectUUID(model.ProjectID.ValueString())
		if err != nil {
			resp.Diagnostics.AddError("Invalid Scion template scope", err.Error())
			return
		}
	}

	var result templateResponse
	if err := d.reader.Get(ctx, "/templates/"+id, &result); err != nil {
		resp.Diagnostics.AddError("Cannot read Scion template", fmt.Sprintf("Template %s: %v. A 404 can also mean the template is not visible to this credential.", id, err))
		return
	}
	if err := result.validate(id, projectID); err != nil {
		resp.Diagnostics.AddError("Scion template is not usable", err.Error())
		return
	}

	model.Name = types.StringValue(result.Name)
	model.Slug = types.StringValue(result.Slug)
	model.Harness = types.StringValue(result.Harness)
	model.Scope = types.StringValue(result.Scope)
	if result.ScopeID != "" {
		model.ScopeID = types.StringValue(result.ScopeID)
	}
	model.Status = types.StringValue(result.Status)
	resp.Diagnostics.Append(resp.State.Set(ctx, &model)...)
}

func (t templateResponse) validate(id, projectID string) error {
	if err := verifyID("template", id, t.ID); err != nil {
		return err
	}
	if t.Status != "active" {
		return fmt.Errorf("template %s must be active; Hub reported status %q", id, t.Status)
	}
	switch t.Scope {
	case "global":
		if t.ScopeID != "" || t.ProjectID != "" {
			return errors.New("the global template response unexpectedly includes a scope or project UUID")
		}
	case "project":
		if projectID == "" {
			return errors.New("project_id is required for a project-scoped template")
		}
		if !canonicalUUID.MatchString(t.ScopeID) || (t.ProjectID != "" && t.ProjectID != t.ScopeID) {
			return errors.New("the Hub response did not establish the template's project scope")
		}
		if t.ScopeID != projectID {
			return fmt.Errorf("the template belongs to another project (%s), not %s", t.ScopeID, projectID)
		}
	default:
		return errors.New("the template must have global or project scope")
	}
	return nil
}
