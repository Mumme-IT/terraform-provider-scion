package projectsettings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	aschema "github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// The provider exposes only these typed scalar settings. The resolved endpoint
// also returns raw annotations and other configuration, which never enter state.
var settingFields = []struct {
	name, wire, annotation string
	boolean                bool
	min, max               int64
}{
	{"default_thinking_level", "defaultThinkingLevel", "scion.io/default-thinking-level", false, 1, 100},
	{"default_max_turns", "defaultMaxTurns", "scion.io/default-max-turns", false, 0, 1<<63 - 1},
	{"default_max_model_calls", "defaultMaxModelCalls", "scion.io/default-max-model-calls", false, 0, 1<<63 - 1},
	{"telemetry_enabled", "telemetryEnabled", "scion.io/telemetry-enabled", true, 0, 0},
	{"auto_expose_ports_enabled", "autoExposePortsEnabled", "scion.io/auto-expose-ports-enabled", true, 0, 0},
}

type settingsDataSource struct{ connection }

// NewProjectSettingsDataSource observes explicit project settings and Hub defaults.
func NewProjectSettingsDataSource() datasource.DataSource { return &settingsDataSource{} }

type settingsEntry struct {
	ProjectSet   *bool           `json:"projectSet"`
	ProjectValue *string         `json:"projectValue"`
	HubDefault   string          `json:"hubDefault"`
	HubValue     json.RawMessage `json:"hubValue"`
	Ceiling      json.RawMessage `json:"ceiling"`
	LockedBy     *string         `json:"lockedBy"`
	Effective    json.RawMessage `json:"effective"`
	StoredValue  json.RawMessage `json:"storedValue"`
}

type settingState struct {
	ProjectSet   types.Bool   `tfsdk:"project_set"`
	ProjectValue types.String `tfsdk:"project_value"`
	HubDefault   types.String `tfsdk:"hub_default"`
	HubValue     types.String `tfsdk:"hub_value"`
	Ceiling      types.String `tfsdk:"ceiling"`
	LockedBy     types.String `tfsdk:"locked_by"`
	Effective    types.String `tfsdk:"effective"`
	StoredValue  types.String `tfsdk:"stored_value"`
}

type resolvedSettings struct {
	Revision *int64                   `json:"revision"`
	Settings map[string]settingsEntry `json:"settings"`
}

func (c connection) resolvedSettings(ctx context.Context, project string) (int64, map[string]settingState, error) {
	var result resolvedSettings
	if err := c.get(ctx, projectRoute(project, "settings", "resolved"), &result); err != nil {
		return 0, nil, err
	}
	if result.Revision == nil || *result.Revision < 0 {
		return 0, nil, errors.New("the Hub did not return a valid settings revision")
	}
	states := make(map[string]settingState, len(settingFields))
	for _, field := range settingFields {
		entry := result.Settings[field.annotation]
		value, err := entry.state(field.boolean, field.min, field.max)
		if err != nil {
			return 0, nil, fmt.Errorf("%s: %w", field.name, err)
		}
		states[field.name] = value
	}
	return *result.Revision, states, nil
}

func (*settingsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_settings"
}

func (*settingsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads five scalar project settings and their Hub defaults. Hub defaults are hints, not effective values. Values are decimal or boolean strings; null means the corresponding value was not reported.",
		Attributes: map[string]schema.Attribute{
			"project_id": schema.StringAttribute{Required: true, Description: "Canonical project UUID."},
			"revision":   schema.Int64Attribute{Computed: true, Description: "Settings revision for the explicit set action."},
			"settings": schema.MapNestedAttribute{
				Computed: true, Description: "Allowlisted settings keyed by their Terraform argument names.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"project_set":   schema.BoolAttribute{Computed: true},
					"project_value": schema.StringAttribute{Computed: true},
					"hub_default":   schema.StringAttribute{Computed: true, Description: "One of present, absent, or unknown."},
					"hub_value":     schema.StringAttribute{Computed: true},
					"ceiling":       schema.StringAttribute{Computed: true},
					"locked_by":     schema.StringAttribute{Computed: true},
					"effective":     schema.StringAttribute{Computed: true, Description: "Reported only for a setting locked by the Hub."},
					"stored_value":  schema.StringAttribute{Computed: true, Description: "The project value shadowed by a Hub lock, when reported."},
				}},
			},
		},
	}
}

func (d *settingsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.configure(req.ProviderData, &resp.Diagnostics)
}

