package githubapp

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type installation struct {
	ID           int64    `json:"installation_id" tfsdk:"installation_id"`
	AccountLogin string   `json:"account_login" tfsdk:"account_login"`
	AccountType  string   `json:"account_type" tfsdk:"account_type"`
	AppID        int64    `json:"app_id" tfsdk:"app_id"`
	Repositories []string `json:"repositories" tfsdk:"repositories"`
	Status       string   `json:"status" tfsdk:"status"`
	CreatedAt    string   `json:"created_at" tfsdk:"created_at"`
	UpdatedAt    string   `json:"updated_at" tfsdk:"updated_at"`
}

func installationAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"installation_id": schema.Int64Attribute{Computed: true, Description: "Numeric GitHub installation ID."},
		"account_login":   schema.StringAttribute{Computed: true},
		"account_type":    schema.StringAttribute{Computed: true, Description: "GitHub account type (Organization or User)."},
		"app_id":          schema.Int64Attribute{Computed: true},
		"repositories": schema.ListAttribute{
			Computed: true, ElementType: types.StringType, Description: "Repository names as owner/repo, as recorded by the Hub.",
		},
		"status":     schema.StringAttribute{Computed: true, Description: "Hub entry status: active, suspended, or deleted."},
		"created_at": schema.StringAttribute{Computed: true},
		"updated_at": schema.StringAttribute{Computed: true},
	}
}

// NewInstallationDataSource returns the read-only installation entry lookup.
func NewInstallationDataSource() datasource.DataSource {
	return &installationDataSource{}
}

type installationDataSource struct{ dataSourceClient }

func (*installationDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_github_installation"
}

func (*installationDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attributes := installationAttributes()
	attributes["installation_id"] = schema.Int64Attribute{Required: true, Description: "Positive decimal GitHub installation ID."}
	resp.Schema = schema.Schema{
		Description: "Reads an installation entry stored by the Hub. This is not a lookup in GitHub. Requires " + readPermission + " in Hub scope.",
		Attributes:  attributes,
	}
}

func (d *installationDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	idPath := path.Root("installation_id")
	var id types.Int64
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, idPath, &id)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if id.ValueInt64() <= 0 {
		resp.Diagnostics.AddAttributeError(idPath, "Invalid GitHub installation ID", "Specify a positive decimal GitHub installation ID.")
		return
	}

	var result installation
	if !request(ctx, d.client, hub.Request{
		Method:   http.MethodGet,
		Segments: []string{"github-app", "installations", strconv.FormatInt(id.ValueInt64(), 10)},
	}, &result, "Cannot read GitHub installation entry", &resp.Diagnostics) {
		return
	}
	if result.ID != id.ValueInt64() {
		resp.Diagnostics.AddError("Invalid GitHub installation response", "The Hub did not return the requested installation ID.")
		return
	}
	if result.Repositories == nil {
		result.Repositories = []string{}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &result)...)
}

// NewInstallationsDataSource returns the read-only list of Hub installation entries.
func NewInstallationsDataSource() datasource.DataSource {
	return &installationsDataSource{}
}

type installationsDataSource struct{ dataSourceClient }

type installationsState struct {
	AccountLogin  types.String   `json:"-" tfsdk:"account_login"`
	Status        types.String   `json:"-" tfsdk:"status"`
	Installations []installation `json:"installations" tfsdk:"installations"`
	Total         *int64         `json:"total" tfsdk:"total"`
}

func (*installationsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_github_installations"
}

func (*installationsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Lists Hub installation entries without pagination. Requires " + readPermission + " in Hub scope.",
		Attributes: map[string]schema.Attribute{
			"account_login": schema.StringAttribute{Optional: true, Description: "Filter by GitHub account login."},
			"status":        schema.StringAttribute{Optional: true, Description: "Filter by Hub status (active, suspended, or deleted)."},
			"installations": schema.ListNestedAttribute{
				Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: installationAttributes()},
			},
			"total": schema.Int64Attribute{Computed: true, Description: "Number of matching entries returned by the Hub."},
		},
	}
}

func (d *installationsDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var state installationsState
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("account_login"), &state.AccountLogin)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("status"), &state.Status)...)
	if resp.Diagnostics.HasError() {
		return
	}
	query := url.Values{}
	if account := state.AccountLogin.ValueString(); account != "" {
		query.Set("account_login", account)
	}
	if status := state.Status.ValueString(); status != "" {
		query.Set("status", status)
	}
	if !request(ctx, d.client, hub.Request{
		Method: http.MethodGet, Segments: []string{"github-app", "installations"}, Query: query,
	}, &state, "Cannot list GitHub installation entries", &resp.Diagnostics) {
		return
	}
	if state.Total == nil || *state.Total != int64(len(state.Installations)) {
		resp.Diagnostics.AddError("Invalid GitHub installations response", "The Hub did not return the expected installation count.")
		return
	}
	if state.Installations == nil {
		state.Installations = []installation{}
	}
	for i := range state.Installations {
		entry := &state.Installations[i]
		if entry.ID <= 0 {
			resp.Diagnostics.AddError("Invalid GitHub installations response", "The Hub returned an invalid installation ID.")
			return
		}
		if entry.Repositories == nil {
			entry.Repositories = []string{}
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}
