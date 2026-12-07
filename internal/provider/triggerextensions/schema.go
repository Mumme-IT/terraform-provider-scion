package triggerextensions

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// ActionsAttribute defines the ordered canonical action list. EncodeActions
// checks which fields are valid for each action type before a request is sent.
func ActionsAttribute() schema.ListNestedAttribute {
	return schema.ListNestedAttribute{
		Required:   true,
		Validators: []validator.List{actionCountValidator{}},
		NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
			"type":              schema.StringAttribute{Required: true, Description: "Action type: message, github.comment, dispatch_agent, or exec."},
			"agent_id":          schema.StringAttribute{Optional: true},
			"agent_name":        schema.StringAttribute{Optional: true},
			"message":           schema.StringAttribute{Optional: true},
			"interrupt":         schema.BoolAttribute{Optional: true},
			"plain":             schema.BoolAttribute{Optional: true},
			"wake":              schema.BoolAttribute{Optional: true},
			"offline":           schema.StringAttribute{Optional: true, Computed: true},
			"queue_ttl_seconds": schema.Int64Attribute{Optional: true, Computed: true},
			"body":              schema.StringAttribute{Optional: true},
			"target":            schema.StringAttribute{Optional: true, Computed: true},
			"reply_in_thread":   schema.BoolAttribute{Optional: true},
			"name_conflict":     schema.StringAttribute{Optional: true},
			"template":          schema.StringAttribute{Optional: true},
			"task":              schema.StringAttribute{Optional: true},
			"branch":            schema.StringAttribute{Optional: true},
			"labels":            schema.MapAttribute{Optional: true, ElementType: types.StringType},
			"ephemeral":         schema.BoolAttribute{Optional: true},
			"github_token": schema.StringAttribute{Optional: true, Computed: true,
				Description: "GitHub credential mode for dispatch_agent. Defaults to installation for GitHub and user_preferred for webhook."},
			"agent_role":           schema.StringAttribute{Optional: true},
			"agent_role_source":    schema.StringAttribute{Computed: true},
			"effective_agent_role": schema.StringAttribute{Computed: true},
			"reuse_message":        schema.StringAttribute{Optional: true},
			"ack_comment": schema.SingleNestedAttribute{
				Optional: true,
				Attributes: map[string]schema.Attribute{
					"body": schema.StringAttribute{Required: true},
				},
			},
			"untrusted_vars": schema.ListAttribute{
				Optional: true, ElementType: types.StringType,
				Description: "Omit to let the Hub derive opt-ins. For message and dispatch_agent, an explicit empty list requests no opt-ins.",
			},
			"no_auth": schema.BoolAttribute{Optional: true},
			"command": schema.ListAttribute{
				Optional: true, Sensitive: true, ElementType: types.StringType,
				Description: "Declarative exec argument vector. The Hub requires live agent.attach to disclose it.",
			},
			"timeout_seconds": schema.Int64Attribute{Optional: true},
			"context_attributes": schema.SetAttribute{
				Optional: true, ElementType: types.StringType,
				Description: "Event attribute keys that the Hub can include in trigger execution context.",
			},
		}},
	}
}

func SubjectAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional: true,
		Computed: true,
		Attributes: map[string]schema.Attribute{
			"mode":            schema.StringAttribute{Optional: true, Computed: true},
			"dialect":         schema.StringAttribute{Optional: true, Computed: true},
			"expr":            schema.StringAttribute{Optional: true},
			"coalesce_window": schema.StringAttribute{Optional: true},
		},
	}
}

func NotifyAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional:    true,
		Description: "Failure notifications. The Hub can disable delivery but does not support deleting an existing notification policy with a null patch.",
		Attributes: map[string]schema.Attribute{
			"on_outcomes": schema.ListAttribute{Optional: true, Computed: true, ElementType: types.StringType},
			"user_notice": schema.BoolAttribute{Optional: true, Computed: true},
			"agent_id":    schema.StringAttribute{Optional: true},
			"agent_name":  schema.StringAttribute{Optional: true},
		},
	}
}

func PresetFormAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional:    true,
		Description: "Metadata from a preset compile. Omit when making custom changes to match rules or event types.",
		Attributes: map[string]schema.Attribute{
			"preset":  schema.StringAttribute{Required: true},
			"version": schema.Int64Attribute{Required: true},
			"fields": schema.DynamicAttribute{
				Required:   true,
				Validators: []validator.Dynamic{presetFieldsValidator{}},
			},
		},
	}
}

type actionCountValidator struct{}

func (actionCountValidator) Description(context.Context) string {
	return fmt.Sprintf("Specify between 1 and %d trigger actions.", MaxActions)
}

func (v actionCountValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v actionCountValidator) ValidateList(ctx context.Context, req validator.ListRequest, resp *validator.ListResponse) {
	if !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() && validateActionCount(len(req.ConfigValue.Elements())) != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid number of trigger actions", v.Description(ctx))
	}
}

type presetFieldsValidator struct{}

func (presetFieldsValidator) Description(context.Context) string {
	return "Specify an object of preset fields."
}

func (v presetFieldsValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v presetFieldsValidator) ValidateDynamic(ctx context.Context, req validator.DynamicRequest, resp *validator.DynamicResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() || req.ConfigValue.IsUnderlyingValueUnknown() {
		return
	}
	switch req.ConfigValue.UnderlyingValue().(type) {
	case types.Object, types.Map:
	default:
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid preset fields", v.Description(ctx))
	}
}
