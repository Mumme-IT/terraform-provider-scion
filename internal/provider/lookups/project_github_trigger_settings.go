package lookups

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var _ datasource.DataSourceWithConfigure = (*projectGitHubTriggerSettingsDataSource)(nil)

type projectGitHubTriggerSettingsDataSource struct {
	lookupDataSource
}

type projectGitHubTriggerSettingsModel struct {
	ProjectID        types.String `tfsdk:"project_id"`
	Repository       types.String `tfsdk:"repository"`
	InstallationID   types.Int64  `tfsdk:"installation_id"`
	ID               types.String `tfsdk:"id"`
	Ready            types.Bool   `tfsdk:"ready"`
	RoutingStatus    types.String `tfsdk:"routing_status"`
	PrimaryProjectID types.String `tfsdk:"primary_project_id"`
	OtherProjects    types.List   `tfsdk:"other_projects"`
	MetadataAt       types.String `tfsdk:"app_metadata_checked_at"`
}

// NewProjectGitHubTriggerSettings returns the blocking baseline readiness data source.
func NewProjectGitHubTriggerSettings() datasource.DataSource {
	return &projectGitHubTriggerSettingsDataSource{}
}

func (d *projectGitHubTriggerSettingsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_github_trigger_settings"
}

func (d *projectGitHubTriggerSettingsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Checks the read-only prerequisites for the baseline GitHub PR-label trigger in one project. Routing warnings appear in the error diagnostic. It does not verify trigger write access, token minting, or event delivery.",
		Attributes: map[string]schema.Attribute{
			"project_id":      schema.StringAttribute{Required: true, Description: "Project UUID or UUID__slug reference."},
			"repository":      schema.StringAttribute{Required: true, Description: "Expected GitHub repository as owner/repo."},
			"installation_id": schema.Int64Attribute{Required: true, Description: "Expected positive GitHub App installation ID."},
			"id":              schema.StringAttribute{Computed: true, Description: "Canonical project UUID."},
			"ready":           schema.BoolAttribute{Computed: true, Description: "Whether the baseline read-only preflight passed. A failed preflight produces an error."},
			"routing_status":  schema.StringAttribute{Computed: true},
			"primary_project_id": schema.StringAttribute{
				Computed:    true,
				Description: "Explicit primary project UUID, if the Hub reports an override.",
			},
			"other_projects":          schema.ListAttribute{Computed: true, ElementType: types.StringType},
			"app_metadata_checked_at": schema.StringAttribute{Computed: true, Description: "Hub App identity cache timestamp. It does not attest to a fresh check."},
		},
	}
}

func (d *projectGitHubTriggerSettingsDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model projectGitHubTriggerSettingsModel
	if !d.readConfig(ctx, req, resp, &model) {
		return
	}
	id, err := projectUUID(model.ProjectID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Invalid Scion project lookup", err.Error())
		return
	}
	repository := model.Repository.ValueString()
	_, repo, _ := strings.Cut(repository, "/")
	if !githubRepository.MatchString(repository) || repo == "." || repo == ".." {
		resp.Diagnostics.AddError("Invalid expected GitHub repository", "repository must be a GitHub owner/repo, without a URL, query, or fragment.")
		return
	}
	installationID := model.InstallationID.ValueInt64()
	if installationID <= 0 {
		resp.Diagnostics.AddError("Invalid expected GitHub installation", "installation_id must be a positive integer.")
		return
	}
	settings, err := readGitHubTriggerSettings(ctx, d.client, id, repository, installationID)
	if err != nil {
		resp.Diagnostics.AddError("Scion project is not ready for GitHub triggers", fmt.Sprintf("Project %s: %v.", id, err))
		return
	}
	model.ID = types.StringValue(id)
	model.Ready = types.BoolValue(true)
	model.RoutingStatus = types.StringValue(settings.Routing.Status)
	if settings.Routing.PrimaryProject != nil {
		model.PrimaryProjectID = types.StringValue(settings.Routing.PrimaryProject.ID)
	}
	result, diags := types.ListValueFrom(ctx, types.StringType, settings.Routing.OtherProjects)
	resp.Diagnostics.Append(diags...)
	model.OtherProjects = result
	model.MetadataAt = metadataTime(settings.Readiness.CheckedAt)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &model)...)
	}
}
