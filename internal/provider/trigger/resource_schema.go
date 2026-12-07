package trigger

import (
	"context"
	"errors"
	"slices"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/preset"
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
	actions := preset.DispatchActionsAttribute()
	token := actions.NestedObject.Attributes["github_token"].(schema.StringAttribute)
	token.Default = nil
	token.Description = "GitHub credential mode. Defaults to installation for GitHub and user_preferred for webhook."
	actions.NestedObject.Attributes["github_token"] = token
	actions.NestedObject.Attributes["stored_agent_role"] = schema.StringAttribute{Computed: true, Description: "Agent role stored by the Hub."}
	actions.NestedObject.Attributes["agent_role_source"] = schema.StringAttribute{Computed: true, Description: "How the Hub chose the stored agent role."}
	actions.NestedObject.Attributes["effective_agent_role"] = schema.StringAttribute{Computed: true, Description: "Agent role currently allowed by the Hub."}

	return schema.Schema{
		Description: "Manages a GitHub or webhook trigger with literal dispatch_agent actions. New triggers are active. Status is read-only. Use a single writer: Delete does not use compare-and-swap, and concurrent metadata updates may retain the same revision.",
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
			"subject": preset.SubjectAttribute(),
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
	if sourceKind != nil && !sourceKind.IsUnknown() && !req.Config.Raw.IsNull() {
		for i := range plan.Actions.Elements() {
			tokenPath := path.Root("actions").AtListIndex(i).AtName("github_token")
			var configured types.String
			resp.Diagnostics.Append(req.Config.GetAttribute(ctx, tokenPath, &configured)...)
			if configured.IsNull() {
				resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, tokenPath, types.StringValue(defaultGitHubToken(text(sourceKind))))...)
			}
		}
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
	if !req.Config.Raw.IsNull() {
		var configuredSubject types.Object
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("subject"), &configuredSubject)...)
		if resp.Diagnostics.HasError() || containsUnknown(configuredSubject) {
			return
		}
	}
	// The Hub can return a known "new" mode even when the caller omits subject.
	// Leave observations unknown, but validate any fully known definition.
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
	subjectPath := path.Root("subject")
	if plan.Subject.IsUnknown() {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, subjectPath, before.Subject)...)
	} else if !plan.Subject.IsNull() && plan.Subject.Attributes()["mode"].IsUnknown() {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, subjectPath.AtName("mode"), before.Subject.Attributes()["mode"])...)
	}
	for i := range plan.Actions.Elements() {
		for _, field := range []string{"stored_agent_role", "agent_role_source", "effective_agent_role"} {
			p := path.Root("actions").AtListIndex(i).AtName(field)
			var observed types.String
			resp.Diagnostics.Append(req.State.GetAttribute(ctx, p, &observed)...)
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, p, observed)...)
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