func (d *settingsDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var state struct {
		ProjectID types.String            `tfsdk:"project_id"`
		Revision  types.Int64             `tfsdk:"revision"`
		Settings  map[string]settingState `tfsdk:"settings"`
	}
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, projectIDPath, &state.ProjectID)...)
	if resp.Diagnostics.HasError() || !validProject(state.ProjectID.ValueString(), &resp.Diagnostics) {
		return
	}
	revision, settings, err := d.resolvedSettings(ctx, state.ProjectID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Cannot read project settings", err.Error())
		return
	}
	state.Revision, state.Settings = types.Int64Value(revision), settings
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (e settingsEntry) state(boolean bool, min, max int64) (settingState, error) {
	var out settingState
	if e.ProjectSet == nil || *e.ProjectSet != (e.ProjectValue != nil) ||
		(e.HubDefault != "present" && e.HubDefault != "absent" && e.HubDefault != "unknown") ||
		(e.LockedBy != nil && *e.LockedBy != "hub") {
		return out, errors.New("invalid or missing setting metadata")
	}
	out.ProjectSet, out.HubDefault = types.BoolPointerValue(e.ProjectSet), types.StringValue(e.HubDefault)
	out.LockedBy = types.StringPointerValue(e.LockedBy)
	if e.ProjectValue != nil {
		value, ok := normalizedScalar(*e.ProjectValue, boolean, min, max)
		if !ok {
			return out, errors.New("invalid explicit project value")
		}
		out.ProjectValue = types.StringValue(value)
	}
	for _, field := range []struct {
		raw  json.RawMessage
		dest *types.String
	}{{e.HubValue, &out.HubValue}, {e.Ceiling, &out.Ceiling}, {e.Effective, &out.Effective}, {e.StoredValue, &out.StoredValue}} {
		if len(field.raw) == 0 || string(field.raw) == "null" {
			continue
		}
		value, ok := normalizedScalar(string(field.raw), boolean, min, max)
		if !ok {
			return out, errors.New("invalid Hub setting value")
		}
		*field.dest = types.StringValue(value)
	}
	if (e.HubDefault == "present") != !out.HubValue.IsNull() || (e.LockedBy != nil) != !out.Effective.IsNull() ||
		(e.LockedBy == nil && !out.StoredValue.IsNull()) {
		return out, errors.New("inconsistent Hub setting metadata")
	}
	return out, nil
}

func normalizedScalar(value string, boolean bool, min, max int64) (string, bool) {
	if boolean {
		v, err := strconv.ParseBool(value)
		return strconv.FormatBool(v), err == nil
	}
	v, err := strconv.ParseInt(value, 10, 64)
	return strconv.FormatInt(v, 10), err == nil && v >= min && v <= max
}

type settingsSetAction struct{ connection }

// NewProjectSettingsSetAction changes only explicitly supplied scalar overrides.
func NewProjectSettingsSetAction() action.Action { return &settingsSetAction{} }

func (*settingsSetAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_settings_set"
}

func (*settingsSetAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	attrs := map[string]aschema.Attribute{
		"project_id":        aschema.StringAttribute{Required: true, Description: "Canonical project UUID."},
		"expected_revision": aschema.Int64Attribute{Required: true, Description: "Revision observed before deciding to make this change."},
	}
	for _, field := range settingFields {
		if field.boolean {
			attrs[field.name] = aschema.BoolAttribute{Optional: true}
		} else {
			attrs[field.name] = aschema.Int64Attribute{Optional: true}
		}
	}
	resp.Schema = aschema.Schema{Attributes: attrs, Description: "Sets only the supplied project settings, with revision protection. Omitted values remain untouched. Does not copy or reset inherited defaults."}
}

func (a *settingsSetAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.configure(req.ProviderData, &resp.Diagnostics)
}

func (a *settingsSetAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	id, revision, ok := actionTarget(ctx, req, resp)
	if !ok {
		return
	}
	body := map[string]any{"expected_revision": revision}
	expected := make(map[string]string)
	for _, field := range settingFields {
		value, err := settingArgument(ctx, req, resp, field.name, field.boolean)
		if resp.Diagnostics.HasError() {
			return
		}
		if err != nil {
			resp.Diagnostics.AddError("Invalid project setting", field.name+": "+err.Error())
			return
		}
		switch v := value.(type) {
		case bool:
			expected[field.wire] = strconv.FormatBool(v)
		case int64:
			if v < field.min || v > field.max {
				resp.Diagnostics.AddError("Project setting out of range", "Check the supported range for "+field.name+".")
				return
			}
			expected[field.wire] = strconv.FormatInt(v, 10)
		default:
			continue
		}
		body[field.wire] = value
	}
	if len(expected) == 0 {
		resp.Diagnostics.AddError("No project setting selected", "Supply at least one project setting to change.")
		return
	}
	current, _, err := a.resolvedSettings(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify project settings before update", err.Error())
		return
	}
	if current != revision {
		resp.Diagnostics.AddError("Project settings revision changed", "Read project settings and confirm the new revision before invoking again.")
		return
	}
	var result map[string]json.RawMessage
	if err := a.request(ctx, hub.Request{Method: http.MethodPut, Segments: projectRoute(id, "settings"), Body: body}, http.StatusOK, &result); err != nil {
		resp.Diagnostics.AddError("Cannot confirm project settings update", err.Error()+" Read project settings before invoking again.")
		return
	}
	if string(result["revision"]) == strconv.FormatInt(revision+1, 10) {
		for key, value := range expected {
			if string(result[key]) != value {
				resp.Diagnostics.AddError("Project settings update not confirmed", "Read project settings before invoking again.")
				return
			}
		}
		if warnings := string(result["warnings"]); warnings != "" && warnings != "null" && warnings != "[]" {
			resp.Diagnostics.AddWarning("The Hub reported project settings warnings", "The update was confirmed. Review its warnings through a trusted Hub interface.")
		}
		return
	}
	resp.Diagnostics.AddError("Project settings revision not confirmed", "Read project settings before invoking again.")
}
