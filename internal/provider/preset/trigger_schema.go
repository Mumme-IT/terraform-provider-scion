package preset

import (
	"context"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// MatchAttribute defines the GitHub trigger match, with explicit rule ordering.
func MatchAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Required: true,
		Attributes: map[string]schema.Attribute{
			"types": schema.SetAttribute{Required: true, ElementType: types.StringType},
			"rules": schema.ListNestedAttribute{
				Required: true,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"dialect": schema.StringAttribute{Required: true},
					"expr":    schema.StringAttribute{Required: true},
				}},
			},
			"form": schema.SingleNestedAttribute{
				Optional:    true,
				Description: "Metadata from a preset compile. Omit this attribute when customizing the compiled rules.",
				Attributes: map[string]schema.Attribute{
					"preset": schema.StringAttribute{Required: true, Validators: []validator.String{stringCheck{
						summary: "Invalid form preset", description: "Specify a Hub preset identifier.",
						valid: func(value string) bool { return strings.TrimSpace(value) != "" },
					}}},
					"version": schema.Int64Attribute{Required: true, Validators: []validator.Int64{formVersionValidator{}}},
					"fields": schema.DynamicAttribute{
						Required: true, Validators: []validator.Dynamic{objectValidator{}},
					},
				},
			},
		},
	}
}

// SubjectAttribute defines the trigger subject. If omitted, the Hub resolves it.
func SubjectAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional: true,
		Computed: true,
		Attributes: map[string]schema.Attribute{
			"mode":            schema.StringAttribute{Optional: true, Computed: true},
			"dialect":         schema.StringAttribute{Optional: true},
			"expr":            schema.StringAttribute{Optional: true},
			"coalesce_window": schema.StringAttribute{Optional: true},
		},
	}
}

// DispatchActionsAttribute defines the minimal GitHub dispatch_agent action list.
func DispatchActionsAttribute() schema.ListNestedAttribute {
	return schema.ListNestedAttribute{
		Required:   true,
		Validators: []validator.List{actionsCountValidator{}},
		NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
			"type": schema.StringAttribute{Required: true, Validators: []validator.String{stringCheck{
				summary:     "Unsupported trigger action",
				description: "The supported action type is dispatch_agent.",
				valid:       func(value string) bool { return value == "dispatch_agent" },
			}}},
			"template": schema.StringAttribute{Required: true, Validators: []validator.String{stringCheck{
				summary:     "Invalid dispatch template",
				description: "Specify a literal template name, slug, or ID without a path or Scion interpolation.",
				valid:       isLiteralTemplate,
			}}},
			"task": schema.StringAttribute{Required: true, Validators: []validator.String{stringCheck{
				summary:     "Invalid dispatch task",
				description: "Specify a task of at most 16 KiB.",
				valid:       func(value string) bool { return len(value) <= 16*1024 },
			}}},
			"github_token": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString("installation"),
				Validators: []validator.String{stringCheck{
					summary:     "Invalid GitHub token strategy",
					description: "Specify installation or user_preferred.",
					valid:       func(value string) bool { return value == "installation" || value == "user_preferred" },
				}},
			},
			"agent_role": schema.StringAttribute{Optional: true},
		}},
	}
}

func isLiteralTemplate(value string) bool {
	return utf8.ValidString(value) && filepath.IsLocal(value) &&
		!strings.ContainsAny(value, "/\\\x00") && !strings.HasPrefix(value, ":") &&
		!strings.Contains(value, "${") && value != "." && value != ".."
}

type stringCheck struct {
	summary     string
	description string
	valid       func(string) bool
}

func (v stringCheck) Description(context.Context) string { return v.description }

func (v stringCheck) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v stringCheck) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() && !v.valid(req.ConfigValue.ValueString()) {
		resp.Diagnostics.AddAttributeError(req.Path, v.summary, v.Description(ctx))
	}
}

type formVersionValidator struct{}

func (formVersionValidator) Description(context.Context) string {
	return "Specify version 1 for the preset form."
}

func (v formVersionValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v formVersionValidator) ValidateInt64(ctx context.Context, req validator.Int64Request, resp *validator.Int64Response) {
	if !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() && req.ConfigValue.ValueInt64() != formVersion {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid preset form version", v.Description(ctx))
	}
}

type actionsCountValidator struct{}

func (actionsCountValidator) Description(context.Context) string {
	return "Specify between 1 and 8 trigger actions."
}

func (v actionsCountValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v actionsCountValidator) ValidateList(ctx context.Context, req validator.ListRequest, resp *validator.ListResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if count := len(req.ConfigValue.Elements()); count < 1 || count > 8 {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid number of trigger actions", v.Description(ctx))
	}
}
