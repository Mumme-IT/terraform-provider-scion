package jira

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/credentials"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewServiceAccountResource manages an Atlassian service account registration.
func NewServiceAccountResource() resource.Resource { return &accountResource{} }

type accountResource struct{ clientData }

var _ resource.ResourceWithConfigure = (*accountResource)(nil)
var _ resource.ResourceWithImportState = (*accountResource)(nil)
var _ resource.ResourceWithModifyPlan = (*accountResource)(nil)

type accountState struct {
	ID             types.String `tfsdk:"id"`
	Name           types.String `tfsdk:"name"`
	ClientID       types.String `tfsdk:"client_id"`
	AccountID      types.String `tfsdk:"account_id"`
	Status         types.String `tfsdk:"status"`
	Updated        types.String `tfsdk:"updated"`
	ClientSecret   types.String `tfsdk:"client_secret_wo"`
	ClientVersion  types.Int64  `tfsdk:"client_secret_wo_version"`
	MCPKey         types.String `tfsdk:"mcp_api_key_wo"`
	MCPVersion     types.Int64  `tfsdk:"mcp_api_key_wo_version"`
	MCPReadKey     types.String `tfsdk:"mcp_read_api_key_wo"`
	MCPReadVersion types.Int64  `tfsdk:"mcp_read_api_key_wo_version"`
	MCPPresent     types.Bool   `tfsdk:"mcp_key_present"`
	MCPReadPresent types.Bool   `tfsdk:"mcp_read_key_present"`
}

func (a account) state(prior accountState) accountState {
	return accountState{
		ID: types.StringValue(a.ID), Name: types.StringValue(a.Name), ClientID: types.StringValue(a.ClientID),
		AccountID: types.StringValue(a.AccountID), Status: optionalString(a.Status.State), Updated: types.StringValue(timestamp(a.Updated)),
		ClientVersion: prior.ClientVersion, MCPVersion: prior.MCPVersion, MCPReadVersion: prior.MCPReadVersion,
		MCPPresent: types.BoolPointerValue(a.MCPKeyPresent), MCPReadPresent: types.BoolPointerValue(a.MCPReadKeyPresent),
	}
}

type credentialChange struct {
	wire     string
	version  types.Int64
	previous types.Int64
}

func (s accountState) credentialChanges(before accountState) []credentialChange {
	return []credentialChange{
		{wire: "client_secret", version: s.ClientVersion, previous: before.ClientVersion},
		{wire: "mcp_api_key", version: s.MCPVersion, previous: before.MCPVersion},
		{wire: "mcp_read_api_key", version: s.MCPReadVersion, previous: before.MCPReadVersion},
	}
}

func (entry credentialChange) validate(creating bool, d *diag.Diagnostics) {
	if entry.version.IsUnknown() {
		return
	}
	attribute := path.Root(entry.wire + "_wo_version")
	switch {
	case entry.wire == "client_secret" && creating && entry.version.IsNull():
		d.AddAttributeError(attribute, "Write-only version required", "Set a positive version when creating a Jira service account.")
	case entry.version.IsNull() && !entry.previous.IsNull():
		d.AddAttributeError(attribute, "Cannot remove write-only version", "Keep the version or set a different version to change the credential.")
	case entry.version.ValueInt64() < 0 || (entry.wire == "client_secret" && !entry.version.IsNull() && entry.version.ValueInt64() == 0):
		d.AddAttributeError(attribute, "Invalid write-only version", "Set a positive version to write a credential. Only optional MCP keys use zero to clear.")
	}
}

func (entry credentialChange) addBody(ctx context.Context, config tfsdk.Config, body map[string]any, d *diag.Diagnostics) {
	if entry.version == entry.previous || entry.version.IsNull() {
		return
	}
	if entry.version.IsUnknown() {
		d.AddAttributeError(path.Root(entry.wire+"_wo_version"), "Write-only version is unknown", "Provide a known version at apply time.")
		return
	}
	if entry.version.ValueInt64() == 0 {
		body["clear_"+entry.wire] = true
		return
	}
	value, ok := credentials.ReadWriteOnly(ctx, config, entry.wire+"_wo", d)
	if !ok {
		return
	}
	if strings.TrimSpace(value) == "" || len(value) > 8192 {
		d.AddAttributeError(path.Root(entry.wire+"_wo"), "Invalid write-only value", "Use a value of at most 8192 bytes that is not whitespace-only.")
		return
	}
	body[entry.wire] = value
}

func (*accountResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_jira_service_account"
}

