package health

import (
	"context"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
)

// NewPublicSettingsDataSource returns the read-only public settings view.
func NewPublicSettingsDataSource() datasource.DataSource {
	return &dataSource{
		name:        "public_settings",
		description: "Reads selected public Hub settings without credentials.",
		attributes: map[string]schema.Attribute{
			"telemetry_enabled":             schema.BoolAttribute{Computed: true, Description: "Whether Hub telemetry is enabled by default."},
			"auto_expose_ports_enabled":     schema.BoolAttribute{Computed: true, Description: "Whether automatic port exposure is enabled by default."},
			"agent_secrets_user_scope_only": schema.BoolAttribute{Computed: true, Description: "Whether agents may save secrets only in user scope."},
		},
		read: readPublicSettings,
	}
}

type publicSettingsState struct {
	TelemetryEnabled          bool `tfsdk:"telemetry_enabled"`
	AutoExposePortsEnabled    bool `tfsdk:"auto_expose_ports_enabled"`
	AgentSecretsUserScopeOnly bool `tfsdk:"agent_secrets_user_scope_only"`
}

func readPublicSettings(ctx context.Context, client *hub.Client) (any, error) {
	settings, err := client.PublicSettings(ctx)
	if err != nil {
		return nil, err
	}
	return publicSettingsState(settings), nil
}
