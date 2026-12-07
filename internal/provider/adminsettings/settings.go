package adminsettings

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"sort"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	configRoute = []string{"admin", "server-config"}
	schemaRoute = []string{"admin", "server-config", "schema"}
)

// The pinned opsettings registry. Unknown sections are never projected.
var sectionNames = []string{
	"access", "lifecycle", "maintenance", "messaging", "telemetry", "auto_expose_ports",
	"quotas", "gcp_iam", "hub_observability", "branding", "uploads", "agent_secrets",
	"broker_policy", "agent_defaults", "endpoints", "github_app", "jira", "scim",
	"notifications", "project_defaults", "federation", "runtimes", "profiles",
	"harness_configs", "experiments", "artifacts", "profiling", "agent_delegation_policy",
	"chat_retention", "decision_retention", "agent_limits", "rule_proposals",
}

var schemaPath = regexp.MustCompile(`^[a-z][a-z0-9_-]*(\.[a-z][a-z0-9_-]*)*$`)

// NewServerConfigSchemaDataSource returns the read-only settings catalog.
func NewServerConfigSchemaDataSource() datasource.DataSource { return &configSchemaData{} }

type configSchemaData struct{ dataConnection }

type sectionShape struct {
	KoanfPaths      []string `tfsdk:"koanf_paths"`
	RestartRequired []string `tfsdk:"restart_required"`
	Properties      []string `tfsdk:"properties"`
}

func (*configSchemaData) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_server_config_schema"
}

func (*configSchemaData) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	strings := schema.ListAttribute{Computed: true, ElementType: types.StringType}
	resp.Schema = schema.Schema{
		Description: "Reads the known server settings catalog. Exposes structural names and restart metadata only. It never schedules a restart.",
		Attributes: map[string]schema.Attribute{
			"sections": schema.MapNestedAttribute{Computed: true, NestedObject: schema.NestedAttributeObject{
				Attributes: map[string]schema.Attribute{
					"koanf_paths": strings, "restart_required": strings, "properties": strings,
				},
			}},
		},
	}
}