func (*accountResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	secret, version := credentials.WriteOnlyAttributes("Atlassian OAuth client secret. Use an ephemeral value.",
		"Positive change signal. Set it at creation and change it to rotate the secret. Import does not write a secret.")
	mcp, mcpVersion := credentials.WriteOnlyAttributes("Optional Atlassian MCP API key for read-write access.",
		"Set a new positive value to write the key, or zero to clear it. Omit to leave an unmanaged key unchanged.")
	mcpRead, mcpReadVersion := credentials.WriteOnlyAttributes("Optional Atlassian MCP API key for read access.",
		"Set a new positive value to write the key, or zero to clear it. Omit to leave an unmanaged key unchanged.")
	resp.Schema = schema.Schema{
		Description: "Manages a Jira service account registration in the Scion Hub. Writes require a previously supplied interactive session and hub.jira.update; reads use hub.jira.read. The Hub does not return credential values or guarantee detection of external rotations.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, Description: "Scion registration UUID and import ID."},
			"name": schema.StringAttribute{Required: true, Validators: []validator.String{
				validateString(func(s string) bool { return validText(s, 128) }, "Use 1 to 128 bytes with no edge whitespace or control characters.")}},
			"client_id": schema.StringAttribute{Required: true, Validators: []validator.String{
				validateString(func(s string) bool { return validText(s, 256) }, "Use 1 to 256 bytes with no edge whitespace or control characters.")}},
			"account_id":       schema.StringAttribute{Computed: true, Description: "Atlassian account identity observed by the Hub."},
			"status":           schema.StringAttribute{Computed: true},
			"updated":          schema.StringAttribute{Computed: true, Description: "Hub timestamp used for optimistic concurrency."},
			"client_secret_wo": secret, "client_secret_wo_version": version,
			"mcp_api_key_wo": mcp, "mcp_api_key_wo_version": mcpVersion,
			"mcp_read_api_key_wo": mcpRead, "mcp_read_api_key_wo_version": mcpReadVersion,
			"mcp_key_present": schema.BoolAttribute{Computed: true}, "mcp_read_key_present": schema.BoolAttribute{Computed: true},
		},
	}
}

func (r *accountResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.configure(req.ProviderData, &resp.Diagnostics)
}

