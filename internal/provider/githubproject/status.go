package githubproject

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"

	"github.com/hashicorp/terraform-plugin-framework/action"
	actionschema "github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const statusRoute = "github-status"

var statusCodePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// NewStatusDataSource returns the read-only view of the project's stored GitHub status.
func NewStatusDataSource() datasource.DataSource { return &statusDataSource{} }

// NewCheckAction returns the explicit project GitHub status check action.
func NewCheckAction() action.Action { return &checkAction{} }

type statusDataSource struct{ projectClient }
type checkAction struct{ projectClient }

var (
	_ datasource.DataSourceWithConfigure = (*statusDataSource)(nil)
	_ action.ActionWithConfigure         = (*checkAction)(nil)
)

type statusState struct {
	ProjectID      types.String `tfsdk:"project_id"`
	InstallationID types.Int64  `tfsdk:"installation_id"`
	State          types.String `tfsdk:"state"`
	ErrorCode      types.String `tfsdk:"error_code"`
	LastChecked    types.String `tfsdk:"last_checked"`
	LastTokenMint  types.String `tfsdk:"last_token_mint"`
	LastError      types.String `tfsdk:"last_error"`
}

type statusResponse struct {
	ProjectID      string          `json:"project_id"`
	InstallationID json.RawMessage `json:"installation_id"`
	Status         json.RawMessage `json:"status"`
	CheckError     string          `json:"check_error"`
}

type storedStatus struct {
	State         string  `json:"state"`
	ErrorCode     string  `json:"error_code"`
	LastChecked   string  `json:"last_checked"`
	LastTokenMint *string `json:"last_token_mint"`
	LastError     *string `json:"last_error"`
}

func (c projectClient) status(ctx context.Context, project, method string) (statusResponse, *int64, *storedStatus, error) {
	var result statusResponse
	err := c.call(ctx, project, statusRoute, method, nil, nil, &result, http.StatusOK)
	if err != nil {
		return result, nil, nil, err
	}
	var installation *int64
	var status *storedStatus
	if result.ProjectID != project || json.Unmarshal(result.InstallationID, &installation) != nil ||
		json.Unmarshal(result.Status, &status) != nil || (installation != nil && *installation <= 0) ||
		(status != nil && (status.State == "" || status.LastChecked == "")) {
		return result, nil, nil, errors.New("the Hub did not return a complete GitHub status for the requested project")
	}
	return result, installation, status, nil
}

func (*statusDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_github_status"
}

func (*statusDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads the project's stored GitHub App status without running a check. " +
			"An absent status produces null observations. This data source does not establish trigger readiness.",
		Attributes: map[string]schema.Attribute{
			"project_id":      schema.StringAttribute{Required: true, Validators: []validator.String{uuidValidator{}}},
			"installation_id": schema.Int64Attribute{Computed: true},
			"state":           schema.StringAttribute{Computed: true},
			"error_code":      schema.StringAttribute{Computed: true},
			"last_checked":    schema.StringAttribute{Computed: true},
			"last_token_mint": schema.StringAttribute{Computed: true},
			"last_error":      schema.StringAttribute{Computed: true, Description: "Timestamp of the last stored error."},
		},
	}
}

func (d *statusDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.configure(req.ProviderData, &resp.Diagnostics)
}

func (d *statusDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var state statusState
	resp.Diagnostics.Append(req.Config.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	result, installation, status, err := d.status(ctx, state.ProjectID.ValueString(), http.MethodGet)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read project GitHub status", err.Error())
		return
	}
	if result.CheckError != "" {
		resp.Diagnostics.AddError("Unexpected GitHub status readback", "The read-only status endpoint returned an active check error.")
		return
	}
	state.InstallationID = types.Int64PointerValue(installation)
	if status != nil {
		state.State = types.StringValue(status.State)
		state.LastChecked = types.StringValue(status.LastChecked)
		state.LastTokenMint = types.StringPointerValue(status.LastTokenMint)
		state.LastError = types.StringPointerValue(status.LastError)
		if statusCodePattern.MatchString(status.ErrorCode) {
			state.ErrorCode = types.StringValue(status.ErrorCode)
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (*checkAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_github_check"
}

func (*checkAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = actionschema.Schema{
		Description: "Explicitly asks the Hub to check its GitHub installation token access and update stored project status. " +
			"Read scion_project_github_status separately to observe the result. Requires project.update.",
		Attributes: map[string]actionschema.Attribute{
			"project_id": actionschema.StringAttribute{Required: true, Validators: []validator.String{uuidValidator{}}},
		},
	}
}

func (a *checkAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.configure(req.ProviderData, &resp.Diagnostics)
}

func (a *checkAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var config struct {
		ProjectID types.String `tfsdk:"project_id"`
	}
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	project := config.ProjectID.ValueString()
	defer lockProjectWrites(project)()
	result, installation, status, err := a.status(ctx, project, http.MethodPost)
	if err != nil {
		resp.Diagnostics.AddError("Cannot check project GitHub status", err.Error()+". Read the stored GitHub status before invoking another check.")
		return
	}
	if result.CheckError != "" || installation == nil || status == nil || status.State != "ok" {
		detail := "The Hub did not confirm GitHub installation token access."
		if status != nil && statusCodePattern.MatchString(status.ErrorCode) {
			detail += " Status error code: " + status.ErrorCode + "."
		}
		resp.Diagnostics.AddError("GitHub status check failed", detail)
	}
}
