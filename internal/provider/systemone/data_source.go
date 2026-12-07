package systemone

import (
	"context"
	"errors"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ datasource.DataSourceWithConfigure = (*adaptersDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*instanceProjectsDataSource)(nil)
)

type adaptersDataSource struct{ connection }
type instanceProjectsDataSource struct{ connection }

// NewAdaptersDataSource lists the capability metadata of registered adapters.
func NewAdaptersDataSource() datasource.DataSource { return &adaptersDataSource{} }

// NewInstanceProjectsDataSource lists projects that allow a named instance.
func NewInstanceProjectsDataSource() datasource.DataSource { return &instanceProjectsDataSource{} }

func (*adaptersDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_system_one_adapters"
}

func (*instanceProjectsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_system_one_instance_projects"
}

func (d *adaptersDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.configure(req.ProviderData, &resp.Diagnostics)
}

func (d *instanceProjectsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.configure(req.ProviderData, &resp.Diagnostics)
}

type adapterModel struct {
	ID                   string            `json:"id" tfsdk:"id"`
	Version              string            `json:"version" tfsdk:"version"`
	DisplayName          string            `json:"displayName" tfsdk:"display_name"`
	ProviderRetention    string            `json:"providerRetention" tfsdk:"provider_retention"`
	DefaultEndpoint      string            `json:"defaultEndpoint" tfsdk:"default_endpoint"`
	ModelRequired        *bool             `json:"modelRequired" tfsdk:"model_required"`
	SupportsModelListing *bool             `json:"supportsModelListing" tfsdk:"supports_model_listing"`
	AuthModes            []adapterAuth     `json:"authModes" tfsdk:"auth_modes"`
	KnownModels          []adapterModelRef `json:"knownModels" tfsdk:"known_models"`
	AllowedSecretNames   []string          `json:"allowedSecretNames" tfsdk:"allowed_secret_names"`
	DefaultSecretName    string            `json:"defaultSecretName" tfsdk:"default_secret_name"`
	AllowedSecretScopes  []string          `json:"allowedSecretScopes" tfsdk:"allowed_secret_scopes"`
	DefaultSecretScope   string            `json:"defaultSecretScope" tfsdk:"default_secret_scope"`
}

type adapterAuth struct {
	Mode                  string `json:"mode" tfsdk:"mode"`
	AuthKind              string `json:"authKind" tfsdk:"auth_kind"`
	TransportScheme       string `json:"transportScheme" tfsdk:"transport_scheme"`
	CustomEndpointAllowed *bool  `json:"customEndpointAllowed" tfsdk:"custom_endpoint_allowed"`
	ScopesRequired        bool   `json:"scopesRequired" tfsdk:"scopes_required"`
}

type adapterModelRef struct {
	ID          string `json:"id" tfsdk:"id"`
	DisplayName string `json:"displayName" tfsdk:"display_name"`
	Source      string `json:"source" tfsdk:"source"`
}

func (*adaptersDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	text := schema.StringAttribute{Computed: true}
	flag := schema.BoolAttribute{Computed: true}
	strings := schema.ListAttribute{Computed: true, ElementType: types.StringType}
	resp.Schema = schema.Schema{
		Description: "Lists System One adapter capabilities without contacting the external providers. Requires the hub.system_one experiment. " + adminAccess,
		Attributes: map[string]schema.Attribute{
			"adapters": schema.ListNestedAttribute{
				Computed: true,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"id": text, "version": text, "display_name": text, "provider_retention": text, "default_endpoint": text,
					"model_required": flag, "supports_model_listing": flag,
					"allowed_secret_names": strings, "default_secret_name": text,
					"allowed_secret_scopes": strings, "default_secret_scope": text,
					"auth_modes": schema.ListNestedAttribute{
						Computed: true,
						NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
							"mode": text, "auth_kind": text, "transport_scheme": text,
							"custom_endpoint_allowed": flag, "scopes_required": flag,
						}},
					},
					"known_models": schema.ListNestedAttribute{
						Computed: true,
						NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
							"id": text, "display_name": text, "source": text,
						}},
					},
				}},
			},
		},
	}
}

func (d *adaptersDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	adapters, err := d.adapters(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read System One adapters", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, struct {
		Adapters []adapterModel `tfsdk:"adapters"`
	}{Adapters: adapters})...)
}

func (c connection) adapters(ctx context.Context) ([]adapterModel, error) {
	var list struct {
		Adapters []adapterModel `json:"adapters"`
		Error    *struct{}      `json:"error"`
	}
	err := c.read(ctx, []string{"admin", "system-one", "adapters"}, &list)
	if err == nil && (list.Error != nil || !completeAdapters(list.Adapters)) {
		err = errors.New("the Hub returned an incomplete or invalid adapter catalogue")
	}
	return list.Adapters, err
}

func completeAdapters(adapters []adapterModel) bool {
	if adapters == nil {
		return false
	}
	seen := map[string]bool{}
	for _, adapter := range adapters {
		if adapter.ID == "" || seen[adapter.ID] || adapter.ModelRequired == nil ||
			adapter.SupportsModelListing == nil || adapter.AuthModes == nil ||
			adapter.DefaultEndpoint != "" && !validEndpoint(adapter.DefaultEndpoint) {
			return false
		}
		seen[adapter.ID] = true
		for _, mode := range adapter.AuthModes {
			if mode.Mode == "" || mode.AuthKind == "" || mode.CustomEndpointAllowed == nil {
				return false
			}
		}
		for _, model := range adapter.KnownModels {
			if model.ID == "" || model.Source == "" {
				return false
			}
		}
	}
	return true
}

func (*instanceProjectsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Lists projects whose allowlists include the named instance. Requires the hub.system_one experiment. " + adminAccess,
		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{Required: true, Validators: []validator.String{nameValidator}},
			"projects": schema.ListNestedAttribute{
				Computed: true,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"id":   schema.StringAttribute{Computed: true, Description: "Project UUID."},
					"name": schema.StringAttribute{Computed: true},
				}},
			},
		},
	}
}

type instanceProjectsModel struct {
	Name     string       `tfsdk:"name"`
	Projects []projectRef `tfsdk:"projects"`
}

func (d *instanceProjectsDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model instanceProjectsModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !validName(model.Name) {
		resp.Diagnostics.AddError("Invalid System One instance name", nameValidator.description)
		return
	}
	projects, err := d.instanceProjects(ctx, model.Name)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read System One instance projects", err.Error())
		return
	}
	model.Projects = projects
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
}

type stringCheck struct {
	description string
	valid       func(string) bool
}

var (
	nameValidator = stringCheck{"Use a lowercase alphanumeric slug of 1–63 characters with single hyphens between groups.", validName}
	uuidValidator = stringCheck{"Use a canonical lowercase UUID.", uuidPattern.MatchString}
)

func (v stringCheck) Description(context.Context) string         { return v.description }
func (v stringCheck) MarkdownDescription(context.Context) string { return v.description }
func (v stringCheck) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() && !v.valid(req.ConfigValue.ValueString()) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid System One value", v.description)
	}
}
