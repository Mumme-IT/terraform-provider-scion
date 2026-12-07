package quota

import (
	"context"
	"errors"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type quotaUsageModel struct {
	LimitID     types.String `tfsdk:"limit_id"`
	Name        types.String `tfsdk:"name"`
	TotalActive types.Int64  `tfsdk:"total_active"`
}

type limitRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// NewQuotaUsageDataSource reads the active count of one quota as reported to administrators.
func NewQuotaUsageDataSource() datasource.DataSource {
	return &snapshot[quotaUsageModel]{
		name: "quota_usage",
		schema: schema.Schema{
			Description: "Reads one admin quota usage count. Does not store reservation rows or Tokenomics usage.",
			Attributes: map[string]schema.Attribute{
				"limit_id":     schema.StringAttribute{Required: true},
				"name":         schema.StringAttribute{Computed: true},
				"total_active": schema.Int64Attribute{Computed: true, Description: "Hub count; excludes unlisted broker rows."},
			},
		},
		load: readQuotaUsage,
	}
}

func readQuotaUsage(ctx context.Context, client *hub.Client, state *quotaUsageModel) error {
	id := state.LimitID.ValueString()
	if !validID(id) {
		return errors.New("limit_id must be a canonical UUID")
	}
	var result struct {
		Limit       limitRef `json:"limitDefinition"`
		TotalActive *int64   `json:"totalActive"`
	}
	if err := send(ctx, client, hub.Request{
		Method: http.MethodGet, Segments: []string{"admin", "usage", id},
	}, http.StatusOK, &result); err != nil {
		return err
	}
	if result.Limit.ID != id || result.Limit.Name == "" || result.TotalActive == nil || *result.TotalActive < 0 {
		return errors.New("Hub did not return a valid quota usage count for the requested limit")
	}
	state.Name = types.StringValue(result.Limit.Name)
	state.TotalActive = types.Int64PointerValue(result.TotalActive)
	return nil
}
