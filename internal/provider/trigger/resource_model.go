package trigger

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type triggerModel struct {
	ProjectID               types.String `tfsdk:"project_id"`
	ID                      types.String `tfsdk:"id"`
	Name                    types.String `tfsdk:"name"`
	Description             types.String `tfsdk:"description"`
	Source                  types.Object `tfsdk:"source"`
	Match                   types.Object `tfsdk:"match"`
	Actions                 types.List   `tfsdk:"actions"`
	Subject                 types.Object `tfsdk:"subject"`
	Notify                  types.Object `tfsdk:"notify"`
	MaxFiresPerMinute       types.Int64  `tfsdk:"max_fires_per_minute"`
	MaxConcurrentDispatches types.Int64  `tfsdk:"max_concurrent_dispatches"`
	Status                  types.String `tfsdk:"status"`
	StatusReason            types.String `tfsdk:"status_reason"`
	Revision                types.Int64  `tfsdk:"authorization_revision"`
}

var errUnknownDefinition = errors.New("trigger definition must be known before applying")

func (model triggerModel) definition() (Definition, error) {
	if slices.ContainsFunc([]attr.Value{model.Name, model.Description, model.Source, model.Match,
		model.MaxFiresPerMinute, model.MaxConcurrentDispatches}, containsUnknown) ||
		model.Actions.IsUnknown() || hasUnknownSettings(model) {
		return Definition{}, errUnknownDefinition
	}
	source, match := model.Source.Attributes(), model.Match.Attributes()
	if model.Source.IsNull() || model.Match.IsNull() {
		return Definition{}, errors.New("source and match must be supplied")
	}
	fireLimit, dispatchLimit := model.MaxFiresPerMinute.ValueInt64(), model.MaxConcurrentDispatches.ValueInt64()
	if fireLimit != int64(int(fireLimit)) || dispatchLimit != int64(int(dispatchLimit)) {
		return Definition{}, errors.New("rate and concurrency limits must fit in an integer")
	}
	def := Definition{
		Name: model.Name.ValueString(), Description: model.Description.ValueString(),
		Source:                  Source{Kind: text(source["kind"]), ID: text(source["id"])},
		MaxFiresPerMinute:       int(fireLimit),
		MaxConcurrentDispatches: int(dispatchLimit),
	}
	for _, event := range match["types"].(types.Set).Elements() {
		def.Match.Types = append(def.Match.Types, text(event))
	}
	for _, rule := range match["rules"].(types.List).Elements() {
		object := rule.(types.Object)
		if object.IsNull() {
			return Definition{}, errors.New("match.rules cannot contain null entries")
		}
		fields := object.Attributes()
		def.Match.Rules = append(def.Match.Rules, Rule{Dialect: text(fields["dialect"]), Expr: text(fields["expr"])})
	}
	form, err := encodeModelForm(match["form"].(types.Object))
	if err != nil {
		return Definition{}, err
	}
	def.Match.Form = form
	def.Subject = subjectFromModel(model.Subject)
	def.Notify = notifyFromModel(model.Notify)
	for _, element := range model.Actions.Elements() {
		action, err := actionFromModel(element.(types.Object))
		if err != nil {
			return Definition{}, err
		}
		def.Actions = append(def.Actions, action)
	}
	return NormalizeDefinition(def)
}

func text(value attr.Value) string {
	if value == nil {
		return ""
	}
	return value.(types.String).ValueString()
}

