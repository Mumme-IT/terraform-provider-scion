package githubapp

import (
	"context"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewAppDataSource returns the Hub GitHub App status and readiness data source.
func NewAppDataSource() datasource.DataSource {
	return &appDataSource{}
}

type appDataSource struct{ dataSourceClient }

type appMetadata struct {
	AppID                     *int64             `json:"app_id" tfsdk:"app_id"`
	APIBaseURL                *string            `json:"api_base_url" tfsdk:"api_base_url"`
	WebhooksEnabled           *bool              `json:"webhooks_enabled" tfsdk:"webhooks_enabled"`
	Configured                *bool              `json:"configured" tfsdk:"configured"`
	HasPrivateKey             *bool              `json:"has_private_key" tfsdk:"has_private_key"`
	PrivateKeySource          *string            `json:"private_key_source" tfsdk:"private_key_source"`
	PrivateKeyOverridesSecret bool               `json:"private_key_overrides_secret" tfsdk:"private_key_overrides_secret"`
	HasWebhookSecret          *bool              `json:"has_webhook_secret" tfsdk:"has_webhook_secret"`
	InstallationURL           *string            `json:"installation_url" tfsdk:"installation_url"`
	ExtraReposPolicy          *string            `json:"extra_repos_policy" tfsdk:"extra_repos_policy"`
	RateLimit                 *rateLimit         `json:"rate_limit" tfsdk:"rate_limit"`
	Triggers                  *triggersReadiness `json:"triggers" tfsdk:"triggers"`
}

type rateLimit struct {
	Limit     int64  `json:"limit" tfsdk:"limit"`
	Remaining int64  `json:"remaining" tfsdk:"remaining"`
	Used      int64  `json:"used" tfsdk:"used"`
	Reset     string `json:"reset" tfsdk:"reset"`
}

type triggersReadiness struct {
	Ready              bool     `json:"ready" tfsdk:"ready"`
	WebhooksEnabled    bool     `json:"webhooks_enabled" tfsdk:"webhooks_enabled"`
	HasWebhookSecret   bool     `json:"has_webhook_secret" tfsdk:"has_webhook_secret"`
	MissingEvents      []string `json:"missing_events" tfsdk:"missing_events"`
	MissingPermissions []string `json:"missing_permissions" tfsdk:"missing_permissions"`
	AppSlug            string   `json:"app_slug" tfsdk:"app_slug"`
	CheckedAt          *string  `json:"checked_at" tfsdk:"checked_at"`
	Error              *string  `json:"error" tfsdk:"error"`
}

func (*appDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_github_app"
}

func (*appDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads the Hub's GitHub App metadata and trigger readiness, without key or secret contents. Requires " + readPermission + " in Hub scope.",
		Attributes: map[string]schema.Attribute{
			"app_id":                       schema.Int64Attribute{Computed: true, Description: "Numeric GitHub App ID, or zero when no ID is configured."},
			"api_base_url":                 schema.StringAttribute{Computed: true, Description: "Configured GitHub API URL, with user information, query and fragment removed."},
			"webhooks_enabled":             schema.BoolAttribute{Computed: true},
			"configured":                   schema.BoolAttribute{Computed: true, Description: "The Hub has both an app ID and a private key. This alone does not establish trigger readiness."},
			"has_private_key":              schema.BoolAttribute{Computed: true},
			"private_key_source":           schema.StringAttribute{Computed: true, Description: "Active key source (config, file, or secret), if any."},
			"private_key_overrides_secret": schema.BoolAttribute{Computed: true},
			"has_webhook_secret":           schema.BoolAttribute{Computed: true},
			"installation_url":             schema.StringAttribute{Computed: true, Description: "Installation URL with user information, query and fragment removed."},
			"extra_repos_policy":           schema.StringAttribute{Computed: true},
			"rate_limit": schema.SingleNestedAttribute{
				Computed:    true,
				Description: "The Hub's last rate limit snapshot, when available.",
				Attributes: map[string]schema.Attribute{
					"limit":     schema.Int64Attribute{Computed: true},
					"remaining": schema.Int64Attribute{Computed: true},
					"used":      schema.Int64Attribute{Computed: true},
					"reset":     schema.StringAttribute{Computed: true},
				},
			},
			"triggers": schema.SingleNestedAttribute{
				Computed:    true,
				Description: "Hub-level trigger readiness. Absent when a trigger gate is disabled.",
				Attributes: map[string]schema.Attribute{
					"ready":               schema.BoolAttribute{Computed: true},
					"webhooks_enabled":    schema.BoolAttribute{Computed: true},
					"has_webhook_secret":  schema.BoolAttribute{Computed: true},
					"missing_events":      schema.ListAttribute{Computed: true, ElementType: types.StringType},
					"missing_permissions": schema.ListAttribute{Computed: true, ElementType: types.StringType},
					"app_slug":            schema.StringAttribute{Computed: true},
					"checked_at":          schema.StringAttribute{Computed: true},
					"error":               schema.StringAttribute{Computed: true, Description: "Safe summary of a readiness check failure."},
				},
			},
		},
	}
}

func (d *appDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	var result appMetadata
	if !request(ctx, d.client, hub.Request{
		Method:   http.MethodGet,
		Segments: []string{"github-app"},
	}, &result, "Cannot read Hub GitHub App metadata", &resp.Diagnostics) {
		return
	}
	if result.AppID == nil || result.Configured == nil || result.WebhooksEnabled == nil || result.HasPrivateKey == nil || result.HasWebhookSecret == nil {
		resp.Diagnostics.AddError("Incomplete Hub GitHub App metadata", "The Hub did not return the application ID and configuration status.")
		return
	}
	result.APIBaseURL = metadataURL(result.APIBaseURL)
	result.InstallationURL = metadataURL(result.InstallationURL)
	if result.PrivateKeySource != nil {
		switch *result.PrivateKeySource {
		case "config", "file", "secret":
		default:
			result.PrivateKeySource = nil
		}
	}
	if result.Triggers != nil {
		if result.Triggers.MissingEvents == nil {
			result.Triggers.MissingEvents = []string{}
		}
		if result.Triggers.MissingPermissions == nil {
			result.Triggers.MissingPermissions = []string{}
		}
		if result.Triggers.Error != nil {
			message := "The Hub could not verify GitHub App trigger readiness."
			result.Triggers.Error = &message
			resp.Diagnostics.AddWarning("GitHub App trigger readiness check failed", message)
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &result)...)
}
