package trigger

import (
	"context"
	"errors"
	"slices"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/preset"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/triggerextensions"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func (*triggerResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_trigger"
}

func (*triggerResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = triggerSchema()
}

func triggerSchema() schema.Schema {
	match := preset.MatchAttribute()
	form := match.Attributes["form"].(schema.SingleNestedAttribute)
	// Retain imported metadata until config declares a form or changes match criteria.
	form.Computed = true
	match.Attributes["form"] = form
	actions := triggerextensions.ActionsAttribute()
	actions.NestedObject.Attributes["stored_agent_role"] = schema.StringAttribute{Computed: true, Description: "Agent role stored by the Hub."}
	actions.NestedObject.Attributes["resolved_agent_id"] = resolvedAgentIDAttribute()
	actions.NestedObject.Attributes["observed_untrusted_vars"] = schema.ListAttribute{
		Computed: true, ElementType: types.StringType, Description: "Opt-ins reported by the Hub. This is not a request argument.",
	}
	notify := triggerextensions.NotifyAttribute()
	notify.Computed = true
	notify.Description = "Failure notification policy. Omission retains an existing policy. To disable delivery, set user_notice to false and omit both target selectors."
	notify.Attributes["resolved_agent_id"] = resolvedAgentIDAttribute()

	return schema.Schema{
		Description: "Manages a GitHub or webhook trigger definition. New triggers are active. Status is read-only. Use a single writer: Delete does not use compare-and-swap, and concurrent metadata updates may retain the same revision.",
		Attributes: map[string]schema.Attribute{
			"project_id": schema.StringAttribute{
				Required: true, Description: "Canonical UUID of the target project.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"id":          schema.StringAttribute{Computed: true, Description: "Canonical UUID of the trigger."},
			"name":        schema.StringAttribute{Required: true},
			"description": schema.StringAttribute{Optional: true},
			"source": schema.SingleNestedAttribute{Required: true, Attributes: map[string]schema.Attribute{
				"kind": schema.StringAttribute{
					Required: true, Description: "Trigger source kind: github or webhook.",
					PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				},
				"id": schema.StringAttribute{Optional: true, Description: "Webhook endpoint UUID for webhook. Omit or use an empty string for GitHub."},
			}},
			"match":   match,
			"subject": triggerextensions.SubjectAttribute(),
			"notify":  notify,
			"actions": actions,
			"max_fires_per_minute": schema.Int64Attribute{
				Optional: true, Computed: true, Default: int64default.StaticInt64(0),
			},
			"max_concurrent_dispatches": schema.Int64Attribute{
				Optional: true, Computed: true, Default: int64default.StaticInt64(0),
			},
			"status":                 schema.StringAttribute{Computed: true},
			"status_reason":          schema.StringAttribute{Computed: true},
			"authorization_revision": schema.Int64Attribute{Computed: true},
		},
	}
}

func resolvedAgentIDAttribute() schema.StringAttribute {
	return schema.StringAttribute{Computed: true, Description: "Canonical target agent ID confirmed by the Hub. This is not a request argument."}
}

func (*triggerResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var plan triggerModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !plan.ProjectID.IsUnknown() && !canonicalUUID.MatchString(plan.ProjectID.ValueString()) {
		resp.Diagnostics.AddAttributeError(path.Root("project_id"), "Invalid project UUID", "Use a canonical project UUID.")
		return
	}
	var before triggerModel
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.Get(ctx, &before)...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	sameProject := !req.State.Raw.IsNull() && plan.ProjectID.Equal(before.ProjectID)
	sourceKind := plan.Source.Attributes()["kind"]
	var configured triggerModel
	if !req.Config.Raw.IsNull() {
		resp.Diagnostics.Append(req.Config.Get(ctx, &configured)...)
		if resp.Diagnostics.HasError() {
			return
		}
		planExtensionDefaults(ctx, resp, configured, before, sameProject && text(sourceKind) == text(before.Source.Attributes()["kind"]))
	}

	if !plan.Match.IsNull() && !plan.Match.IsUnknown() {
		if !req.Config.Raw.IsNull() {
			formPath := path.Root("match").AtName("form")
			var configuredForm types.Object
			resp.Diagnostics.Append(req.Config.GetAttribute(ctx, formPath, &configuredForm)...)
			if resp.Diagnostics.HasError() {
				return
			}
			if configuredForm.IsNull() {
				form := types.ObjectNull(plan.Match.AttributeTypes(ctx)["form"].(types.ObjectType).AttrTypes)
				if sameProject && text(sourceKind) == "github" && text(before.Source.Attributes()["kind"]) == "github" {
					attrs, previous := plan.Match.Attributes(), before.Match.Attributes()
					switch {
					case containsUnknown(attrs["types"]) || containsUnknown(attrs["rules"]):
						form = types.ObjectUnknown(form.AttributeTypes(ctx))
					case previous != nil && attrs["types"].Equal(previous["types"]) && attrs["rules"].Equal(previous["rules"]):
						form = previous["form"].(types.Object)
					}
				}
				resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, formPath, form)...)
			}
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}
	if containsUnknown(configured.Actions) || containsUnknown(configured.Subject) || containsUnknown(configured.Notify) {
		return
	}
	if err := subjectFromModel(configured.Subject).ValidateCreate(); err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("subject"), "Invalid trigger subject", err.Error())
		return
	}
	if notify := notifyFromModel(configured.Notify); notify != nil &&
		notify.AgentID != "" && notify.AgentName != "" {
		resp.Diagnostics.AddAttributeError(path.Root("notify"), "Invalid notification target", "Set only one target selector: agent_id or agent_name.")
		return
	}
	resp.Diagnostics.Append(resp.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	desired, err := plan.definition()
	if err != nil {
		if !errors.Is(err, errUnknownDefinition) {
			resp.Diagnostics.AddError("Unsupported trigger definition", err.Error())
		}
		return
	}
	if !sameProject {
		return
	}
	prior, err := before.definition()
	if err != nil || !sameDefinition(prior, desired) {
		return
	}
	// Optional+computed attributes can initially make Terraform mark all
	// observations unknown, even when the finalized definition is unchanged.
	// Keep the observed values in a no-op plan without overwriting config.
	for _, field := range []string{"id", "status", "status_reason", "authorization_revision"} {
		p := path.Root(field)
		var observed attr.Value
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, p, &observed)...)
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, p, observed)...)
	}
	for i := range plan.Actions.Elements() {
		for _, field := range []string{"stored_agent_role", "agent_role_source", "effective_agent_role", "resolved_agent_id", "observed_untrusted_vars"} {
			p := path.Root("actions").AtListIndex(i).AtName(field)
			var observed attr.Value
			resp.Diagnostics.Append(req.State.GetAttribute(ctx, p, &observed)...)
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, p, observed)...)
		}
	}
	if knownValue(plan.Notify) && knownValue(before.Notify) {
		p := path.Root("notify").AtName("resolved_agent_id")
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, p, before.Notify.Attributes()["resolved_agent_id"])...)
	}
}

