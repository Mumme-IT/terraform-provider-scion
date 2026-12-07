package preset

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math/big"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func decodeForm(ctx context.Context, raw json.RawMessage, preset string) (*form, error) {
	var wire struct {
		Preset  string         `json:"preset"`
		Version int64          `json:"version"`
		Fields  map[string]any `json:"fields"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&wire); err != nil || wire.Preset != preset ||
		wire.Version != formVersion || wire.Fields == nil {
		return nil, errors.New("expected the requested preset, form version 1, and a fields object in the Hub response")
	}
	fields, err := fromJSON(ctx, wire.Fields)
	if err != nil {
		return nil, err
	}
	return &form{Preset: wire.Preset, Version: wire.Version, Fields: types.DynamicValue(fields)}, nil
}

// toJSON converts dynamic Terraform fields without coercing types in mixed objects.
func toJSON(value attr.Value) (any, error) {
	if value.IsUnknown() {
		return nil, errors.New("preset field values must be known before compilation")
	}
	if value.IsNull() {
		return nil, nil
	}
	switch value := value.(type) {
	case types.Dynamic:
		return toJSON(value.UnderlyingValue())
	case types.String:
		return value.ValueString(), nil
	case types.Bool:
		return value.ValueBool(), nil
	case types.Number:
		return json.Number(value.ValueBigFloat().Text('g', -1)), nil
	case types.Object:
		return objectToJSON(value.Attributes())
	case types.Map:
		return objectToJSON(value.Elements())
	case interface{ Elements() []attr.Value }:
		elements := value.Elements()
		result := make([]any, len(elements))
		for i, element := range elements {
			encoded, err := toJSON(element)
			if err != nil {
				return nil, err
			}
			result[i] = encoded
		}
		return result, nil
	default:
		return nil, errors.New("unsupported Terraform value in preset fields")
	}
}

func objectToJSON(elements map[string]attr.Value) (map[string]any, error) {
	result := make(map[string]any, len(elements))
	for key, element := range elements {
		encoded, err := toJSON(element)
		if err != nil {
			return nil, err
		}
		result[key] = encoded
	}
	return result, nil
}

func fromJSON(ctx context.Context, value any) (attr.Value, error) {
	switch value := value.(type) {
	case nil:
		return types.DynamicNull(), nil
	case string:
		return types.StringValue(value), nil
	case bool:
		return types.BoolValue(value), nil
	case json.Number:
		number, _, err := big.ParseFloat(value.String(), 10, 512, big.ToNearestEven)
		if err != nil {
			return nil, errors.New("invalid number in compiled preset fields")
		}
		return types.NumberValue(number), nil
	case map[string]any:
		fieldTypes := make(map[string]attr.Type, len(value))
		fields := make(map[string]attr.Value, len(value))
		for key, element := range value {
			field, err := fromJSON(ctx, element)
			if err != nil {
				return nil, err
			}
			fieldTypes[key] = field.Type(ctx)
			fields[key] = field
		}
		object, diagnostics := types.ObjectValue(fieldTypes, fields)
		if diagnostics.HasError() {
			return nil, errors.New("cannot represent compiled preset fields as a Terraform object")
		}
		return object, nil
	case []any:
		elementTypes := make([]attr.Type, len(value))
		elements := make([]attr.Value, len(value))
		for i, element := range value {
			field, err := fromJSON(ctx, element)
			if err != nil {
				return nil, err
			}
			elementTypes[i] = field.Type(ctx)
			elements[i] = field
		}
		tuple, diagnostics := types.TupleValue(elementTypes, elements)
		if diagnostics.HasError() {
			return nil, errors.New("cannot represent a compiled preset array as a Terraform tuple")
		}
		return tuple, nil
	default:
		return nil, errors.New("unsupported JSON value in compiled preset fields")
	}
}

type objectValidator struct{}

func (objectValidator) Description(context.Context) string {
	return "Specify an object of preset fields."
}

func (v objectValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v objectValidator) ValidateDynamic(ctx context.Context, req validator.DynamicRequest, resp *validator.DynamicResponse) {
	if req.ConfigValue.IsUnderlyingValueNull() {
		return
	}
	switch req.ConfigValue.UnderlyingValue().(type) {
	case nil, types.Object, types.Map:
	default:
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid preset fields", v.Description(ctx))
	}
}
