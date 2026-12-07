package quota

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	operatorPricingSource = "operator_override"
	minOverridePriority   = 100
)

type overrideResourceModel struct {
	pricingState
	ModelKey      types.String `tfsdk:"model_key"`
	Provider      types.String `tfsdk:"model_provider"`
	ServiceTier   types.String `tfsdk:"service_tier"`
	Threshold     types.Int64  `tfsdk:"context_tier_threshold_tokens"`
	EffectiveFrom types.String `tfsdk:"effective_from"`
	EffectiveTo   types.String `tfsdk:"effective_to"`
	Input         types.String `tfsdk:"input_usd_per_1m"`
	Output        types.String `tfsdk:"output_usd_per_1m"`
	CacheRead     types.String `tfsdk:"cache_read_usd_per_1m"`
	CacheWrite5m  types.String `tfsdk:"cache_write_5m_usd_per_1m"`
	CacheWrite1h  types.String `tfsdk:"cache_write_1h_usd_per_1m"`
	Speed         types.String `tfsdk:"speed_multiplier"`
	Priority      types.Int64  `tfsdk:"priority"`
}

type overridePricingSettings struct {
	ModelKey      string  `json:"model_key"`
	Provider      string  `json:"provider"`
	ServiceTier   string  `json:"service_tier"`
	Threshold     int64   `json:"context_tier_threshold_tokens"`
	EffectiveFrom string  `json:"effective_from"`
	EffectiveTo   *string `json:"effective_to,omitempty"`
	Input         string  `json:"input_per_1m"`
	Output        string  `json:"output_per_1m"`
	CacheRead     *string `json:"cache_read_per_1m,omitempty"`
	CacheWrite5m  *string `json:"cache_write_5m_per_1m,omitempty"`
	CacheWrite1h  *string `json:"cache_write_1h_per_1m,omitempty"`
	Speed         *string `json:"speed_multiplier,omitempty"`
	Priority      int64   `json:"priority"`
	Notes         string  `json:"notes,omitempty"`
}

// NewPricingOverrideResource manages an individually addressable operator price.
func NewPricingOverrideResource() resource.Resource {
	return &pricingResource[overrideResourceModel]{
		name: "override", kind: "overrides",
		attributes: map[string]schema.Attribute{
			"model_key":      schema.StringAttribute{Required: true, Description: "Canonical model key."},
			"model_provider": schema.StringAttribute{Required: true, Description: "Provider name for this price."},
			"service_tier": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString("default"), Description: "Canonical lowercase service tier.",
			},
			"context_tier_threshold_tokens": schema.Int64Attribute{
				Optional: true, Computed: true, Default: int64default.StaticInt64(0), Description: "Minimum input context size in tokens.",
			},
			"priority": schema.Int64Attribute{
				Optional: true, Computed: true, Default: int64default.StaticInt64(minOverridePriority), Description: "Override priority, at least 100.",
			},
			"effective_from":        schema.StringAttribute{Required: true, Description: "Inclusive, whole-second RFC3339 timestamp."},
			"effective_to":          schema.StringAttribute{Optional: true, Description: "Exclusive, whole-second RFC3339 timestamp. Omit for no end."},
			"input_usd_per_1m":      schema.StringAttribute{Required: true, Description: "Exact decimal USD per million input tokens."},
			"output_usd_per_1m":     schema.StringAttribute{Required: true, Description: "Exact decimal USD per million output tokens."},
			"cache_read_usd_per_1m": schema.StringAttribute{Optional: true, Description: "Exact decimal USD per million cache-read tokens."},
			"cache_write_5m_usd_per_1m": schema.StringAttribute{
				Optional: true, Description: "Exact decimal USD per million five-minute cache-write tokens.",
			},
			"cache_write_1h_usd_per_1m": schema.StringAttribute{
				Optional: true, Description: "Exact decimal USD per million one-hour cache-write tokens.",
			},
			"speed_multiplier": schema.StringAttribute{Optional: true, Description: "Strictly positive exact decimal multiplier."},
		},
		metadata: func(m *overrideResourceModel) *pricingState { return &m.pricingState },
		payload:  buildOverridePricingSettings,
		decode:   decodeOverridePricing,
	}
}

func buildOverridePricingSettings(model overrideResourceModel, notes string) (any, error) {
	modelKey, provider, tier := model.ModelKey.ValueString(), model.Provider.ValueString(), model.ServiceTier.ValueString()
	if !pricingModelKey(modelKey) {
		return nil, errors.New("model_key must be lowercase and nonempty with no surrounding whitespace (maximum 256 bytes)")
	}
	if strings.TrimSpace(provider) == "" || len(provider) > 128 {
		return nil, errors.New("model_provider must be nonempty (maximum 128 bytes)")
	}
	if !pricingModelKey(tier) || len(tier) > 128 || tier == "standard" {
		return nil, errors.New("service_tier must be canonical lowercase (maximum 128 bytes); use default instead of standard")
	}
	if model.Threshold.IsNull() || model.Threshold.IsUnknown() || model.Threshold.ValueInt64() < 0 ||
		model.Priority.ValueInt64() < minOverridePriority {
		return nil, errors.New("context_tier_threshold_tokens must be nonnegative and priority must be at least 100")
	}
	from, ok := pricingEffectiveTime(model.EffectiveFrom.ValueString())
	if !ok {
		return nil, errors.New("effective_from must be a whole-second RFC3339 timestamp")
	}
	if !model.EffectiveTo.IsNull() {
		to, ok := pricingEffectiveTime(model.EffectiveTo.ValueString())
		if !ok || !to.After(from) {
			return nil, errors.New("effective_to must be a whole-second RFC3339 timestamp after effective_from")
		}
	}
	if err := validateOverrideRates(model); err != nil {
		return nil, err
	}
	return overridePricingSettings{
		ModelKey: modelKey, Provider: provider, ServiceTier: tier,
		Threshold: model.Threshold.ValueInt64(), Priority: model.Priority.ValueInt64(), Notes: notes,
		EffectiveFrom: model.EffectiveFrom.ValueString(), EffectiveTo: model.EffectiveTo.ValueStringPointer(),
		Input: model.Input.ValueString(), Output: model.Output.ValueString(),
		CacheRead: model.CacheRead.ValueStringPointer(), CacheWrite5m: model.CacheWrite5m.ValueStringPointer(),
		CacheWrite1h: model.CacheWrite1h.ValueStringPointer(), Speed: model.Speed.ValueStringPointer(),
	}, nil
}