func planExtensionDefaults(ctx context.Context, resp *resource.ModifyPlanResponse, config, before triggerModel, retainNotify bool) {
	set := func(p path.Path, value attr.Value) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, p, value)...)
	}
	sourceKind := config.Source.Attributes()["kind"]
	for i, entry := range config.Actions.Elements() {
		a := entry.(types.Object).Attributes()
		if !knownValue(a["type"]) {
			continue
		}
		p := path.Root("actions").AtListIndex(i)
		token, offline, target := types.StringNull(), types.StringNull(), types.StringNull()
		ttl := types.Int64Null()
		switch text(a["type"]) {
		case triggerextensions.DispatchAgent:
			if knownValue(sourceKind) {
				token = types.StringValue(defaultGitHubToken(text(sourceKind)))
			} else {
				token = types.StringUnknown()
			}
		case triggerextensions.Message:
			offline = types.StringValue("skip")
			switch {
			case a["offline"].IsUnknown():
				ttl = types.Int64Unknown()
			case text(a["offline"]) == "queue":
				ttl = types.Int64Value(86400)
			}
		case triggerextensions.GitHubComment:
			target = types.StringValue("event")
		}
		for key, value := range map[string]attr.Value{"github_token": token, "offline": offline, "queue_ttl_seconds": ttl, "target": target} {
			if a[key].IsNull() {
				set(p.AtName(key), value)
			}
		}
	}
	subjectPath := path.Root("subject")
	if config.Subject.IsNull() {
		objectType := triggerSchema().Attributes["subject"].GetType().(types.ObjectType)
		set(subjectPath, types.ObjectValueMust(objectType.AttrTypes, subjectToModel(Subject{Mode: "new"}, nil)))
	} else if knownValue(config.Subject) {
		subject := config.Subject.Attributes()
		for key, value := range map[string]string{"mode": "new", "dialect": "cel"} {
			if subject[key].IsNull() {
				set(subjectPath.AtName(key), types.StringValue(value))
			}
		}
	}
	notifyPath := path.Root("notify")
	if config.Notify.IsNull() {
		if retainNotify {
			set(notifyPath, before.Notify)
		} else {
			set(notifyPath, config.Notify)
		}
	} else if knownValue(config.Notify) {
		notify := config.Notify.Attributes()
		defaults, _ := (triggerextensions.Notify{}).Normalized()
		if notify["on_outcomes"].IsNull() {
			set(notifyPath.AtName("on_outcomes"), types.ListValueMust(types.StringType, stringsToModel(defaults.OnOutcomes)))
		}
		if notify["user_notice"].IsNull() {
			set(notifyPath.AtName("user_notice"), types.BoolValue(*defaults.UserNotice))
		}
	}
}

func containsUnknown(value attr.Value) bool {
	if value.IsUnknown() {
		return true
	}
	switch value := value.(type) {
	case types.Dynamic:
		return value.UnderlyingValue() != nil && containsUnknown(value.UnderlyingValue())
	case types.Object:
		for _, child := range value.Attributes() {
			if containsUnknown(child) {
				return true
			}
		}
	case interface{ Elements() []attr.Value }:
		return slices.ContainsFunc(value.Elements(), containsUnknown)
	case types.Map:
		for _, child := range value.Elements() {
			if containsUnknown(child) {
				return true
			}
		}
	}
	return false
}