func (*accountResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var plan, before accountState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	creating := req.State.Raw.IsNull()
	if !creating {
		resp.Diagnostics.Append(req.State.Get(ctx, &before)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	for _, entry := range plan.credentialChanges(before) {
		entry.validate(creating, &resp.Diagnostics)
	}
}

func (r *accountResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan accountState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	scope, err := r.currentScope(ctx, "", true)
	if addError(&resp.Diagnostics, "Cannot create Jira service account", err) {
		return
	}
	list, err := r.accounts(ctx)
	if addError(&resp.Diagnostics, "Cannot list Jira service accounts", err) {
		return
	}
	for _, row := range list {
		if row.Name == plan.Name.ValueString() {
			requireImport(&resp.Diagnostics, "Jira service account already exists", "name", row.ID)
			return
		}
	}
	body := map[string]any{"name": plan.Name.ValueString(), "client_id": plan.ClientID.ValueString()}
	for _, entry := range plan.credentialChanges(accountState{}) {
		entry.validate(true, &resp.Diagnostics)
		if entry.version.ValueInt64() != 0 || entry.version.IsUnknown() {
			entry.addBody(ctx, req.Config, body, &resp.Diagnostics)
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}
	var reply account
	err = r.request(ctx, http.MethodPost, accountRoute, body, &reply, http.StatusCreated)
	if addError(&resp.Diagnostics, "Cannot create Jira service account", err) {
		return
	}
	if !validUUID(reply.ID) {
		resp.Diagnostics.AddError("Cannot confirm Jira service account identity", unconfirmed)
		return
	}
	item, err := r.readWrittenAccount(ctx, reply, plan, body)
	if addError(&resp.Diagnostics, "Cannot confirm Jira service account creation", err) {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, item.state(plan))...)
	saveScope(ctx, resp.Private, scope, &resp.Diagnostics)
}

func (r *accountResource) readWrittenAccount(ctx context.Context, reply account, plan accountState, sent map[string]any) (account, error) {
	item, err := r.readAccount(ctx, reply.ID)
	if err != nil {
		return item, recovery(reply.ID, err)
	}
	_, addedMCP := sent["mcp_api_key"]
	_, addedReadMCP := sent["mcp_read_api_key"]
	_, clearedMCP := sent["clear_mcp_api_key"]
	_, clearedReadMCP := sent["clear_mcp_read_api_key"]
	if !reply.valid() || item.ID == "" || item.Name != plan.Name.ValueString() || item.ClientID != plan.ClientID.ValueString() ||
		item.AccountID != reply.AccountID || !item.Updated.Equal(reply.Updated) ||
		(addedMCP && !*item.MCPKeyPresent) || (addedReadMCP && !*item.MCPReadKeyPresent) ||
		(clearedMCP && *item.MCPKeyPresent) || (clearedReadMCP && *item.MCPReadKeyPresent) {
		return item, recovery(reply.ID, errors.New("The authorized list did not confirm the requested Jira service account metadata."))
	}
	return item, nil
}

func (r *accountResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state accountState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	scope, ok := r.checkScope(ctx, req.Private, "", false, &resp.Diagnostics)
	if !ok {
		return
	}
	item, err := r.readAccount(ctx, state.ID.ValueString())
	if addError(&resp.Diagnostics, "Cannot read Jira service account", err) {
		return
	}
	if item.ID == "" {
		resp.State.RemoveResource(ctx)
		return
	}
	if item.AccountID != state.AccountID.ValueString() {
		resp.Diagnostics.AddError("Jira service account identity changed", "Check the Atlassian account linked to this registration before continuing.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, item.state(state))...)
	saveScope(ctx, resp.Private, scope, &resp.Diagnostics)
}

func (r *accountResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, before accountState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &before)...)
	if resp.Diagnostics.HasError() {
		return
	}
	_, ok := r.checkScope(ctx, req.Private, "", true, &resp.Diagnostics)
	if !ok {
		return
	}
	current, err := r.readAccount(ctx, before.ID.ValueString())
	if addError(&resp.Diagnostics, "Cannot read Jira service account", err) {
		return
	}
	if !sameAccount(current, before) {
		resp.Diagnostics.AddError("Cannot update Jira service account", changed)
		return
	}
	body := map[string]any{"updated": current.Updated}
	if plan.Name != before.Name {
		body["name"] = plan.Name.ValueString()
	}
	if plan.ClientID != before.ClientID {
		body["client_id"] = plan.ClientID.ValueString()
	}
	for _, entry := range plan.credentialChanges(before) {
		entry.validate(false, &resp.Diagnostics)
		entry.addBody(ctx, req.Config, body, &resp.Diagnostics)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	var reply account
	err = r.request(ctx, http.MethodPut, accountItem(current.ID), body, &reply, http.StatusOK)
	if addError(&resp.Diagnostics, "Cannot update Jira service account", err) {
		return
	}
	if reply.ID != current.ID || reply.AccountID != current.AccountID {
		resp.Diagnostics.AddError("Cannot confirm Jira service account identity", unconfirmed)
		return
	}
	item, err := r.readWrittenAccount(ctx, reply, plan, body)
	if addError(&resp.Diagnostics, "Cannot confirm Jira service account update", err) {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, item.state(plan))...)
}

func sameAccount(current account, before accountState) bool {
	return current.ID != "" && current.AccountID == before.AccountID.ValueString() &&
		timestamp(current.Updated) == before.Updated.ValueString()
}

func (r *accountResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var before accountState
	resp.Diagnostics.Append(req.State.Get(ctx, &before)...)
	if resp.Diagnostics.HasError() {
		return
	}
	_, ok := r.checkScope(ctx, req.Private, "", true, &resp.Diagnostics)
	if !ok {
		return
	}
	current, err := r.readAccount(ctx, before.ID.ValueString())
	if addError(&resp.Diagnostics, "Cannot read Jira service account", err) || current.ID == "" {
		return
	}
	if !sameAccount(current, before) {
		resp.Diagnostics.AddError("Cannot delete Jira service account", changed)
		return
	}
	err = r.request(ctx, http.MethodDelete, accountItem(current.ID), nil, nil, http.StatusNoContent)
	if addError(&resp.Diagnostics, "Cannot delete Jira service account", err) {
		return
	}
	item, err := r.readAccount(ctx, current.ID)
	if !addError(&resp.Diagnostics, "Cannot confirm Jira service account deletion", err) && item.ID != "" {
		resp.Diagnostics.AddError("Cannot confirm Jira service account deletion", "The service account is still present in the authorized list.")
	}
}

func (r *accountResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !validUUID(req.ID) {
		resp.Diagnostics.AddError("Invalid Jira service account import ID", "Use the canonical Scion registration UUID.")
		return
	}
	scope, err := r.currentScope(ctx, "", false)
	if addError(&resp.Diagnostics, "Cannot verify Jira caller", err) {
		return
	}
	item, err := r.readAccount(ctx, req.ID)
	if addError(&resp.Diagnostics, "Cannot import Jira service account", err) {
		return
	}
	if item.ID == "" {
		resp.Diagnostics.AddError("Cannot import Jira service account", "The account is absent from the complete authorized list.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, item.state(accountState{}))...)
	saveScope(ctx, resp.Private, scope, &resp.Diagnostics)
}

func timeValue(value *time.Time) types.String {
	if value == nil {
		return types.StringNull()
	}
	return types.StringValue(timestamp(*value))
}
