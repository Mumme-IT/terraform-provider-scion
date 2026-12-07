// Package preset connects Terraform's trigger preset data source to the Hub compiler.
package preset

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const compilePath = "/trigger-presets/compile"
const formVersion = 1

// CompilePOST sends a JSON POST to the API-relative compile path and decodes the
// response. ProviderData is the configured Hub client. Errors must be safe to
// display as Terraform diagnostics.
type CompilePOST func(ctx context.Context, providerData any, path string, body, result any) error

// NewDataSource returns the trigger preset data source with its Compile binding.
func NewDataSource(post CompilePOST) datasource.DataSource {
	return &dataSource{post: post}
}

type dataSource struct {
	post         CompilePOST
	providerData any
}

var _ datasource.DataSourceWithConfigure = (*dataSource)(nil)

type model struct {
	Preset  types.String  `tfsdk:"preset"`
	Fields  types.Dynamic `tfsdk:"fields"`
	Types   []string      `tfsdk:"types"`
	Rules   []rule        `tfsdk:"rules"`
	Subject *subject      `tfsdk:"subject"`
	Form    *form         `tfsdk:"form"`
}

type rule struct {
	Dialect string `json:"dialect" tfsdk:"dialect"`
	Expr    string `json:"expr" tfsdk:"expr"`
}

type subject struct {
	Mode           *string `json:"mode" tfsdk:"mode"`
	Dialect        *string `json:"dialect" tfsdk:"dialect"`
	Expr           *string `json:"expr" tfsdk:"expr"`
	CoalesceWindow *string `json:"coalesce_window" tfsdk:"coalesce_window"`
}

type form struct {
	Preset  string        `tfsdk:"preset"`
	Version int64         `tfsdk:"version"`
	Fields  types.Dynamic `tfsdk:"fields"`
}

type compileRequest struct {
	Preset string         `json:"preset"`
	Fields map[string]any `json:"fields"`
}

type compileResponse struct {
	Match struct {
		Types []string `json:"types"`
		Rules []rule   `json:"rules"`
	} `json:"match"`
	Subject *subject        `json:"subject"`
	Form    json.RawMessage `json:"form"`
}

func (*dataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_trigger_preset"
}

func (*dataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Compiles a Hub trigger preset without storing a trigger.",
		Attributes: map[string]schema.Attribute{
			"preset": schema.StringAttribute{Required: true, Description: "Hub preset identifier."},
			"fields": schema.DynamicAttribute{
				Optional: true, Validators: []validator.Dynamic{objectValidator{}},
				Description: "An object of preset fields. The compiler receives the field types unchanged.",
			},
			"types": schema.SetAttribute{Computed: true, ElementType: types.StringType},
			"rules": schema.ListNestedAttribute{
				Computed: true,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"dialect": schema.StringAttribute{Computed: true},
					"expr":    schema.StringAttribute{Computed: true},
				}},
			},
			"subject": schema.SingleNestedAttribute{
				Computed: true,
				Attributes: map[string]schema.Attribute{
					"mode":            schema.StringAttribute{Computed: true},
					"dialect":         schema.StringAttribute{Computed: true},
					"expr":            schema.StringAttribute{Computed: true},
					"coalesce_window": schema.StringAttribute{Computed: true},
				},
			},
			"form": schema.SingleNestedAttribute{
				Computed: true,
				Attributes: map[string]schema.Attribute{
					"preset":  schema.StringAttribute{Computed: true},
					"version": schema.Int64Attribute{Computed: true},
					"fields":  schema.DynamicAttribute{Computed: true},
				},
			},
		},
	}
}

func (d *dataSource) Configure(_ context.Context, req datasource.ConfigureRequest, _ *datasource.ConfigureResponse) {
	d.providerData = req.ProviderData
}

func (d *dataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var state model
	resp.Diagnostics.Append(req.Config.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if d.post == nil || d.providerData == nil {
		resp.Diagnostics.AddError("Hub compiler not configured", "Configure the Scion provider before reading trigger presets.")
		return
	}
	presetID := strings.TrimSpace(state.Preset.ValueString())
	if presetID == "" {
		resp.Diagnostics.AddAttributeError(path.Root("preset"), "Invalid preset", "Specify a Hub preset identifier.")
		return
	}
	fields, err := toJSON(state.Fields)
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("fields"), "Invalid preset fields", err.Error())
		return
	}
	object, ok := fields.(map[string]any)
	if fields != nil && !ok {
		resp.Diagnostics.AddAttributeError(path.Root("fields"), "Invalid preset fields", objectValidator{}.Description(ctx))
		return
	}
	if object == nil {
		object = map[string]any{}
	}

	var result compileResponse
	if err := d.post(ctx, d.providerData, compilePath, compileRequest{
		Preset: presetID,
		Fields: object,
	}, &result); err != nil {
		resp.Diagnostics.AddError("Cannot compile trigger preset", err.Error())
		return
	}
	if len(result.Match.Types) == 0 || len(result.Match.Rules) == 0 ||
		result.Subject == nil || result.Subject.Mode == nil || *result.Subject.Mode == "" {
		resp.Diagnostics.AddError("Incomplete compiled preset", "The Hub compiler must return event types, rules, and a subject mode.")
		return
	}
	state.Form, err = decodeForm(ctx, result.Form, presetID)
	if err != nil {
		resp.Diagnostics.AddError("Invalid compiled preset form", err.Error())
		return
	}

	state.Types = result.Match.Types
	state.Rules = result.Match.Rules
	state.Subject = result.Subject
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}