func encodeModelForm(form types.Object) (json.RawMessage, error) {
	if form.IsNull() {
		return nil, nil
	}
	attrs := form.Attributes()
	var elements map[string]attr.Value
	switch value := attrs["fields"].(types.Dynamic).UnderlyingValue().(type) {
	case types.Object:
		elements = value.Attributes()
	case types.Map:
		elements = value.Elements()
	default:
		return nil, errors.New("match.form.fields must be an object")
	}
	fields := make(map[string]any, len(elements))
	for key, element := range elements {
		if element.IsNull() {
			return nil, errors.New("match.form.fields cannot contain null values")
		}
		switch value := element.(type) {
		case types.String:
			fields[key] = value.ValueString()
		case types.Bool:
			fields[key] = value.ValueBool()
		case types.List, types.Tuple:
			var values []attr.Value
			switch valuesOfType := value.(type) {
			case types.List:
				values = valuesOfType.Elements()
			case types.Tuple:
				values = valuesOfType.Elements()
			}
			strings := make([]string, len(values))
			for i, value := range values {
				text, ok := value.(types.String)
				if !ok || text.IsNull() {
					return nil, errors.New("match.form.fields lists require non-null strings")
				}
				strings[i] = text.ValueString()
			}
			fields[key] = strings
		}
		if _, ok := fields[key]; !ok {
			return nil, errors.New("match.form.fields requires strings, booleans, or lists of strings")
		}
	}
	raw, err := json.Marshal(struct {
		Preset  string         `json:"preset"`
		Version int64          `json:"version"`
		Fields  map[string]any `json:"fields"`
	}{text(attrs["preset"]), attrs["version"].(types.Int64).ValueInt64(), fields})
	if err != nil {
		return nil, err
	}
	return normalizeForm(raw)
}

func (model triggerModel) snapshot() (Snapshot, error) {
	if _, _, err := ParseImportID(model.ProjectID.ValueString() + "/" + model.ID.ValueString()); err != nil {
		return Snapshot{}, errors.New("state must contain canonical project and trigger UUIDs")
	}
	if model.Revision.IsNull() || model.Revision.IsUnknown() || model.Revision.ValueInt64() < 0 {
		return Snapshot{}, errors.New("state has no confirmed authorization revision")
	}
	def, err := model.definition()
	if err != nil {
		return Snapshot{}, err
	}
	var roles []ActionRole
	var targets []string
	var optIns [][]string
	for _, action := range model.Actions.Elements() {
		fields := action.(types.Object).Attributes()
		roles = append(roles, ActionRole{
			Stored: text(fields["stored_agent_role"]), Source: text(fields["agent_role_source"]),
			Effective: text(fields["effective_agent_role"]),
		})
		targets = append(targets, text(fields["resolved_agent_id"]))
		optIns = append(optIns, stringsFromModel(fields["observed_untrusted_vars"].(types.List).Elements()))
	}
	return Snapshot{
		ProjectID: model.ProjectID.ValueString(), ID: model.ID.ValueString(), Definition: def,
		Revision: model.Revision.ValueInt64(), Status: model.Status.ValueString(),
		StatusReason: model.StatusReason.ValueString(), ActionRoles: roles,
		ResolvedActionIDs: targets, ResolvedNotifyID: text(model.Notify.Attributes()["resolved_agent_id"]),
		ObservedUntrustedVars: optIns,
	}, nil
}

