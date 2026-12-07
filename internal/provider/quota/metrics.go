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

type metricsModel struct {
	Scope                types.String `tfsdk:"scope"`
	ScopeID              types.String `tfsdk:"scope_id"`
	TotalSessions        *int64       `json:"totalSessions" tfsdk:"total_sessions"`
	TotalTokensInput     *int64       `json:"totalTokensInput" tfsdk:"total_tokens_input"`
	TotalTokensOutput    *int64       `json:"totalTokensOutput" tfsdk:"total_tokens_output"`
	TotalTokensCached    *int64       `json:"totalTokensCached" tfsdk:"total_tokens_cached"`
	TotalTokensReasoning *int64       `json:"totalTokensReasoning" tfsdk:"total_tokens_reasoning"`
	ActiveAgents         *int64       `json:"activeAgents" tfsdk:"active_agents"`
	TotalToolCalls       *int64       `json:"totalToolCalls" tfsdk:"total_tool_calls"`
}

// NewMetricsSummaryDataSource reads aggregate session metrics for a project or agent.
func NewMetricsSummaryDataSource() datasource.DataSource {
	return &snapshot[metricsModel]{
		name: "metrics_summary",
		schema: schema.Schema{
			Description: "Reads scalar session metrics for one project or agent. Does not read the Tokenomics ledger or retain metric histories.",
			Attributes: map[string]schema.Attribute{
				"scope":                  schema.StringAttribute{Required: true, Description: "project or agent."},
				"scope_id":               schema.StringAttribute{Required: true},
				"total_sessions":         schema.Int64Attribute{Computed: true},
				"total_tokens_input":     schema.Int64Attribute{Computed: true},
				"total_tokens_output":    schema.Int64Attribute{Computed: true},
				"total_tokens_cached":    schema.Int64Attribute{Computed: true},
				"total_tokens_reasoning": schema.Int64Attribute{Computed: true},
				"active_agents":          schema.Int64Attribute{Computed: true, Description: "Present for a project."},
				"total_tool_calls":       schema.Int64Attribute{Computed: true, Description: "Present for an agent."},
			},
		},
		load: readMetrics,
	}
}

func readMetrics(ctx context.Context, client *hub.Client, model *metricsModel) error {
	scope, id := model.Scope.ValueString(), model.ScopeID.ValueString()
	if (scope != "project" && scope != "agent") || !validID(id) {
		return errors.New("specify project or agent scope and a canonical scope_id UUID")
	}
	var result struct {
		metricsModel
		ProjectID string `json:"projectId"`
		AgentID   string `json:"agentId"`
	}
	if err := send(ctx, client, hub.Request{
		Method: http.MethodGet, Segments: []string{scope + "s", id, "metrics", "summary"},
	}, http.StatusOK, &result); err != nil {
		return err
	}
	if (scope == "project" && (result.ProjectID != id || result.ActiveAgents == nil)) ||
		(scope == "agent" && (result.AgentID != id || result.TotalToolCalls == nil)) ||
		result.TotalSessions == nil || result.TotalTokensInput == nil || result.TotalTokensOutput == nil ||
		result.TotalTokensCached == nil || result.TotalTokensReasoning == nil {
		return errors.New("Hub did not return a complete metrics summary for the requested scope")
	}
	result.Scope, result.ScopeID = model.Scope, model.ScopeID
	*model = result.metricsModel
	return nil
}
