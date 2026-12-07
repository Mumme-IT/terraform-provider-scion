package scim

import (
	"context"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var _ datasource.DataSourceWithConfigure = (*scmProvidersDataSource)(nil)

type scmProvidersDataSource struct {
	connection
}

type scmProviders struct {
	Providers []scmProvider `json:"providers" tfsdk:"providers"`
}

type scmProvider struct {
	Provider       string   `json:"provider" tfsdk:"provider"`
	DisplayName    string   `json:"display_name" tfsdk:"display_name"`
	WebHost        string   `json:"web_host" tfsdk:"web_host"`
	WebHostAliases []string `json:"web_host_aliases" tfsdk:"web_host_aliases"`
	GitHosts       []string `json:"git_hosts" tfsdk:"git_hosts"`
}

// NewSCMProvidersDataSource returns the built-in SCM provider catalog data source.
func NewSCMProvidersDataSource() datasource.DataSource {
	return &scmProvidersDataSource{}
}

func (*scmProvidersDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_scm_providers"
}

func (*scmProvidersDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads the Hub's built-in SaaS SCM host catalog. Requires authentication and the scm.multi_provider experiment.",
		Attributes: map[string]schema.Attribute{
			"providers": schema.ListNestedAttribute{
				Computed: true,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"provider":         schema.StringAttribute{Computed: true},
					"display_name":     schema.StringAttribute{Computed: true},
					"web_host":         schema.StringAttribute{Computed: true},
					"web_host_aliases": schema.ListAttribute{Computed: true, ElementType: types.StringType},
					"git_hosts":        schema.ListAttribute{Computed: true, ElementType: types.StringType},
				}},
			},
		},
	}
}

func (d *scmProvidersDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.configure(req.ProviderData, &resp.Diagnostics)
}

func (d *scmProvidersDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	if !d.ready(&resp.Diagnostics) {
		return
	}
	var result scmProviders
	response, err := d.client.Do(ctx, hub.Request{Method: http.MethodGet, Segments: []string{"scm", "providers"}}, &result)
	if !readSucceeded(&resp.Diagnostics, "Cannot read SCM provider catalog", scmGate, scmRead, response, err) {
		return
	}
	if result.Providers == nil {
		resp.Diagnostics.AddError("Incomplete SCM provider catalog", "The Hub did not return a providers list.")
		return
	}
	for i := range result.Providers {
		entry := &result.Providers[i]
		if entry.Provider == "" || entry.DisplayName == "" || entry.WebHost == "" || entry.GitHosts == nil {
			resp.Diagnostics.AddError("Incomplete SCM provider catalog", "A catalog entry is missing its provider, display name, web host, or list of Git hosts.")
			return
		}
		if entry.WebHostAliases == nil {
			entry.WebHostAliases = []string{}
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &result)...)
}
