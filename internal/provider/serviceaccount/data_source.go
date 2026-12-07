package serviceaccount

import (
	"context"
	"fmt"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewDataSource returns the read-only GCP registration lookup.
func NewDataSource() datasource.DataSource {
	return &registrationDataSource{}
}

type registrationDataSource struct {
	client *hub.Client
}

var (
	_ datasource.DataSourceWithConfigure      = (*registrationDataSource)(nil)
	_ datasource.DataSourceWithValidateConfig = (*registrationDataSource)(nil)
)

type dataModel struct {
	selector
	metadata
}

func (*registrationDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_gcp_service_account"
}

func (*registrationDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads one GCP service account registration by UUID in its exact Scion scope.",
		Attributes: map[string]schema.Attribute{
			"id":                  schema.StringAttribute{Required: true, Description: "Scion registration UUID."},
			"scope":               schema.StringAttribute{Required: true, Description: "Registration scope: hub, project, or user."},
			"scope_id":            schema.StringAttribute{Optional: true, Description: scopeIDDescription},
			"email":               schema.StringAttribute{Computed: true},
			"gcp_project_id":      schema.StringAttribute{Computed: true},
			"display_name":        schema.StringAttribute{Computed: true},
			"default_scopes":      schema.ListAttribute{Computed: true, ElementType: types.StringType},
			"managed":             schema.BoolAttribute{Computed: true},
			"verified":            schema.BoolAttribute{Computed: true},
			"verification_status": schema.StringAttribute{Computed: true},
		},
	}
}

func (d *registrationDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	configure(req.ProviderData, &d.client, &resp.Diagnostics)
}

func (*registrationDataSource) ValidateConfig(ctx context.Context, req datasource.ValidateConfigRequest, resp *datasource.ValidateConfigResponse) {
	var config dataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if !resp.Diagnostics.HasError() {
		validateSelector(config.selector, &resp.Diagnostics)
	}
}

func (d *registrationDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model dataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if !resp.Diagnostics.HasError() {
		validateSelector(model.selector, &resp.Diagnostics)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	target, err := model.locator()
	if err != nil {
		resp.Diagnostics.AddError("Invalid GCP registration lookup", err.Error())
		return
	}
	if _, err := readCaller(ctx, d.client, target, ""); err != nil {
		resp.Diagnostics.AddError("Cannot read GCP registration", err.Error())
		return
	}
	item, err := readItem(ctx, d.client, target)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read GCP registration", fmt.Sprintf("%s: %s", target, err))
		return
	}
	values, diagnostics := readMetadata(ctx, item)
	resp.Diagnostics.Append(diagnostics...)
	if !resp.Diagnostics.HasError() {
		model.metadata = values
		resp.Diagnostics.Append(resp.State.Set(ctx, &model)...)
	}
}