func validateOverrideRates(model overrideResourceModel) error {
	for _, rate := range []struct {
		name     string
		value    types.String
		optional bool
		positive bool
	}{
		{name: "input_usd_per_1m", value: model.Input},
		{name: "output_usd_per_1m", value: model.Output},
		{name: "cache_read_usd_per_1m", value: model.CacheRead, optional: true},
		{name: "cache_write_5m_usd_per_1m", value: model.CacheWrite5m, optional: true},
		{name: "cache_write_1h_usd_per_1m", value: model.CacheWrite1h, optional: true},
		{name: "speed_multiplier", value: model.Speed, optional: true, positive: true},
	} {
		if rate.optional && rate.value.IsNull() {
			continue
		}
		value := parseOverrideRate(rate.value.ValueString())
		if value == nil || value.Sign() < 0 || (rate.positive && value.Sign() == 0) {
			return fmt.Errorf("%s must be an exact decimal string within the Hub's 64-byte limit and allowed range", rate.name)
		}
	}
	return nil
}

func decodeOverridePricing(raw json.RawMessage, prior overrideResourceModel) (overrideResourceModel, pricingRecord, error) {
	var item struct {
		pricingRecord
		priceModel
	}
	var model overrideResourceModel
	if err := decodePricingRecord(raw, &item); err != nil {
		return model, item.pricingRecord, err
	}
	p := item.priceModel
	if !p.valid() || *p.Source != operatorPricingSource || *p.Priority < minOverridePriority || p.EffectiveFrom == nil {
		return model, item.pricingRecord, errors.New("Hub did not return a complete operator pricing override")
	}
	model = overrideResourceModel{
		ModelKey: types.StringPointerValue(p.ModelKey), Provider: types.StringPointerValue(p.Provider),
		ServiceTier: types.StringPointerValue(p.ServiceTier), Threshold: types.Int64PointerValue(p.ContextTierThresholdTokens),
		Priority:      types.Int64PointerValue(p.Priority),
		EffectiveFrom: observedPricingTime(p.EffectiveFrom, prior.EffectiveFrom), EffectiveTo: observedPricingTime(p.EffectiveTo, prior.EffectiveTo),
		Input: observedPricingRate(p.Input, prior.Input), Output: observedPricingRate(p.Output, prior.Output),
		CacheRead: observedPricingRate(p.CacheRead, prior.CacheRead), CacheWrite5m: observedPricingRate(p.CacheWrite5m, prior.CacheWrite5m),
		CacheWrite1h: observedPricingRate(p.CacheWrite1h, prior.CacheWrite1h), Speed: observedPricingRate(p.SpeedMultiplier, prior.Speed),
	}
	if _, err := buildOverridePricingSettings(model, ""); err != nil {
		return overrideResourceModel{}, item.pricingRecord, errors.New("Hub returned an override outside the pinned pricing contract")
	}
	return model, item.pricingRecord, nil
}

func pricingEffectiveTime(value string) (time.Time, bool) {
	at, err := time.Parse(time.RFC3339, value)
	return at, err == nil && at.Nanosecond() == 0 && at.UTC().Year() >= 0 && at.UTC().Year() <= 9999
}

func observedPricingTime(value *string, prior types.String) types.String {
	if value == nil {
		return types.StringNull()
	}
	actual, valid := pricingEffectiveTime(*value)
	old, known := pricingEffectiveTime(prior.ValueString())
	if valid && known && actual.Equal(old) {
		return prior
	}
	return types.StringValue(*value)
}

var overrideRatePattern = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]{1,3})?$`)

func parseOverrideRate(value string) *big.Rat {
	if len(value) > 64 || !overrideRatePattern.MatchString(value) {
		return nil
	}
	rate, _ := new(big.Rat).SetString(value)
	return rate
}

func observedPricingRate(value *string, prior types.String) types.String {
	if value == nil {
		return types.StringNull()
	}
	// Hub responses use plain decimals. Some valid submitted exponents expand
	// past the request's 64-byte limit; compact them for an import or refresh.
	actualText := compactOverrideRate(*value)
	actual, old := parseOverrideRate(actualText), parseOverrideRate(prior.ValueString())
	if actual != nil && old != nil && actual.Cmp(old) == 0 {
		return prior
	}
	return types.StringValue(actualText)
}

func compactOverrideRate(value string) string {
	if len(value) <= 64 || len(value) > 1065 {
		return value
	}
	whole, fraction, _ := strings.Cut(value, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return "0"
	}
	significant := strings.TrimRight(digits, "0")
	exponent := len(digits) - len(significant) - len(fraction)
	switch {
	case exponent > 999:
		significant += strings.Repeat("0", exponent-999)
		exponent = 999
	case exponent < -999:
		point := len(significant) + exponent + 999
		if point > 0 {
			significant = significant[:point] + "." + significant[point:]
		} else {
			significant = "." + strings.Repeat("0", -point) + significant
		}
		exponent = -999
	}
	return significant + "e" + strconv.Itoa(exponent)
}
