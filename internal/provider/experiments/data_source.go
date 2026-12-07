package experiments

import (
	"context"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewDataSource returns the restricted experiment data source.
func NewDataSource() datasource.DataSource {
	return &dataSource{}
}

// NewAdminDataSource returns the explicitly selected admin experiment data source.
func NewAdminDataSource() datasource.DataSource {
	return &adminDataSource{}
}

type dataSource struct {
	client *hub.Client
}

type adminDataSource struct {
	dataSource
}

var (
	_ datasource.DataSourceWithConfigure = (*dataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*adminDataSource)(nil)
)

type limitedModel struct {
	Visibility  string          `tfsdk:"visibility"`
	Experiments map[string]bool `tfsdk:"experiments"`
}

type adminModel struct {
	Visibility       string                     `tfsdk:"visibility"`
	Revision         int64                      `tfsdk:"revision"`
	Malformed        bool                       `tfsdk:"malformed"`
	Experiments      map[string]adminExperiment `tfsdk:"experiments"`
	UnknownOverrides map[string]bool            `tfsdk:"unknown_overrides"`
}

func (*dataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_experiments"
}

func (*dataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads the Hub's restricted experiment view for authenticated callers. An omitted name has no reported state.",
		Attributes: map[string]schema.Attribute{
			"visibility":  schema.StringAttribute{Computed: true, Description: "Always restricted."},
			"experiments": schema.MapAttribute{Computed: true, ElementType: types.BoolType, Description: "Reported effective values by experiment name."},
		},
	}
}

func (d *dataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*hub.Client)
	if !ok || client == nil {
		resp.Diagnostics.AddError("Unexpected Scion provider configuration", "The experiment data source requires a configured Hub client.")
		return
	}
	d.client = client
}

func (d *dataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	flags, err := readLimited(ctx, d.client)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read restricted Hub experiments", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, limitedModel{Visibility: "restricted", Experiments: flags})...)
}

func (*adminDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_admin_experiments"
}

func (*adminDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads the admin experiment catalog. Requires the Hub permission hub.experiments.update.",
		Attributes: map[string]schema.Attribute{
			"visibility": schema.StringAttribute{Computed: true, Description: "Always admin."},
			"revision":   schema.Int64Attribute{Computed: true, Description: "Revision shared by all experiment overrides."},
			"malformed":  schema.BoolAttribute{Computed: true, Description: "Whether the Hub reports malformed stored experiment settings."},
			"experiments": schema.MapNestedAttribute{
				Computed:    true,
				Description: "Registered experiments by name.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"default":  schema.BoolAttribute{Computed: true, Description: "Hub default without an explicit override."},
					"override": schema.BoolAttribute{Computed: true, Description: "Stored override, or null if none is reported."},
					"enabled":  schema.BoolAttribute{Computed: true, Description: "Effective value reported by the Hub."},
				}},
			},
			"unknown_overrides": schema.MapAttribute{Computed: true, ElementType: types.BoolType, Description: "Stored overrides for names unknown to this Hub build."},
		},
	}
}

func (d *adminDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	snapshot, err := readAdmin(ctx, d.client)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read admin Hub experiments", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, adminModel{
		Visibility:       "admin",
		Revision:         snapshot.Revision,
		Malformed:        snapshot.Malformed,
		Experiments:      snapshot.Experiments,
		UnknownOverrides: snapshot.UnknownOverrides,
	})...)
}