func (d *configSchemaData) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	var body struct {
		Sections map[string]struct {
			KoanfPaths      []string `json:"koanf_paths"`
			RestartRequired []string `json:"restart_required"`
			Schema          struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"schema"`
		} `json:"sections"`
	}
	if err := d.get(ctx, schemaRoute, &body); err != nil {
		resp.Diagnostics.AddError("Cannot read server settings schema", err.Error())
		return
	}
	model := struct {
		Sections map[string]sectionShape `tfsdk:"sections"`
	}{Sections: make(map[string]sectionShape)}
	for _, name := range sectionNames {
		shape, ok := body.Sections[name]
		if !ok {
			continue
		}
		properties := make([]string, 0, len(shape.Schema.Properties))
		for property := range shape.Schema.Properties {
			properties = append(properties, property)
		}
		model.Sections[name] = sectionShape{
			KoanfPaths: safeSchemaNames(shape.KoanfPaths), RestartRequired: safeSchemaNames(shape.RestartRequired),
			Properties: safeSchemaNames(properties),
		}
	}
	if len(model.Sections) == 0 {
		resp.Diagnostics.AddError("Cannot read server settings schema", "The Hub returned no recognized schema sections.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
}

func safeSchemaNames(names []string) []string {
	safe := make([]string, 0, len(names))
	for _, name := range names {
		if len(name) <= 128 && schemaPath.MatchString(name) {
			safe = append(safe, name)
		}
	}
	sort.Strings(safe)
	return slices.Compact(safe)
}

type sectionMetadata struct {
	Source    string    `json:"source"`
	Origin    string    `json:"origin"`
	Revision  int64     `json:"revision"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (m sectionMetadata) valid() bool {
	switch m.Source {
	case "db":
		return m.Revision > 0 && (m.Origin == "seeded" || m.Origin == "managed")
	case "file", "default":
		return m.Revision == 0 && m.Origin == ""
	}
	return false
}

func (m sectionMetadata) managed() bool { return m.Source == "db" && m.Origin == "managed" }

type quotaFields struct {
	EnforceBrokerQuotas *bool `json:"enforce_broker_quotas"`
}

type configSnapshot struct {
	Tier         string                     `json:"settings_tier"`
	Version      string                     `json:"schema_version"`
	Metadata     map[string]sectionMetadata `json:"section_metadata"`
	EnvOverrides []string                   `json:"env_overrides"`
	Quotas       quotaFields                `json:"quotas"`
	Ports        struct {
		Enabled *bool `json:"enabled"`
	} `json:"auto_expose_ports"`
	AgentSecrets struct {
		UserScopeOnly *bool `json:"user_scope_only"`
	} `json:"agent_secrets"`
}

func (c *connection) serverConfig(ctx context.Context) (configSnapshot, error) {
	var snapshot configSnapshot
	if err := c.get(ctx, configRoute, &snapshot); err != nil {
		return configSnapshot{}, err
	}
	if snapshot.Version != "1" || (snapshot.Tier != "db" && snapshot.Tier != "file") {
		return configSnapshot{}, errors.New("the Hub did not report the supported settings schema version and backend")
	}
	return snapshot, nil
}

// NewServerConfigSectionDataSource returns the safe projection of one known settings section.
func NewServerConfigSectionDataSource() datasource.DataSource { return &configSectionData{} }

type configSectionData struct{ dataConnection }

type configSectionModel struct {
	Name                types.String `tfsdk:"name"`
	SettingsTier        types.String `tfsdk:"settings_tier"`
	Source              types.String `tfsdk:"source"`
	Origin              types.String `tfsdk:"origin"`
	Revision            types.Int64  `tfsdk:"revision"`
	EnforceBrokerQuotas types.Bool   `tfsdk:"enforce_broker_quotas"`
	AutoExposePorts     types.Bool   `tfsdk:"auto_expose_ports_enabled"`
	UserScopeOnly       types.Bool   `tfsdk:"agent_secrets_user_scope_only"`
}

func (*configSectionData) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_server_config_section"
}

func (*configSectionData) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads one known server settings section. Only allow-listed booleans and provenance can enter state. The experiments section reports provenance only; use the experiment catalog for effective values.",
		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{Required: true}, "settings_tier": schema.StringAttribute{Computed: true},
			"source": schema.StringAttribute{Computed: true}, "origin": schema.StringAttribute{Computed: true},
			"revision": schema.Int64Attribute{Computed: true}, "enforce_broker_quotas": schema.BoolAttribute{Computed: true},
			"auto_expose_ports_enabled": schema.BoolAttribute{Computed: true}, "agent_secrets_user_scope_only": schema.BoolAttribute{Computed: true},
		},
	}
}

func (d *configSectionData) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model configSectionModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := model.Name.ValueString()
	if !slices.Contains(sectionNames, name) {
		resp.Diagnostics.AddError("Unknown server settings section", "Use a section name from the supported server settings schema.")
		return
	}
	snapshot, err := d.serverConfig(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read server settings section", err.Error())
		return
	}
	model.SettingsTier = types.StringValue(snapshot.Tier)
	if snapshot.Tier == "db" {
		meta := snapshot.Metadata[name]
		if !meta.valid() {
			resp.Diagnostics.AddError("Cannot verify server settings section", "The Hub did not return recognized provenance for this section.")
			return
		}
		model.Source = types.StringValue(meta.Source)
		model.Revision = types.Int64Value(meta.Revision)
		if meta.Origin != "" {
			model.Origin = types.StringValue(meta.Origin)
		}
	}
	switch name {
	case "quotas":
		model.EnforceBrokerQuotas = types.BoolPointerValue(snapshot.Quotas.EnforceBrokerQuotas)
	case "auto_expose_ports":
		model.AutoExposePorts = types.BoolPointerValue(snapshot.Ports.Enabled)
	case "agent_secrets":
		model.UserScopeOnly = types.BoolPointerValue(snapshot.AgentSecrets.UserScopeOnly)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
}
