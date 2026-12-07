package jira

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type jiraDataSource struct {
	clientData
	name   string
	schema schema.Schema
	read   func(context.Context, clientData, datasource.ReadRequest, *datasource.ReadResponse)
}

var _ datasource.DataSourceWithConfigure = (*jiraDataSource)(nil)

func (d *jiraDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + d.name
}

func (d *jiraDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = d.schema
}

func (d *jiraDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.configure(req.ProviderData, &resp.Diagnostics)
}

func (d *jiraDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	d.read(ctx, d.clientData, req, resp)
}

func computedStrings(names ...string) map[string]schema.Attribute {
	attrs := make(map[string]schema.Attribute, len(names))
	for _, name := range names {
		attrs[name] = schema.StringAttribute{Computed: true}
	}
	return attrs
}

func computedBools(attrs map[string]schema.Attribute, names ...string) {
	for _, name := range names {
		attrs[name] = schema.BoolAttribute{Computed: true}
	}
}

// NewConfigDataSource reads effective, non-secret Jira configuration.
func NewConfigDataSource() datasource.DataSource {
	attrs := computedStrings("id", "site_url", "cloud_id", "mcp_url", "api_base_url", "auth_url", "previous_secret_expires_at")
	computedBools(attrs, "configured", "webhooks_enabled", "mcp_enabled", "webhook_secret_set", "cloud_id_resolved")
	return &jiraDataSource{
		name:   "jira_config",
		schema: schema.Schema{Description: "Reads effective Jira Cloud configuration and webhook secret presence. Requires hub.jira.read.", Attributes: attrs},
		read:   readSiteData,
	}
}

func readSiteData(ctx context.Context, api clientData, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	site, err := api.readConfig(ctx)
	if addError(&resp.Diagnostics, "Cannot read Jira configuration", err) {
		return
	}
	result := struct {
		ID                      types.String `tfsdk:"id"`
		SiteURL                 types.String `tfsdk:"site_url"`
		CloudID                 types.String `tfsdk:"cloud_id"`
		MCPURL                  types.String `tfsdk:"mcp_url"`
		APIURL                  types.String `tfsdk:"api_base_url"`
		AuthURL                 types.String `tfsdk:"auth_url"`
		PreviousSecretExpiresAt types.String `tfsdk:"previous_secret_expires_at"`
		Configured              types.Bool   `tfsdk:"configured"`
		WebhooksEnabled         types.Bool   `tfsdk:"webhooks_enabled"`
		MCPEnabled              types.Bool   `tfsdk:"mcp_enabled"`
		WebhookSecretSet        types.Bool   `tfsdk:"webhook_secret_set"`
		CloudIDResolved         types.Bool   `tfsdk:"cloud_id_resolved"`
	}{
		ID: types.StringValue("hub"), SiteURL: optionalString(site.SiteURL), CloudID: optionalString(site.CloudID),
		MCPURL: optionalString(site.MCPURL), APIURL: optionalString(site.APIBaseURL), AuthURL: optionalString(site.AuthURL),
		PreviousSecretExpiresAt: timeValue(site.PreviousSecretExpiresAt),
		Configured:              types.BoolPointerValue(site.Configured), WebhooksEnabled: types.BoolPointerValue(site.WebhooksEnabled),
		MCPEnabled: types.BoolPointerValue(site.MCPEnabled), WebhookSecretSet: types.BoolPointerValue(site.WebhookSecretSet),
		CloudIDResolved: types.BoolValue(site.CloudID != ""),
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, result)...)
}

// NewServiceAccountsDataSource lists registered Jira accounts without credentials.
func NewServiceAccountsDataSource() datasource.DataSource {
	row := computedStrings("id", "name", "client_id", "account_id", "display_name", "status", "updated", "mcp_key_set_at", "mcp_read_key_set_at")
	computedBools(row, "mcp_key_present", "mcp_read_key_present")
	row["assigned_project_count"] = schema.Int64Attribute{Computed: true}
	return &jiraDataSource{
		name: "jira_service_accounts",
		schema: schema.Schema{Description: "Lists Jira service account registration metadata. Requires hub.jira.read.", Attributes: map[string]schema.Attribute{
			"service_accounts": schema.ListNestedAttribute{Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: row}},
			"total":            schema.Int64Attribute{Computed: true},
		}},
		read: readAccountsData,
	}
}

