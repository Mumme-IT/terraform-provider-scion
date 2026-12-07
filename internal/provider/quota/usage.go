package quota

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	usageGate      = "tokenomics.usage_ledger"
	maxUsageWindow = 31 * 24 * time.Hour
)

type usageModel struct {
	Scope             types.String `tfsdk:"scope"`
	ScopeID           types.String `tfsdk:"scope_id"`
	Since             types.String `tfsdk:"since"`
	Until             types.String `tfsdk:"until"`
	ResultScopeID     *string      `tfsdk:"result_scope_id"`
	EffectiveSince    *string      `tfsdk:"effective_since"`
	EffectiveUntil    *string      `tfsdk:"effective_until"`
	Granularity       *string      `tfsdk:"granularity"`
	Calls             *int64       `tfsdk:"calls"`
	ErrorCalls        *int64       `tfsdk:"error_calls"`
	Events            *int64       `tfsdk:"events"`
	NullTokenEvents   *int64       `tfsdk:"null_token_events"`
	Tokens            *usageTokens `tfsdk:"tokens"`
	Cost              *usageCost   `tfsdk:"cost"`
	MeasurementStatus *string      `tfsdk:"measurement_status"`
	UnmeasuredAgents  *int64       `tfsdk:"unmeasured_agents"`
	StaleAgents       *int64       `tfsdk:"stale_agents"`
	AsOf              *string      `tfsdk:"as_of"`
	LastReceiptAt     *string      `tfsdk:"last_receipt_at"`
}

type usageTokens struct {
	Input          *int64 `json:"input" tfsdk:"input"`
	Output         *int64 `json:"output" tfsdk:"output"`
	CacheRead      *int64 `json:"cache_read" tfsdk:"cache_read"`
	CacheWrite     *int64 `json:"cache_write" tfsdk:"cache_write"`
	CacheWrite1h   *int64 `json:"cache_write_1h" tfsdk:"cache_write_1h"`
	Reasoning      *int64 `json:"reasoning" tfsdk:"reasoning"`
	SummableTokens *int64 `json:"summable_tokens" tfsdk:"summable_tokens"`
	Saturated      bool   `json:"saturated" tfsdk:"saturated"`
}

type usageCost struct {
	TotalUSDMicros          *int64 `json:"cost_usd_micros" tfsdk:"total_usd_micros"`
	PricedSubtotalUSDMicros *int64 `json:"cost_priced_subtotal_usd_micros" tfsdk:"priced_subtotal_usd_micros"`
	UnpricedTokens          *int64 `json:"cost_unpriced_tokens" tfsdk:"unpriced_tokens"`
	UnpricedEvents          *int64 `json:"cost_unpriced_events" tfsdk:"unpriced_events"`
}

// NewUsageDataSource reads one explicitly bounded Tokenomics ledger snapshot.
func NewUsageDataSource() datasource.DataSource {
	return &snapshot[usageModel]{
		name: "usage",
		schema: schema.Schema{
			Description: "Reads ungrouped Tokenomics ledger totals for one window of at most 31 days. The Hub can round the window to its rollup granularity.",
			Attributes: map[string]schema.Attribute{
				"scope":             schema.StringAttribute{Required: true, Description: "global, project, user, or me. The Hub enforces credential boundaries."},
				"scope_id":          schema.StringAttribute{Optional: true, Description: "Required only for project or user."},
				"since":             schema.StringAttribute{Required: true, Description: "Fixed RFC3339 start."},
				"until":             schema.StringAttribute{Required: true, Description: "Fixed RFC3339 end."},
				"result_scope_id":   schema.StringAttribute{Computed: true},
				"effective_since":   schema.StringAttribute{Computed: true},
				"effective_until":   schema.StringAttribute{Computed: true},
				"granularity":       schema.StringAttribute{Computed: true},
				"calls":             schema.Int64Attribute{Computed: true},
				"error_calls":       schema.Int64Attribute{Computed: true},
				"events":            schema.Int64Attribute{Computed: true},
				"null_token_events": schema.Int64Attribute{Computed: true},
				"tokens": schema.SingleNestedAttribute{
					Computed: true, Description: "Null token counts mean the value was not measured.",
					Attributes: map[string]schema.Attribute{
						"input":           schema.Int64Attribute{Computed: true},
						"output":          schema.Int64Attribute{Computed: true},
						"cache_read":      schema.Int64Attribute{Computed: true},
						"cache_write":     schema.Int64Attribute{Computed: true},
						"cache_write_1h":  schema.Int64Attribute{Computed: true},
						"reasoning":       schema.Int64Attribute{Computed: true},
						"summable_tokens": schema.Int64Attribute{Computed: true},
						"saturated":       schema.BoolAttribute{Computed: true},
					},
				},
				"cost": schema.SingleNestedAttribute{
					Computed: true, Description: "Absent when Hub omits pricing. A null total means the estimate is incomplete; the priced subtotal is separate.",
					Attributes: map[string]schema.Attribute{
						"total_usd_micros":           schema.Int64Attribute{Computed: true},
						"priced_subtotal_usd_micros": schema.Int64Attribute{Computed: true},
						"unpriced_tokens":            schema.Int64Attribute{Computed: true},
						"unpriced_events":            schema.Int64Attribute{Computed: true},
					},
				},
				"measurement_status": schema.StringAttribute{Computed: true},
				"unmeasured_agents":  schema.Int64Attribute{Computed: true},
				"stale_agents":       schema.Int64Attribute{Computed: true},
				"as_of":              schema.StringAttribute{Computed: true},
				"last_receipt_at":    schema.StringAttribute{Computed: true},
			},
		},
		load: readUsage,
	}
}

