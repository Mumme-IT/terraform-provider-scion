package githubrouting

import (
	"context"
	"sort"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type lookupClient struct{ client *hub.Client }

func (l *lookupClient) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	l.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

func installationAttribute() schema.Int64Attribute {
	return schema.Int64Attribute{Required: true, Description: installationHelp, Validators: []validator.Int64{positiveInstallation{}}}
}

func projectAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"project_id":      schema.StringAttribute{Required: true, Description: projectDescription, Validators: []validator.String{stringCheck{projectDescription, projectUUID.MatchString}}},
		"installation_id": installationAttribute(),
		"repository":      schema.StringAttribute{Required: true, Description: repoDescription, Validators: []validator.String{stringCheck{repoDescription, validRepo}}},
	}
}

// NewRepoRoutingsDataSource returns the installation-scoped routing inventory.
func NewRepoRoutingsDataSource() datasource.DataSource { return &repoRoutings{} }

type repoRoutings struct{ lookupClient }

var _ datasource.DataSourceWithConfigure = (*repoRoutings)(nil)

type repoRoutingsData struct {
	Installation types.Int64 `tfsdk:"installation_id"`
	Routes       []routeData `tfsdk:"routes"`
}

type routeData struct {
	Repository types.String   `tfsdk:"repository"`
	Status     types.String   `tfsdk:"routing_status"`
	Primary    types.String   `tfsdk:"primary_project_id"`
	Candidates []types.String `tfsdk:"reported_candidate_project_ids"`
}

func (*repoRoutings) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_github_repo_routings"
}

func (*repoRoutings) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads repository routing for one GitHub App installation. A candidate is not an explicit primary override.",
		Attributes: map[string]schema.Attribute{
			"installation_id": installationAttribute(),
			"routes": schema.ListNestedAttribute{
				Computed: true,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"repository":                     schema.StringAttribute{Computed: true},
					"routing_status":                 schema.StringAttribute{Computed: true, Description: "Hub status: none, ok, or stale_primary."},
					"primary_project_id":             schema.StringAttribute{Computed: true, Description: "Explicit primary project UUID, or null without an override. A stale UUID is retained."},
					"reported_candidate_project_ids": schema.ListAttribute{Computed: true, ElementType: types.StringType, Description: "Candidate discovery is advisory. The Hub can cache or cap these project UUIDs."},
				}},
			},
		},
	}
}

func (l *repoRoutings) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var data repoRoutingsData
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	routes, err := listRoutes(ctx, l.client, data.Installation.ValueInt64())
	if err != nil {
		resp.Diagnostics.AddError("Cannot list GitHub repository routing", err.Error())
		return
	}
	sort.Slice(routes, func(i, j int) bool { return routes[i].entry.Repo < routes[j].entry.Repo })
	data.Routes = make([]routeData, 0, len(routes))
	for _, route := range routes {
		entry := routeData{
			Repository: types.StringValue(route.entry.Repo),
			Status:     types.StringValue(route.entry.Status),
			Candidates: make([]types.String, 0, len(route.entry.Candidates)),
		}
		if route.primary != "" {
			entry.Primary = types.StringValue(route.primary)
		}
		for _, candidate := range route.entry.Candidates {
			entry.Candidates = append(entry.Candidates, types.StringValue(candidate.ID))
		}
		sort.Slice(entry.Candidates, func(i, j int) bool {
			return entry.Candidates[i].ValueString() < entry.Candidates[j].ValueString()
		})
		data.Routes = append(data.Routes, entry)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// NewProjectTriggerSourceSettingsDataSource reads shared project settings independently of trigger authoring readiness.
func NewProjectTriggerSourceSettingsDataSource() datasource.DataSource { return &sourceSettings{} }

type sourceSettings struct{ lookupClient }

var _ datasource.DataSourceWithConfigure = (*sourceSettings)(nil)

type sourceSettingsData struct {
	projectInput
	Reply               types.Bool   `tfsdk:"unmatched_command_reply"`
	TextBytes           types.Int64  `tfsdk:"unmatched_command_text_bytes"`
	ReadinessStatus     types.String `tfsdk:"readiness_status"`
	ReadinessCheckedAt  types.String `tfsdk:"readiness_checked_at"`
	RoutingStatus       types.String `tfsdk:"routing_status"`
	IsPrimary           types.Bool   `tfsdk:"is_primary"`
	MultipleProjectRepo types.Bool   `tfsdk:"multi_project_repo_warning"`
}

func (*sourceSettings) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_github_trigger_source_settings"
}

func (*sourceSettings) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attributes := projectAttributes()
	attributes["unmatched_command_reply"] = schema.BoolAttribute{Computed: true}
	attributes["unmatched_command_text_bytes"] = schema.Int64Attribute{Computed: true, Description: "Byte count only. The reply text is not stored in state."}
	attributes["readiness_status"] = schema.StringAttribute{Computed: true, Description: "GitHub App event readiness: ready, not_ready, or unavailable."}
	attributes["readiness_checked_at"] = schema.StringAttribute{Computed: true, Description: "RFC3339 timestamp from the Hub, or null if absent."}
	attributes["routing_status"] = schema.StringAttribute{Computed: true, Description: "The project view reports none, ok, stale_primary, or no status."}
	attributes["is_primary"] = schema.BoolAttribute{Computed: true}
	attributes["multi_project_repo_warning"] = schema.BoolAttribute{Computed: true}
	resp.Schema = schema.Schema{Description: "Reads shared GitHub trigger source settings without requiring a ready trigger or exposing its reply text.", Attributes: attributes}
}

func (l *sourceSettings) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var data sourceSettingsData
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	scope, err := data.projectInput.scope()
	if err != nil {
		resp.Diagnostics.AddError("Invalid project GitHub scope", err.Error())
		return
	}
	result, err := scope.readSettings(ctx, l.client)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read project GitHub trigger source settings", err.Error())
		return
	}
	data.Reply = types.BoolValue(*result.Reply)
	data.TextBytes = types.Int64Value(int64(len(*result.Text)))
	data.ReadinessStatus = types.StringValue(result.Readiness.status())
	if result.Readiness.CheckedAt != nil {
		data.ReadinessCheckedAt = timestampValue(*result.Readiness.CheckedAt)
	}
	if result.Routing.Status != "" {
		data.RoutingStatus = types.StringValue(result.Routing.Status)
	}
	data.IsPrimary = types.BoolValue(*result.Routing.IsPrimary)
	data.MultipleProjectRepo = types.BoolValue(result.warnsMultiProject())
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}
