package health

import (
	"context"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
)

// NewAdminHealthDataSource returns the protected health summary view.
func NewAdminHealthDataSource() datasource.DataSource {
	return &dataSource{
		name:        "admin_health",
		description: "Reads statuses from the protected Hub health summary. Requires hub.health.read.",
		attributes: map[string]schema.Attribute{
			"status":     schema.StringAttribute{Computed: true, Description: "Combined subsystem health: healthy, degraded, or unhealthy."},
			"hub_status": schema.StringAttribute{Computed: true, Description: "Hub fleet health: healthy, degraded, unhealthy, or unknown if the registry could not be read."},
		},
		read: readAdminHealth,
	}
}

type adminHealthState struct {
	Status    string `tfsdk:"status"`
	HubStatus string `tfsdk:"hub_status"`
}

func readAdminHealth(ctx context.Context, client *hub.Client) (any, error) {
	summary, err := client.AdminHealth(ctx)
	if err != nil {
		return nil, err
	}
	return adminHealthState(summary), nil
}
