package adminsettings

import (
	"context"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewMaintenanceStatusDataSource returns the read-only maintenance view.
func NewMaintenanceStatusDataSource() datasource.DataSource { return &maintenanceData{} }

type maintenanceData struct{ dataConnection }

func (*maintenanceData) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_maintenance_status"
}

func (*maintenanceData) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads maintenance status without changing it. Omits the operator message.",
		Attributes: map[string]schema.Attribute{
			"enabled": schema.BoolAttribute{Computed: true}, "break_glass": schema.BoolAttribute{Computed: true},
		},
	}
}

func (d *maintenanceData) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	var body struct {
		Enabled    *bool `json:"enabled"`
		BreakGlass bool  `json:"break_glass"`
	}
	if err := d.get(ctx, []string{"admin", "maintenance"}, &body); err != nil {
		resp.Diagnostics.AddError("Cannot read maintenance status", err.Error())
		return
	}
	if body.Enabled == nil {
		resp.Diagnostics.AddError("Cannot verify maintenance status", "The Hub did not report whether maintenance is enabled.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, struct {
		Enabled    bool `tfsdk:"enabled"`
		BreakGlass bool `tfsdk:"break_glass"`
	}{*body.Enabled, body.BreakGlass})...)
}

// NewProjectDefaultsDataSource returns the read-only Hub project defaults.
func NewProjectDefaultsDataSource() datasource.DataSource { return &projectDefaultsData{} }

type projectDefaultsData struct{ dataConnection }

func (*projectDefaultsData) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_defaults"
}

func (*projectDefaultsData) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads the Hub default for project scratchpads. Revision zero means no stored override.",
		Attributes: map[string]schema.Attribute{
			"default_scratchpad": schema.BoolAttribute{Computed: true}, "revision": schema.Int64Attribute{Computed: true},
		},
	}
}

func (d *projectDefaultsData) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	var body struct {
		Scratchpad *bool  `json:"default_scratchpad"`
		Revision   *int64 `json:"revision"`
	}
	if err := d.get(ctx, []string{"admin", "project-defaults"}, &body); err != nil {
		resp.Diagnostics.AddError("Cannot read project defaults", err.Error())
		return
	}
	if body.Scratchpad == nil || body.Revision == nil || *body.Revision < 0 {
		resp.Diagnostics.AddError("Cannot verify project defaults", "The Hub did not report the scratchpad default and a valid revision.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, struct {
		Scratchpad bool  `tfsdk:"default_scratchpad"`
		Revision   int64 `tfsdk:"revision"`
	}{*body.Scratchpad, *body.Revision})...)
}

// NewAdminIntegrationsDataSource returns the read-only integration status view.
func NewAdminIntegrationsDataSource() datasource.DataSource { return &integrationsData{} }

type integrationsData struct{ dataConnection }

func (*integrationsData) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_admin_integrations"
}

func (*integrationsData) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads status for catalogued integrations. Omits configuration, secret presence, messages and other plugin-supplied text.",
		Attributes: map[string]schema.Attribute{
			"integrations": schema.MapNestedAttribute{Computed: true, NestedObject: schema.NestedAttributeObject{
				Attributes: map[string]schema.Attribute{
					"platform": schema.StringAttribute{Computed: true}, "deployment_mode": schema.StringAttribute{Computed: true},
					"self_managed": schema.BoolAttribute{Computed: true}, "connected": schema.BoolAttribute{Computed: true},
					"health": schema.StringAttribute{Computed: true},
				},
			}},
		},
	}
}

type integrationView struct {
	Platform       types.String `tfsdk:"platform"`
	DeploymentMode types.String `tfsdk:"deployment_mode"`
	SelfManaged    types.Bool   `tfsdk:"self_managed"`
	Connected      types.Bool   `tfsdk:"connected"`
	Health         types.String `tfsdk:"health"`
}

var integrationPlatforms = map[string]string{
	"telegram": "telegram", "discord": "discord", "slack": "slack",
	"a2a-bridge": "a2a", "chat-app": "gchat", "teams": "teams",
}

func (d *integrationsData) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	var body []struct {
		Name           string `json:"name"`
		Platform       string `json:"platform"`
		DeploymentMode string `json:"deployment_mode"`
		SelfManaged    *bool  `json:"self_managed"`
		Status         *struct {
			Connected *bool  `json:"connected"`
			Health    string `json:"health"`
		} `json:"status"`
	}
	if err := d.get(ctx, []string{"admin", "integrations"}, &body); err != nil {
		resp.Diagnostics.AddError("Cannot read integration status", err.Error())
		return
	}
	if body == nil {
		resp.Diagnostics.AddError("Cannot verify integration status", "The Hub did not return an integration list.")
		return
	}
	model := struct {
		Integrations map[string]integrationView `tfsdk:"integrations"`
	}{Integrations: make(map[string]integrationView)}
	for _, entry := range body {
		platform, known := integrationPlatforms[entry.Name]
		if !known {
			continue
		}
		_, repeated := model.Integrations[entry.Name]
		if repeated || entry.Platform != platform || entry.SelfManaged == nil {
			resp.Diagnostics.AddError("Cannot verify integration status", "A recognized integration has inconsistent metadata.")
			return
		}
		view := integrationView{Platform: types.StringValue(platform), SelfManaged: types.BoolPointerValue(entry.SelfManaged)}
		if slices.Contains([]string{"plugin", "external", "ha"}, entry.DeploymentMode) {
			view.DeploymentMode = types.StringValue(entry.DeploymentMode)
		}
		if entry.Status != nil {
			view.Connected = types.BoolPointerValue(entry.Status.Connected)
			if slices.Contains([]string{"healthy", "degraded", "unhealthy", "unknown"}, entry.Status.Health) {
				view.Health = types.StringValue(entry.Status.Health)
			}
		}
		model.Integrations[entry.Name] = view
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
}
