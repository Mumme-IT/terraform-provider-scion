package quota

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type aliasResourceModel struct {
	pricingState
	Alias    types.String `tfsdk:"alias"`
	ModelKey types.String `tfsdk:"model_key"`
}

type aliasPricingSettings struct {
	Alias    string `json:"alias"`
	ModelKey string `json:"model_key"`
	Notes    string `json:"notes,omitempty"`
}

// NewPricingAliasResource manages an individually addressable operator alias.
func NewPricingAliasResource() resource.Resource {
	return &pricingResource[aliasResourceModel]{
		name: "alias", kind: "aliases",
		attributes: map[string]schema.Attribute{
			"alias":     schema.StringAttribute{Required: true, Description: "Lowercase model alias."},
			"model_key": schema.StringAttribute{Required: true, Description: "Canonical model key targeted by this alias."},
		},
		metadata: func(m *aliasResourceModel) *pricingState { return &m.pricingState },
		payload:  buildAliasPricingSettings,
		decode:   decodeAliasPricing,
	}
}

func buildAliasPricingSettings(model aliasResourceModel, notes string) (any, error) {
	alias, modelKey := model.Alias.ValueString(), model.ModelKey.ValueString()
	if !pricingModelKey(alias) || !pricingModelKey(modelKey) || alias == modelKey {
		return nil, errors.New("alias and model_key must be distinct, lowercase, and nonempty with no surrounding whitespace (maximum 256 bytes each)")
	}
	return aliasPricingSettings{Alias: alias, ModelKey: modelKey, Notes: notes}, nil
}

func decodeAliasPricing(raw json.RawMessage, _ aliasResourceModel) (aliasResourceModel, pricingRecord, error) {
	var item struct {
		pricingRecord
		Alias    string `json:"alias"`
		ModelKey string `json:"model_key"`
	}
	if err := decodePricingRecord(raw, &item); err != nil {
		return aliasResourceModel{}, item.pricingRecord, err
	}
	model := aliasResourceModel{Alias: types.StringValue(item.Alias), ModelKey: types.StringValue(item.ModelKey)}
	if _, err := buildAliasPricingSettings(model, ""); err != nil {
		return aliasResourceModel{}, item.pricingRecord, errors.New("Hub returned an alias outside the pinned pricing contract")
	}
	return model, item.pricingRecord, nil
}

func pricingModelKey(s string) bool {
	return s != "" && len(s) <= 256 && s == strings.ToLower(strings.TrimSpace(s))
}
