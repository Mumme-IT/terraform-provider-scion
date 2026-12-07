package health

import (
	"context"
	"fmt"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewHubReadinessDataSource returns the independent liveness and readiness view.
func NewHubReadinessDataSource() datasource.DataSource {
	return &dataSource{
		name:        "hub_readiness",
		description: "Reads Hub liveness and readiness separately. Neither probe checks trigger readiness.",
		attributes: map[string]schema.Attribute{
			"live":               schema.BoolAttribute{Computed: true, Description: "True when the process answers the liveness probe with a valid response. A failed probe produces a read error."},
			"health_status":      schema.StringAttribute{Computed: true, Description: "Composite health reported by the liveness probe: healthy, degraded, or unhealthy."},
			"ready":              schema.BoolAttribute{Computed: true, Description: "Whether the instance reports that it is ready to receive traffic."},
			"readiness_status":   schema.StringAttribute{Computed: true, Description: "Instance readiness: ready or not_ready."},
			"readiness_reason":   schema.StringAttribute{Computed: true, Description: "A fixed reason code when not ready; unknown if the reason is not recognized. Null when ready."},
			"readiness_degraded": schema.BoolAttribute{Computed: true, Description: "Whether a ready instance reports degraded readiness."},
		},
		read: readHubReadiness,
	}
}

type hubReadinessState struct {
	Live              bool         `tfsdk:"live"`
	HealthStatus      string       `tfsdk:"health_status"`
	Ready             bool         `tfsdk:"ready"`
	ReadinessStatus   string       `tfsdk:"readiness_status"`
	ReadinessReason   types.String `tfsdk:"readiness_reason"`
	ReadinessDegraded bool         `tfsdk:"readiness_degraded"`
}

func readHubReadiness(ctx context.Context, client *hub.Client) (any, error) {
	status, err := client.Liveness(ctx)
	if err != nil {
		return nil, fmt.Errorf("liveness: %w", err)
	}
	readiness, err := client.Readiness(ctx)
	if err != nil {
		return nil, fmt.Errorf("readiness: %w", err)
	}
	state := hubReadinessState{
		Live:              true,
		HealthStatus:      status,
		Ready:             readiness.Status == "ready",
		ReadinessStatus:   readiness.Status,
		ReadinessDegraded: readiness.Degraded,
	}
	if readiness.Reason != "" {
		state.ReadinessReason = types.StringValue(readiness.Reason)
	}
	return state, nil
}