func readUsage(ctx context.Context, client *hub.Client, model *usageModel) error {
	since, sinceErr := time.Parse(time.RFC3339, model.Since.ValueString())
	until, untilErr := time.Parse(time.RFC3339, model.Until.ValueString())
	if sinceErr != nil || untilErr != nil || !until.After(since) || until.Sub(since) > maxUsageWindow {
		return errors.New("since and until must be fixed RFC3339 timestamps in ascending order, at most 31 days apart")
	}
	kind, id := model.Scope.ValueString(), model.ScopeID.ValueString()
	var segments []string
	switch kind {
	case "global", "me":
		if !model.ScopeID.IsNull() {
			return errors.New("scope_id is not accepted for global or me usage")
		}
		segments = []string{"usage"}
		if kind == "me" {
			segments, kind = []string{"me", "usage"}, "user"
		}
	case "project", "user":
		if !validID(id) {
			return errors.New("scope_id must be a canonical UUID for project or user usage")
		}
		segments = []string{kind + "s", id, "usage"}
	default:
		return errors.New("scope must be global, project, user, or me")
	}
	var result struct {
		Scope struct {
			Kind string  `json:"kind"`
			ID   *string `json:"id"`
		} `json:"scope"`
		Window struct {
			Since       time.Time `json:"since"`
			Until       time.Time `json:"until"`
			Granularity string    `json:"granularity"`
		} `json:"window"`
		GroupBy           []string     `json:"group_by"`
		Truncated         *bool        `json:"truncated"`
		Calls             *int64       `json:"calls"`
		ErrorCalls        *int64       `json:"error_calls"`
		Events            *int64       `json:"events"`
		NullTokenEvents   *int64       `json:"null_token_events"`
		Tokens            *usageTokens `json:"tokens"`
		MeasurementStatus *string      `json:"measurement_status"`
		UnmeasuredAgents  *int64       `json:"unmeasured_agents"`
		StaleAgents       *int64       `json:"stale_agents"`
		AsOf              time.Time    `json:"as_of"`
		LastReceiptAt     *string      `json:"last_receipt_at"`
		usageCost
	}
	err := send(ctx, client, hub.Request{
		Method: http.MethodGet, Segments: segments, Query: url.Values{
			"since": {model.Since.ValueString()}, "until": {model.Until.ValueString()},
		},
	}, http.StatusOK, &result)
	if err != nil {
		return gatedReadError(ctx, client, usageGate, err)
	}
	if result.Scope.Kind != kind ||
		(kind == "global" && result.Scope.ID != nil) ||
		(kind != "global" && (result.Scope.ID == nil || !validID(*result.Scope.ID))) ||
		(id != "" && *result.Scope.ID != id) {
		return errors.New("Hub did not return usage for the requested scope")
	}
	var bucket time.Duration
	switch result.Window.Granularity {
	case "day":
		bucket = 24 * time.Hour
	case "hour":
		bucket = time.Hour
	default:
		return errors.New("Hub did not report a supported usage rollup granularity")
	}
	if !result.Window.Since.Equal(since.Truncate(bucket)) ||
		!result.Window.Until.Equal(until.Truncate(bucket).Add(bucket-time.Microsecond)) ||
		result.Truncated == nil || *result.Truncated || len(result.GroupBy) != 0 ||
		result.Calls == nil || result.ErrorCalls == nil || result.Events == nil || result.NullTokenEvents == nil ||
		result.Tokens == nil || result.MeasurementStatus == nil || result.UnmeasuredAgents == nil ||
		result.StaleAgents == nil || result.AsOf.IsZero() {
		return errors.New("Hub did not return a complete, ungrouped usage snapshot")
	}
	if cost := result.usageCost; cost != (usageCost{}) {
		if cost.PricedSubtotalUSDMicros == nil || cost.UnpricedEvents == nil || cost.UnpricedTokens == nil {
			return errors.New("Hub returned incomplete pricing counters for the usage snapshot")
		}
		model.Cost = &cost
	}
	model.ResultScopeID = result.Scope.ID
	model.EffectiveSince = timeString(result.Window.Since)
	model.EffectiveUntil = timeString(result.Window.Until)
	model.Granularity = &result.Window.Granularity
	model.Calls, model.ErrorCalls, model.Events, model.NullTokenEvents = result.Calls, result.ErrorCalls, result.Events, result.NullTokenEvents
	model.Tokens = result.Tokens
	model.MeasurementStatus, model.UnmeasuredAgents, model.StaleAgents = result.MeasurementStatus, result.UnmeasuredAgents, result.StaleAgents
	model.AsOf, model.LastReceiptAt = timeString(result.AsOf), result.LastReceiptAt
	return nil
}

func timeString(t time.Time) *string {
	s := t.UTC().Format(time.RFC3339Nano)
	return &s
}
