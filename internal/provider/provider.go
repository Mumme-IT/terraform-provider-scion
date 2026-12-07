// Package provider defines the Terraform provider for Scion.
package provider

import (
	"context"
	"errors"
	"os"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var _ provider.ProviderWithActions = (*scionProvider)(nil)

type scionProvider struct {
	version   string
	newClient func(endpoint, token string) (*hub.Client, error)
}

type providerConfig struct {
	Endpoint types.String `tfsdk:"endpoint"`
	Token    types.String `tfsdk:"token"`
}

// New returns a factory for the Scion provider.
func New(version string) func() provider.Provider {
	return func() provider.Provider {
		return &scionProvider{version: version, newClient: hub.New}
	}
}

func (p *scionProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
	resp.Version = p.version
}

func (p *scionProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Connects Terraform to a Scion Hub.",
		Attributes: map[string]schema.Attribute{
			"endpoint": schema.StringAttribute{
				Optional:    true,
				Description: "The absolute HTTPS base URL of the Scion Hub. Defaults to SCION_ENDPOINT.",
			},
			"token": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				Description: "The Scion Hub Bearer token without the Bearer prefix. Defaults to SCION_TOKEN.",
			},
		},
	}
}

func (p *scionProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var config providerConfig
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if config.Endpoint.IsUnknown() {
		resp.Diagnostics.AddAttributeError(path.Root("endpoint"), "Unknown Scion Hub endpoint",
			"The endpoint must be known before the provider can be configured.")
	}
	if config.Token.IsUnknown() {
		resp.Diagnostics.AddAttributeError(path.Root("token"), "Unknown Scion Hub token",
			"The Bearer token must be known before the provider can be configured.")
	}
	if resp.Diagnostics.HasError() {
		return
	}

	client, err := p.newClient(
		configuredValue(config.Endpoint, "SCION_ENDPOINT"),
		configuredValue(config.Token, "SCION_TOKEN"),
	)
	switch {
	case errors.Is(err, hub.ErrInvalidEndpoint):
		resp.Diagnostics.AddAttributeError(path.Root("endpoint"), "Invalid Scion Hub endpoint",
			"Set endpoint or SCION_ENDPOINT to an absolute HTTPS Hub URL with a valid path and no credentials, query, or fragment.")
	case errors.Is(err, hub.ErrInvalidToken):
		resp.Diagnostics.AddAttributeError(path.Root("token"), "Missing or invalid Scion Hub token",
			"Set token or SCION_TOKEN to a valid Hub Bearer token without the Bearer prefix.")
	case err != nil:
		resp.Diagnostics.AddError("Scion Hub client initialization failed", "The provider could not initialize the HTTPS client.")
	default:
		resp.DataSourceData = client
		resp.ResourceData = client
		resp.ActionData = client
	}
}

func configuredValue(value types.String, env string) string {
	if value.IsNull() {
		return os.Getenv(env)
	}
	return value.ValueString()
}
