package quota

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const pricingGate = "tokenomics.pricing"

var decimalRate = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?$`)

type catalogModel struct {
	Model             types.String `tfsdk:"model"`
	At                types.String `tfsdk:"at"`
	ServiceTier       types.String `tfsdk:"service_tier"`
	ContextInputTotal types.Int64  `tfsdk:"context_input_total"`
	Status            *string      `tfsdk:"status"`
	CanonicalModel    *string      `tfsdk:"canonical_model"`
	Source            *string      `tfsdk:"source"`
	SnapshotDate      *string      `tfsdk:"snapshot_date"`
	Revision          *int64       `tfsdk:"pricing_revision"`
	Price             *priceModel  `tfsdk:"price"`
}

type priceModel struct {
	ModelKey                   *string `json:"model_key" tfsdk:"model_key"`
	Provider                   *string `json:"provider" tfsdk:"provider"`
	ServiceTier                *string `json:"service_tier" tfsdk:"service_tier"`
	ContextTierThresholdTokens *int64  `json:"context_tier_threshold_tokens" tfsdk:"context_tier_threshold_tokens"`
	EffectiveFrom              *string `json:"effective_from" tfsdk:"effective_from"`
	EffectiveTo                *string `json:"effective_to" tfsdk:"effective_to"`
	Input                      *string `json:"input_per_1m" tfsdk:"input_usd_per_1m"`
	Output                     *string `json:"output_per_1m" tfsdk:"output_usd_per_1m"`
	CacheRead                  *string `json:"cache_read_per_1m" tfsdk:"cache_read_usd_per_1m"`
	CacheWrite5m               *string `json:"cache_write_5m_per_1m" tfsdk:"cache_write_5m_usd_per_1m"`
	CacheWrite1h               *string `json:"cache_write_1h_per_1m" tfsdk:"cache_write_1h_usd_per_1m"`
	SpeedMultiplier            *string `json:"speed_multiplier" tfsdk:"speed_multiplier"`
	Source                     *string `json:"pricing_source" tfsdk:"pricing_source"`
	Priority                   *int64  `json:"priority" tfsdk:"priority"`
}

type catalogPrice struct {
	priceModel
	Input        *string `json:"input"`
	Output       *string `json:"output"`
	CacheRead    *string `json:"cache_read"`
	CacheWrite5m *string `json:"cache_write_5m"`
	CacheWrite1h *string `json:"cache_write_1h"`
}

func priceAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Computed:    true,
		Description: "USD rates per million tokens. Decimal strings preserve Hub precision; null means no advertised rate.",
		Attributes: map[string]schema.Attribute{
			"model_key":                     schema.StringAttribute{Computed: true},
			"provider":                      schema.StringAttribute{Computed: true},
			"service_tier":                  schema.StringAttribute{Computed: true},
			"context_tier_threshold_tokens": schema.Int64Attribute{Computed: true},
			"effective_from":                schema.StringAttribute{Computed: true},
			"effective_to":                  schema.StringAttribute{Computed: true},
			"input_usd_per_1m":              schema.StringAttribute{Computed: true},
			"output_usd_per_1m":             schema.StringAttribute{Computed: true},
			"cache_read_usd_per_1m":         schema.StringAttribute{Computed: true},
			"cache_write_5m_usd_per_1m":     schema.StringAttribute{Computed: true},
			"cache_write_1h_usd_per_1m":     schema.StringAttribute{Computed: true},
			"speed_multiplier":              schema.StringAttribute{Computed: true},
			"pricing_source":                schema.StringAttribute{Computed: true},
			"priority":                      schema.Int64Attribute{Computed: true},
		},
	}
}

func (price priceModel) valid() bool {
	if price.ModelKey == nil || *price.ModelKey == "" || price.Provider == nil || price.ServiceTier == nil ||
		price.ContextTierThresholdTokens == nil || *price.ContextTierThresholdTokens < 0 ||
		price.Input == nil || price.Output == nil || price.Source == nil || price.Priority == nil {
		return false
	}
	for _, rate := range []*string{price.Input, price.Output, price.CacheRead, price.CacheWrite5m, price.CacheWrite1h, price.SpeedMultiplier} {
		if rate != nil && !decimalRate.MatchString(*rate) {
			return false
		}
	}
	return true
}

// NewPricingCatalogDataSource reads one model price resolution at an explicit time.
func NewPricingCatalogDataSource() datasource.DataSource {
	return &snapshot[catalogModel]{
		name: "pricing_catalog",
		schema: schema.Schema{
			Description: "Resolves one model price at a fixed time. Does not read the catalog history.",
			Attributes: map[string]schema.Attribute{
				"model":               schema.StringAttribute{Required: true},
				"at":                  schema.StringAttribute{Required: true, Description: "Fixed RFC3339 lookup time."},
				"service_tier":        schema.StringAttribute{Optional: true},
				"context_input_total": schema.Int64Attribute{Optional: true},
				"status":              schema.StringAttribute{Computed: true},
				"canonical_model":     schema.StringAttribute{Computed: true},
				"source":              schema.StringAttribute{Computed: true},
				"snapshot_date":       schema.StringAttribute{Computed: true},
				"pricing_revision":    schema.Int64Attribute{Computed: true},
				"price":               priceAttribute(),
			},
		},
		load: readCatalog,
	}
}

func readCatalog(ctx context.Context, client *hub.Client, model *catalogModel) error {
	if name := model.Model.ValueString(); name == "" || name != strings.TrimSpace(name) {
		return errors.New("model must be nonempty and have no surrounding whitespace")
	}
	if _, err := time.Parse(time.RFC3339, model.At.ValueString()); err != nil {
		return errors.New("at must be a fixed RFC3339 timestamp")
	}
	query := url.Values{"model": {model.Model.ValueString()}, "at": {model.At.ValueString()}}
	if !model.ServiceTier.IsNull() {
		query.Set("service_tier", model.ServiceTier.ValueString())
	}
	if !model.ContextInputTotal.IsNull() {
		value := model.ContextInputTotal.ValueInt64()
		if value < 0 {
			return errors.New("context_input_total must be nonnegative")
		}
		query.Set("context_input_total", strconv.FormatInt(value, 10))
	}
	var result struct {
		Revision    *int64 `json:"pricing_revision"`
		ConfigError string `json:"config_error"`
		Resolution  *struct {
			Status         string        `json:"status"`
			CanonicalModel *string       `json:"canonical_model"`
			SnapshotDate   *string       `json:"snapshot_date"`
			Source         *string       `json:"source"`
			Row            *catalogPrice `json:"row"`
		} `json:"resolution"`
	}
	err := send(ctx, client, hub.Request{
		Method: http.MethodGet, Segments: []string{"admin", "pricing", "catalog"}, Query: query,
	}, http.StatusOK, &result)
	if err != nil {
		return gatedReadError(ctx, client, pricingGate, err)
	}
	if result.ConfigError != "" {
		return errors.New("Hub reports invalid or unavailable pricing configuration")
	}
	res := result.Resolution
	if result.Revision == nil || *result.Revision < 0 || res == nil {
		return errors.New("Hub did not return a pricing revision and a model resolution")
	}
	switch res.Status {
	case "matched":
		if res.Row == nil || res.CanonicalModel == nil || res.Source == nil {
			return errors.New("Hub reports a match without a complete price")
		}
		row := res.Row
		price := row.priceModel
		price.Input, price.Output, price.CacheRead = row.Input, row.Output, row.CacheRead
		price.CacheWrite5m, price.CacheWrite1h = row.CacheWrite5m, row.CacheWrite1h
		if !price.valid() {
			return errors.New("Hub returned an incomplete or invalid price")
		}
		model.Price = &price
	case "not_found", "unpriceable":
		if res.Row != nil {
			return errors.New("Hub returned a price without a matching model resolution")
		}
	case "unpriced":
		return errors.New("Hub pricing resolution is unavailable")
	default:
		return errors.New("Hub returned an unknown price resolution")
	}
	model.Status, model.CanonicalModel, model.Source = &res.Status, res.CanonicalModel, res.Source
	model.SnapshotDate, model.Revision = res.SnapshotDate, result.Revision
	return nil
}

type pricingAliasModel struct {
	ID        types.String `json:"-" tfsdk:"id"`
	Alias     *string      `json:"alias" tfsdk:"alias"`
	ModelKey  *string      `json:"model_key" tfsdk:"model_key"`
	UpdatedAt *string      `json:"updated_at" tfsdk:"updated_at"`
}

type pricingOverrideModel struct {
	ID        types.String `tfsdk:"id"`
	Price     *priceModel  `tfsdk:"price"`
	UpdatedAt *string      `tfsdk:"updated_at"`
}

// NewPricingAliasDataSource reads one operator alias. Pricing writes need
// timestamp If-Match support on the shared Hub client.
func NewPricingAliasDataSource() datasource.DataSource {
	return &snapshot[pricingAliasModel]{
		name: "pricing_alias",
		schema: schema.Schema{
			Description: "Reads one operator pricing alias by Hub UUID.",
			Attributes: map[string]schema.Attribute{
				"id":         schema.StringAttribute{Required: true},
				"alias":      schema.StringAttribute{Computed: true},
				"model_key":  schema.StringAttribute{Computed: true},
				"updated_at": schema.StringAttribute{Computed: true},
			},
		},
		load: func(ctx context.Context, client *hub.Client, model *pricingAliasModel) error {
			var result struct {
				ID string `json:"id"`
				pricingAliasModel
			}
			if err := readPricingItem(ctx, client, "aliases", model.ID.ValueString(), &result); err != nil {
				return err
			}
			if result.ID != model.ID.ValueString() || result.Alias == nil || *result.Alias == "" ||
				result.ModelKey == nil || *result.ModelKey == "" || result.UpdatedAt == nil {
				return errors.New("Hub did not return a complete pricing alias with the requested ID")
			}
			result.pricingAliasModel.ID = model.ID
			*model = result.pricingAliasModel
			return nil
		},
	}
}

// NewPricingOverrideDataSource reads one operator override by Hub UUID.
func NewPricingOverrideDataSource() datasource.DataSource {
	return &snapshot[pricingOverrideModel]{
		name: "pricing_override",
		schema: schema.Schema{
			Description: "Reads one operator pricing override by Hub UUID.",
			Attributes: map[string]schema.Attribute{
				"id":         schema.StringAttribute{Required: true},
				"price":      priceAttribute(),
				"updated_at": schema.StringAttribute{Computed: true},
			},
		},
		load: func(ctx context.Context, client *hub.Client, model *pricingOverrideModel) error {
			var result struct {
				ID        string  `json:"id"`
				UpdatedAt *string `json:"updated_at"`
				priceModel
			}
			if err := readPricingItem(ctx, client, "overrides", model.ID.ValueString(), &result); err != nil {
				return err
			}
			if result.ID != model.ID.ValueString() || result.UpdatedAt == nil ||
				result.priceModel.EffectiveFrom == nil || !result.priceModel.valid() {
				return errors.New("Hub did not return a complete pricing override with the requested ID")
			}
			model.Price, model.UpdatedAt = &result.priceModel, result.UpdatedAt
			return nil
		},
	}
}

func readPricingItem(ctx context.Context, client *hub.Client, kind, id string, result any) error {
	if !validID(id) {
		return errors.New("id must be a canonical UUID")
	}
	err := send(ctx, client, hub.Request{
		Method: http.MethodGet, Segments: []string{"admin", "pricing", kind, id},
	}, http.StatusOK, result)
	return gatedReadError(ctx, client, pricingGate, err)
}
