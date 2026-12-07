package lookups

import (
	"context"
	"fmt"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var _ datasource.DataSourceWithConfigure = (*projectGitHubDataSource)(nil)

type projectGitHubDataSource struct {
	lookupDataSource
}

type projectGitHubResponse struct {
	ProjectID string `json:"project_id"`
	App       struct {
		Configured bool   `json:"configured"`
		Slug       string `json:"slug"`
		WebHost    string `json:"web_host"`
	} `json:"app"`
	Remote struct {
		Owner     string `json:"owner"`
		Repo      string `json:"repo"`
		OnAppHost bool   `json:"on_app_host"`
	} `json:"remote"`
	Association struct {
		InstallationID *int64  `json:"installation_id"`
		AccountLogin   string  `json:"account_login"`
		Basis          *string `json:"basis"`
		Authorized     *bool   `json:"authorized"`
		Verified       *bool   `json:"verified"`
		WriteAllowed   *bool   `json:"write_allowed"`
		ErrorCode      string  `json:"error_code"`
	} `json:"association"`
	Permissions struct {
		Mode          string            `json:"mode"`
		AppGrantKnown bool              `json:"app_grant_known"`
		Requested     map[string]string `json:"requested"`
		AppGranted    map[string]string `json:"app_granted"`
		Effective     map[string]string `json:"effective"`
		CapReasons    map[string]string `json:"cap_reasons"`
	} `json:"permissions"`
	Status *struct {
		State     string `json:"state"`
		ErrorCode string `json:"error_code"`
	} `json:"status"`
	TriggersReadiness *appReadiness `json:"triggers_readiness"`
}

type appReadiness struct {
	Ready              bool       `json:"ready"`
	MissingEvents      []string   `json:"missing_events"`
	MissingPermissions []string   `json:"missing_permissions"`
	CheckedAt          *time.Time `json:"checked_at"`
	Error              string     `json:"error"`
}

type projectGitHubModel struct {
	ProjectID                 types.String `tfsdk:"project_id"`
	ID                        types.String `tfsdk:"id"`
	AppConfigured             types.Bool   `tfsdk:"app_configured"`
	AppSlug                   types.String `tfsdk:"app_slug"`
	AppHost                   types.String `tfsdk:"app_host"`
	Repository                types.String `tfsdk:"repository"`
	OnAppHost                 types.Bool   `tfsdk:"on_app_host"`
	InstallationID            types.Int64  `tfsdk:"installation_id"`
	InstallationAccount       types.String `tfsdk:"installation_account"`
	AssociationBasis          types.String `tfsdk:"association_basis"`
	Authorized                types.Bool   `tfsdk:"authorized"`
	Verified                  types.Bool   `tfsdk:"verified"`
	WriteAllowed              types.Bool   `tfsdk:"write_allowed"`
	AssociationErrorCode      types.String `tfsdk:"association_error_code"`
	PermissionMode            types.String `tfsdk:"permission_mode"`
	AppGrantKnown             types.Bool   `tfsdk:"app_grant_known"`
	AppGrantedPermissions     types.Map    `tfsdk:"app_granted_permissions"`
	RequestedTokenPermissions types.Map    `tfsdk:"requested_token_permissions"`
	EffectiveTokenPermissions types.Map    `tfsdk:"effective_token_permissions"`
	PermissionCapReasons      types.Map    `tfsdk:"permission_cap_reasons"`
	InstallationStatus        types.String `tfsdk:"installation_status"`
	InstallationErrorCode     types.String `tfsdk:"installation_error_code"`
	AppTriggerReady           types.Bool   `tfsdk:"app_trigger_ready"`
	AppMetadataCheckedAt      types.String `tfsdk:"app_metadata_checked_at"`
	AppMetadataError          types.Bool   `tfsdk:"app_metadata_error"`
	MissingAppEvents          types.List   `tfsdk:"missing_app_events"`
	MissingAppPermissions     types.List   `tfsdk:"missing_app_permissions"`
}

// NewProjectGitHub returns the scion_project_github data source.
func NewProjectGitHub() datasource.DataSource {
	return &projectGitHubDataSource{}
}

func (d *projectGitHubDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_github"
}

func (d *projectGitHubDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Observes the project's GitHub App association. For a blocking preflight, use scion_project_github_trigger_settings.",
		Attributes: map[string]schema.Attribute{
			"project_id":                  schema.StringAttribute{Required: true, Description: "Project UUID or UUID__slug reference."},
			"id":                          schema.StringAttribute{Computed: true, Description: "Canonical project UUID."},
			"app_configured":              schema.BoolAttribute{Computed: true},
			"app_slug":                    schema.StringAttribute{Computed: true},
			"app_host":                    schema.StringAttribute{Computed: true},
			"repository":                  schema.StringAttribute{Computed: true, Description: "Project remote in owner/repo form."},
			"on_app_host":                 schema.BoolAttribute{Computed: true},
			"installation_id":             schema.Int64Attribute{Computed: true},
			"installation_account":        schema.StringAttribute{Computed: true, Description: "GitHub account reported for the installation."},
			"association_basis":           schema.StringAttribute{Computed: true},
			"authorized":                  schema.BoolAttribute{Computed: true},
			"verified":                    schema.BoolAttribute{Computed: true, Description: "Hub verification status. May be based on cached results."},
			"write_allowed":               schema.BoolAttribute{Computed: true},
			"association_error_code":      schema.StringAttribute{Computed: true},
			"permission_mode":             schema.StringAttribute{Computed: true},
			"app_grant_known":             schema.BoolAttribute{Computed: true},
			"app_granted_permissions":     schema.MapAttribute{Computed: true, ElementType: types.StringType},
			"requested_token_permissions": schema.MapAttribute{Computed: true, ElementType: types.StringType},
			"effective_token_permissions": schema.MapAttribute{Computed: true, ElementType: types.StringType},
			"permission_cap_reasons":      schema.MapAttribute{Computed: true, ElementType: types.StringType},
			"installation_status":         schema.StringAttribute{Computed: true},
			"installation_error_code":     schema.StringAttribute{Computed: true},
			"app_trigger_ready":           schema.BoolAttribute{Computed: true, Description: "App-level readiness as seen by this project. Null if the Hub omits this view."},
			"app_metadata_checked_at":     schema.StringAttribute{Computed: true, Description: "Hub App identity cache timestamp. It does not attest to a fresh check."},
			"app_metadata_error":          schema.BoolAttribute{Computed: true},
			"missing_app_events":          schema.ListAttribute{Computed: true, ElementType: types.StringType},
			"missing_app_permissions":     schema.ListAttribute{Computed: true, ElementType: types.StringType},
		},
	}
}