func modelFromSnapshot(ctx context.Context, snapshot Snapshot, hint triggerModel) (triggerModel, diag.Diagnostics) {
	var diagnostics diag.Diagnostics
	schema := triggerSchema().Attributes
	def := snapshot.Definition
	object := func(objectType types.ObjectType, attrs map[string]attr.Value) types.Object {
		value, diags := types.ObjectValue(objectType.AttrTypes, attrs)
		diagnostics.Append(diags...)
		return value
	}
	source := object(schema["source"].GetType().(types.ObjectType), map[string]attr.Value{
		"kind": types.StringValue(def.Source.Kind),
		"id":   optionalString(def.Source.ID, hint.Source.Attributes()["id"]),
	})
	subject := object(schema["subject"].GetType().(types.ObjectType), subjectToModel(def.Subject, hint.Subject.Attributes()))
	notifyType := schema["notify"].GetType().(types.ObjectType)
	notify := types.ObjectNull(notifyType.AttrTypes)
	if def.Notify != nil {
		notify = object(notifyType, notifyToModel(def.Notify, hint.Notify.Attributes()))
	}
	matchType := schema["match"].GetType().(types.ObjectType)
	typesSet, diags := types.SetValueFrom(ctx, types.StringType, def.Match.Types)
	diagnostics.Append(diags...)
	ruleType := matchType.AttrTypes["rules"].(types.ListType).ElemType.(types.ObjectType)
	rules := make([]attr.Value, len(def.Match.Rules))
	for i, rule := range def.Match.Rules {
		rules[i] = object(ruleType, map[string]attr.Value{
			"dialect": types.StringValue(rule.Dialect), "expr": types.StringValue(rule.Expr),
		})
	}
	ruleList, diags := types.ListValue(ruleType, rules)
	diagnostics.Append(diags...)
	formType := matchType.AttrTypes["form"].(types.ObjectType)
	form := types.ObjectNull(formType.AttrTypes)
	if def.Match.Form != nil {
		if original, ok := hint.Match.Attributes()["form"].(types.Object); ok &&
			!containsUnknown(original) && sameModelForm(original, def.Match.Form) {
			form = original
		} else {
			var wire struct {
				Preset  string         `json:"preset"`
				Version int64          `json:"version"`
				Fields  map[string]any `json:"fields"`
			}
			if err := json.Unmarshal(def.Match.Form, &wire); err != nil {
				diagnostics.AddError("Cannot represent the Hub preset form", "Expected canonical preset form metadata.")
			} else {
				fields, fieldTypes := map[string]attr.Value{}, map[string]attr.Type{}
				for key, value := range wire.Fields {
					switch value := value.(type) {
					case string:
						fields[key], fieldTypes[key] = types.StringValue(value), types.StringType
					case bool:
						fields[key], fieldTypes[key] = types.BoolValue(value), types.BoolType
					case []any:
						list := make([]attr.Value, len(value))
						for i, item := range value {
							list[i] = types.StringValue(item.(string))
						}
						fields[key], fieldTypes[key] = types.ListValueMust(types.StringType, list), types.ListType{ElemType: types.StringType}
					}
				}
				form = object(formType, map[string]attr.Value{
					"preset": types.StringValue(wire.Preset), "version": types.Int64Value(wire.Version),
					"fields": types.DynamicValue(object(types.ObjectType{AttrTypes: fieldTypes}, fields)),
				})
			}
		}
	}
	match := object(matchType, map[string]attr.Value{"types": typesSet, "rules": ruleList, "form": form})
	actionType := schema["actions"].GetType().(types.ListType).ElemType.(types.ObjectType)
	actions := make([]attr.Value, len(def.Actions))
	for i, action := range def.Actions {
		var attrs map[string]attr.Value
		if previous := hint.Actions.Elements(); i < len(previous) {
			attrs = previous[i].(types.Object).Attributes()
		}
		actions[i] = object(actionType, actionToModel(action, snapshot.ActionRoles[i], def.Source.Kind, attrs))
	}
	actionList, diags := types.ListValue(actionType, actions)
	diagnostics.Append(diags...)
	return triggerModel{
		ProjectID: types.StringValue(snapshot.ProjectID), ID: types.StringValue(snapshot.ID),
		Name: types.StringValue(def.Name), Description: optionalString(def.Description, hint.Description),
		Source: source, Match: match, Actions: actionList, Subject: subject, Notify: notify,
		MaxFiresPerMinute:       types.Int64Value(int64(def.MaxFiresPerMinute)),
		MaxConcurrentDispatches: types.Int64Value(int64(def.MaxConcurrentDispatches)),
		Status:                  types.StringValue(snapshot.Status), StatusReason: optionalString(snapshot.StatusReason, nil),
		Revision: types.Int64Value(snapshot.Revision),
	}, diagnostics
}

func sameModelForm(original types.Object, desired []byte) bool {
	raw, err := encodeModelForm(original)
	return err == nil && bytes.Equal(raw, desired)
}

func optionalString(value string, hint attr.Value) types.String {
	if value == "" && (hint == nil || hint.IsNull() || hint.IsUnknown() || text(hint) != "") {
		return types.StringNull()
	}
	return types.StringValue(value)
}