type accountRow struct {
	ID                   types.String `tfsdk:"id"`
	Name                 types.String `tfsdk:"name"`
	ClientID             types.String `tfsdk:"client_id"`
	AccountID            types.String `tfsdk:"account_id"`
	DisplayName          types.String `tfsdk:"display_name"`
	Status               types.String `tfsdk:"status"`
	Updated              types.String `tfsdk:"updated"`
	MCPKeySetAt          types.String `tfsdk:"mcp_key_set_at"`
	MCPReadKeySetAt      types.String `tfsdk:"mcp_read_key_set_at"`
	MCPPresent           types.Bool   `tfsdk:"mcp_key_present"`
	MCPReadPresent       types.Bool   `tfsdk:"mcp_read_key_present"`
	AssignedProjectCount types.Int64  `tfsdk:"assigned_project_count"`
}

func readAccountsData(ctx context.Context, api clientData, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	items, err := api.accounts(ctx)
	if addError(&resp.Diagnostics, "Cannot list Jira service accounts", err) {
		return
	}
	result := struct {
		Accounts []accountRow `tfsdk:"service_accounts"`
		Total    types.Int64  `tfsdk:"total"`
	}{Accounts: make([]accountRow, 0, len(items)), Total: types.Int64Value(int64(len(items)))}
	for _, item := range items {
		result.Accounts = append(result.Accounts, accountRow{
			ID: types.StringValue(item.ID), Name: types.StringValue(item.Name), ClientID: types.StringValue(item.ClientID),
			AccountID: types.StringValue(item.AccountID), DisplayName: optionalString(item.DisplayName), Status: optionalString(item.Status.State),
			Updated: types.StringValue(timestamp(item.Updated)), MCPKeySetAt: timeValue(item.MCPKeySetAt), MCPReadKeySetAt: timeValue(item.MCPReadKeySetAt),
			MCPPresent: types.BoolPointerValue(item.MCPKeyPresent), MCPReadPresent: types.BoolPointerValue(item.MCPReadKeyPresent),
			AssignedProjectCount: types.Int64Value(item.AssignedProjectCount),
		})
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, result)...)
}

func bindingListSchema() schema.ListNestedAttribute {
	return schema.ListNestedAttribute{Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: computedStrings("id", "jira_project_id", "jira_project_key", "cloud_id", "status", "verified_at")}}
}

type bindingRow struct {
	ID            types.String `tfsdk:"id"`
	JiraProjectID types.String `tfsdk:"jira_project_id"`
	Key           types.String `tfsdk:"jira_project_key"`
	CloudID       types.String `tfsdk:"cloud_id"`
	Status        types.String `tfsdk:"status"`
	VerifiedAt    types.String `tfsdk:"verified_at"`
}

func bindingRows(items []binding) []bindingRow {
	result := make([]bindingRow, 0, len(items))
	for _, item := range items {
		var verified types.String
		if !item.VerifiedAt.IsZero() {
			verified = types.StringValue(timestamp(item.VerifiedAt))
		}
		result = append(result, bindingRow{
			ID: types.StringValue(item.ID), JiraProjectID: types.StringValue(item.JiraProjectID), Key: types.StringValue(item.JiraProjectKey),
			CloudID: types.StringValue(item.CloudID), Status: types.StringValue(item.State), VerifiedAt: verified,
		})
	}
	return result
}

// NewLinksDataSource reads the Hub-wide overview of Jira links.
func NewLinksDataSource() datasource.DataSource {
	row := computedStrings("project_id", "project_name", "service_account_id", "access_level", "status", "updated")
	computedBools(row, "effective_ready")
	row["bindings"] = bindingListSchema()
	return &jiraDataSource{
		name: "jira_links",
		schema: schema.Schema{Description: "Lists Jira links and bindings across the Hub. Requires hub.jira.read.", Attributes: map[string]schema.Attribute{
			"links": schema.ListNestedAttribute{Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: row}},
			"total": schema.Int64Attribute{Computed: true},
		}},
		read: readLinksData,
	}
}