func (d *projectGitHubDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model projectGitHubModel
	if !d.readConfig(ctx, req, resp, &model) {
		return
	}
	id, err := projectUUID(model.ProjectID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Invalid Scion project lookup", err.Error())
		return
	}
	result, err := readProjectGitHub(ctx, d.client, id)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read Scion project GitHub association", err.Error())
		return
	}
	model.ID = types.StringValue(id)
	model.AppConfigured = types.BoolValue(result.App.Configured)
	model.AppSlug = types.StringValue(result.App.Slug)
	model.AppHost = types.StringValue(result.App.WebHost)
	if repo := result.repository(); repo != "" {
		model.Repository = types.StringValue(repo)
	}
	model.OnAppHost = types.BoolValue(result.Remote.OnAppHost)
	model.InstallationID = types.Int64PointerValue(result.Association.InstallationID)
	model.InstallationAccount = types.StringValue(result.Association.AccountLogin)
	model.AssociationBasis = types.StringPointerValue(result.Association.Basis)
	model.Authorized = types.BoolPointerValue(result.Association.Authorized)
	model.Verified = types.BoolPointerValue(result.Association.Verified)
	model.WriteAllowed = types.BoolPointerValue(result.Association.WriteAllowed)
	model.AssociationErrorCode = types.StringValue(result.Association.ErrorCode)
	model.PermissionMode = types.StringValue(result.Permissions.Mode)
	model.AppGrantKnown = types.BoolValue(result.Permissions.AppGrantKnown)
	if result.Status != nil {
		model.InstallationStatus = types.StringValue(result.Status.State)
		model.InstallationErrorCode = types.StringValue(result.Status.ErrorCode)
	}
	for _, field := range []struct {
		target *types.Map
		value  map[string]string
	}{
		{&model.AppGrantedPermissions, result.Permissions.AppGranted},
		{&model.RequestedTokenPermissions, result.Permissions.Requested},
		{&model.EffectiveTokenPermissions, result.Permissions.Effective},
		{&model.PermissionCapReasons, result.Permissions.CapReasons},
	} {
		value, diags := types.MapValueFrom(ctx, types.StringType, field.value)
		resp.Diagnostics.Append(diags...)
		*field.target = value
	}
	model.MissingAppEvents = types.ListNull(types.StringType)
	model.MissingAppPermissions = types.ListNull(types.StringType)
	if readiness := result.TriggersReadiness; readiness != nil {
		model.AppTriggerReady = types.BoolValue(readiness.Ready)
		model.AppMetadataCheckedAt = metadataTime(readiness.CheckedAt)
		model.AppMetadataError = types.BoolValue(readiness.Error != "")
		events, diags := types.ListValueFrom(ctx, types.StringType, readiness.MissingEvents)
		resp.Diagnostics.Append(diags...)
		model.MissingAppEvents = events
		permissions, diags := types.ListValueFrom(ctx, types.StringType, readiness.MissingPermissions)
		resp.Diagnostics.Append(diags...)
		model.MissingAppPermissions = permissions
	}
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &model)...)
	}
}

func (r projectGitHubResponse) repository() string {
	if r.Remote.Owner == "" || r.Remote.Repo == "" {
		return ""
	}
	return r.Remote.Owner + "/" + r.Remote.Repo
}

func readProjectGitHub(ctx context.Context, client *hub.Client, projectID string) (projectGitHubResponse, error) {
	var result projectGitHubResponse
	if err := getHubJSON(ctx, client, []string{"projects", projectID, "github"}, nil, &result); err != nil {
		return result, fmt.Errorf("read GitHub association for project %s: %w", projectID, err)
	}
	return result, verifyID("project", projectID, result.ProjectID)
}

func metadataTime(value *time.Time) types.String {
	if value == nil {
		return types.StringNull()
	}
	return types.StringValue(value.UTC().Format(time.RFC3339Nano))
}
