package health

import (
	"context"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewOIDCDiscoveryDataSource returns the public OIDC discovery capability view.
func NewOIDCDiscoveryDataSource() datasource.DataSource {
	return &dataSource{
		name:        "oidc_discovery",
		description: "Reads OIDC discovery metadata without accessing keys or tokens. The Hub registers discovery only when its OIDC key manager is configured.",
		attributes: map[string]schema.Attribute{
			"available":       schema.BoolAttribute{Computed: true, Description: "Whether the Hub serves the discovery document. False when the endpoint returns HTTP 404."},
			"rs256_supported": schema.BoolAttribute{Computed: true, Description: "Whether the discovery document advertises RS256 for signing ID tokens. Null when discovery is unavailable."},
		},
		read: readOIDCDiscovery,
	}
}

type oidcDiscoveryState struct {
	Available      bool       `tfsdk:"available"`
	RS256Supported types.Bool `tfsdk:"rs256_supported"`
}

func readOIDCDiscovery(ctx context.Context, client *hub.Client) (any, error) {
	discovery, err := client.OIDCDiscovery(ctx)
	if err != nil {
		return nil, err
	}
	state := oidcDiscoveryState{Available: discovery.Available}
	if discovery.Available {
		state.RS256Supported = types.BoolValue(discovery.RS256Supported)
	}
	return state, nil
}