func readLinksData(ctx context.Context, api clientData, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	type summary struct {
		ProjectID   string    `json:"project_id"`
		ProjectName string    `json:"project_name"`
		AccountID   string    `json:"service_account_id"`
		Access      string    `json:"access_level"`
		Status      status    `json:"status"`
		Ready       *bool     `json:"effective_ready"`
		Updated     time.Time `json:"updated"`
		Bindings    []binding `json:"bindings"`
	}
	var reply struct {
		Rows  []summary `json:"links"`
		Total *int      `json:"total"`
	}
	err := api.request(ctx, http.MethodGet, linksRoute, nil, &reply, http.StatusOK)
	if addError(&resp.Diagnostics, "Cannot list Jira links", err) {
		return
	}
	if reply.Total == nil {
		resp.Diagnostics.AddError("Cannot list Jira links", "The Hub did not report the Jira link list size.")
		return
	}
	err = validateList(reply.Total, reply.Rows, func(row summary) (string, bool) {
		return row.ProjectID, validUUID(row.ProjectID) && validUUID(row.AccountID) && validAccess(row.Access) && !row.Updated.IsZero() &&
			validateList(nil, row.Bindings, func(b binding) (string, bool) { return b.JiraProjectID, b.valid() }) == nil
	})
	if addError(&resp.Diagnostics, "Cannot read Jira links", err) {
		return
	}
	type linkRow struct {
		ProjectID   types.String `tfsdk:"project_id"`
		ProjectName types.String `tfsdk:"project_name"`
		AccountID   types.String `tfsdk:"service_account_id"`
		Access      types.String `tfsdk:"access_level"`
		Status      types.String `tfsdk:"status"`
		Ready       types.Bool   `tfsdk:"effective_ready"`
		Updated     types.String `tfsdk:"updated"`
		Bindings    []bindingRow `tfsdk:"bindings"`
	}
	result := struct {
		Links []linkRow   `tfsdk:"links"`
		Total types.Int64 `tfsdk:"total"`
	}{Links: make([]linkRow, 0, len(reply.Rows)), Total: types.Int64Value(int64(len(reply.Rows)))}
	for _, row := range reply.Rows {
		result.Links = append(result.Links, linkRow{
			ProjectID: types.StringValue(row.ProjectID), ProjectName: optionalString(row.ProjectName), AccountID: types.StringValue(row.AccountID),
			Access: types.StringValue(row.Access), Status: optionalString(row.Status.State), Ready: types.BoolPointerValue(row.Ready),
			Updated: types.StringValue(timestamp(row.Updated)), Bindings: bindingRows(row.Bindings),
		})
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, result)...)
}

// NewProjectDataSource reads one project's Jira connection and individual bindings.
func NewProjectDataSource() datasource.DataSource {
	attrs := computedStrings("service_account_id", "access_level", "status", "cloud_id", "updated")
	computedBools(attrs, "linked", "site_configured", "cloud_id_resolved", "effective_ready", "mcp_available", "can_assign", "can_bind")
	attrs["project_id"] = schema.StringAttribute{Required: true, Validators: []validator.String{uuidValidator}}
	attrs["bindings"] = bindingListSchema()
	return &jiraDataSource{
		name:   "project_jira",
		schema: schema.Schema{Description: "Reads a Scion project's Jira status, access level and individual bindings. Requires project.read.", Attributes: attrs},
		read:   readProjectData,
	}
}

func readProjectData(ctx context.Context, api clientData, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var projectID types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("project_id"), &projectID)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := projectID.ValueString()
	if !validUUID(id) {
		addError(&resp.Diagnostics, "Cannot read Jira project", errors.New("Use a canonical Scion project UUID."))
		return
	}
	item, err := api.readProject(ctx, id)
	if addError(&resp.Diagnostics, "Cannot read Jira project", err) {
		return
	}
	result := struct {
		ProjectID       types.String `tfsdk:"project_id"`
		AccountID       types.String `tfsdk:"service_account_id"`
		Access          types.String `tfsdk:"access_level"`
		Status          types.String `tfsdk:"status"`
		CloudID         types.String `tfsdk:"cloud_id"`
		Updated         types.String `tfsdk:"updated"`
		Linked          types.Bool   `tfsdk:"linked"`
		SiteConfigured  types.Bool   `tfsdk:"site_configured"`
		CloudIDResolved types.Bool   `tfsdk:"cloud_id_resolved"`
		Ready           types.Bool   `tfsdk:"effective_ready"`
		MCPAvailable    types.Bool   `tfsdk:"mcp_available"`
		CanAssign       types.Bool   `tfsdk:"can_assign"`
		CanBind         types.Bool   `tfsdk:"can_bind"`
		Bindings        []bindingRow `tfsdk:"bindings"`
	}{
		ProjectID: projectID, Access: optionalString(item.AccessLevel), CloudID: optionalString(item.CloudID), Updated: timeValue(item.Updated),
		Linked: types.BoolPointerValue(item.Linked), SiteConfigured: types.BoolPointerValue(item.SiteConfigured),
		CloudIDResolved: types.BoolPointerValue(item.CloudIDResolved), Ready: types.BoolPointerValue(item.EffectiveReady),
		MCPAvailable: types.BoolPointerValue(item.MCPAvailable), CanAssign: types.BoolPointerValue(item.CanAssign),
		CanBind: types.BoolPointerValue(item.CanBind), Bindings: bindingRows(item.Bindings),
	}
	if *item.Linked {
		result.AccountID = types.StringValue(item.ServiceAccount.ID)
		result.Status = optionalString(item.Status.State)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, result)...)
}
