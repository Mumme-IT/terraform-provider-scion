package scim

import (
	"context"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
)

var _ datasource.DataSourceWithConfigure = (*configDataSource)(nil)

type configDataSource struct {
	connection
}

// The same fields appear in the effective readback and in the partial update.
// Pointers preserve absent fields and distinguish them from explicit false.
type configValues struct {
	Enabled            *bool   `json:"enabled,omitempty" tfsdk:"enabled"`
	DefaultRole        *string `json:"default_role,omitempty" tfsdk:"default_role"`
	MaxTokens          *int64  `json:"max_tokens,omitempty" tfsdk:"max_tokens"`
	TokenMaxExpiryDays *int64  `json:"token_max_expiry_days,omitempty" tfsdk:"token_max_expiry_days"`
	RateLimitPerMinute *int64  `json:"rate_limit_per_minute,omitempty" tfsdk:"rate_limit_per_minute"`
	DeleteMode         *string `json:"delete_mode,omitempty" tfsdk:"delete_mode"`
}

func configRoute() []string {
	return []string{"admin", "scim", "config"}
}

func (v configValues) complete() bool {
	return v.Enabled != nil && v.DefaultRole != nil && v.MaxTokens != nil &&
		v.TokenMaxExpiryDays != nil && v.RateLimitPerMinute != nil && v.DeleteMode != nil
}

// NewConfigDataSource returns the effective SCIM admin configuration data source.
func NewConfigDataSource() datasource.DataSource {
	return &configDataSource{}
}

func (*configDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_scim_config"
}

func (*configDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads effective SCIM provisioning settings. Requires the hub.scim_provisioning experiment and hub.scim.read. The result does not distinguish defaults from stored overrides.",
		Attributes: map[string]schema.Attribute{
			"enabled":               schema.BoolAttribute{Computed: true, Description: "Whether SCIM provisioning is enabled, distinct from the experiment gate."},
			"default_role":          schema.StringAttribute{Computed: true},
			"max_tokens":            schema.Int64Attribute{Computed: true},
			"token_max_expiry_days": schema.Int64Attribute{Computed: true},
			"rate_limit_per_minute": schema.Int64Attribute{Computed: true},
			"delete_mode":           schema.StringAttribute{Computed: true},
		},
	}
}

func (d *configDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.configure(req.ProviderData, &resp.Diagnostics)
}

func (d *configDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	if !d.ready(&resp.Diagnostics) {
		return
	}
	var result configValues
	response, err := d.client.Do(ctx, hub.Request{Method: http.MethodGet, Segments: configRoute()}, &result)
	if !readSucceeded(&resp.Diagnostics, "Cannot read SCIM configuration", scimGate, scimRead, response, err) {
		return
	}
	if !result.complete() {
		resp.Diagnostics.AddError("Incomplete SCIM configuration", "The Hub did not return all effective SCIM settings.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &result)...)
}
