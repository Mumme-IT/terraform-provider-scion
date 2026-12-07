package jira

import (
	"context"
	"errors"
	"net/http"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewConfigResource manages the Hub's Jira site connection.
func NewConfigResource() resource.Resource { return &configResource{} }

type configResource struct{ clientData }

var _ resource.ResourceWithConfigure = (*configResource)(nil)
var _ resource.ResourceWithImportState = (*configResource)(nil)

type configState struct {
	ID              types.String `tfsdk:"id"`
	SiteURL         types.String `tfsdk:"site_url"`
	CloudID         types.String `tfsdk:"cloud_id"`
	WebhooksEnabled types.Bool   `tfsdk:"webhooks_enabled"`
	MCPEnabled      types.Bool   `tfsdk:"mcp_enabled"`
}

func (s siteConfig) state() configState {
	return configState{
		ID: types.StringValue("hub"), SiteURL: types.StringValue(s.SiteURL), CloudID: optionalString(s.CloudID),
		WebhooksEnabled: types.BoolPointerValue(s.WebhooksEnabled), MCPEnabled: types.BoolPointerValue(s.MCPEnabled),
	}
}

func (*configResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_jira_config"
}

func (*configResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages the Jira Cloud site connection. Requires a Scion interactive session and hub.jira.update to write. Destroy disconnects the site without force and leaves endpoint and webhook secret settings intact. Use a single writer; the API does not expose a caller-supplied configuration revision.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, Description: "Import ID: hub."},
			"site_url": schema.StringAttribute{Required: true, Validators: []validator.String{
				validateString(sitePattern.MatchString, "Use a canonical HTTPS origin on a single lowercase atlassian.net subdomain.")}},
			"cloud_id": schema.StringAttribute{Optional: true, Computed: true, Validators: []validator.String{uuidValidator},
				Description: "Atlassian Cloud UUID. Omit to use the value resolved by the Hub."},
			"webhooks_enabled": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				Description: "Stored webhook configuration flag. The baseline Hub does not provide Jira ingress."},
			"mcp_enabled": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(false)},
		},
	}
}

func (r *configResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.configure(req.ProviderData, &resp.Diagnostics)
}

func (r *configResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan configState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	scope, err := r.currentScope(ctx, "", true)
	if addError(&resp.Diagnostics, "Cannot manage Jira site", err) {
		return
	}
	current, err := r.readConfig(ctx)
	if addError(&resp.Diagnostics, "Cannot read Jira site", err) {
		return
	}
	if *current.Configured {
		requireImport(&resp.Diagnostics, "Jira site configuration already exists", "site_url", "hub")
		return
	}
	if current.CloudID != "" {
		resp.Diagnostics.AddError("Cannot create Jira site connection", "The Hub reports a Cloud ID without a site. Resolve the settings before connecting a site.")
		return
	}
	item, err := r.writeConfig(ctx, plan, configState{})
	if addError(&resp.Diagnostics, "Cannot confirm Jira site creation", err) {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, item.state())...)
	saveScope(ctx, resp.Private, scope, &resp.Diagnostics)
}

func (r *configResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state configState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	scope, ok := r.checkScope(ctx, req.Private, "", false, &resp.Diagnostics)
	if !ok {
		return
	}
	item, err := r.readConfig(ctx)
	if addError(&resp.Diagnostics, "Cannot read Jira site", err) {
		return
	}
	if item.disconnected() {
		resp.State.RemoveResource(ctx)
		return
	}
	if !*item.Configured {
		resp.Diagnostics.AddError("Cannot read Jira site connection", "The Hub has Jira settings but no connected site. Resolve the settings before managing the site.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, item.state())...)
	saveScope(ctx, resp.Private, scope, &resp.Diagnostics)
}

func (r *configResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, before configState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &before)...)
	if resp.Diagnostics.HasError() {
		return
	}
	_, ok := r.checkScope(ctx, req.Private, "", true, &resp.Diagnostics)
	if !ok {
		return
	}
	current, err := r.readConfig(ctx)
	if addError(&resp.Diagnostics, "Cannot read Jira site", err) {
		return
	}
	if current.state() != before {
		resp.Diagnostics.AddError("Cannot update Jira site", changed)
		return
	}
	item, err := r.writeConfig(ctx, plan, before)
	if addError(&resp.Diagnostics, "Cannot confirm Jira site update", err) {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, item.state())...)
}

func (r *configResource) writeConfig(ctx context.Context, plan, before configState) (siteConfig, error) {
	body := map[string]any{}
	if plan.SiteURL != before.SiteURL {
		body["site_url"] = plan.SiteURL.ValueString()
	}
	if !plan.CloudID.IsUnknown() && !plan.CloudID.IsNull() && (plan.CloudID != before.CloudID || plan.SiteURL != before.SiteURL) {
		body["cloud_id"] = plan.CloudID.ValueString()
	}
	if plan.WebhooksEnabled != before.WebhooksEnabled {
		body["webhooks_enabled"] = plan.WebhooksEnabled.ValueBool()
	}
	if plan.MCPEnabled != before.MCPEnabled {
		body["mcp_enabled"] = plan.MCPEnabled.ValueBool()
	}

	var reply siteConfig
	if err := r.request(ctx, http.MethodPut, configRoute, body, &reply, http.StatusOK); err != nil {
		return siteConfig{}, err
	}
	if !reply.valid() || reply.CloudIDError != "" {
		return siteConfig{}, recovery("hub", errors.New("The Hub did not confirm Jira configuration or Cloud ID resolution."))
	}
	item, err := r.readConfig(ctx)
	if err != nil {
		return item, recovery("hub", err)
	}
	observed := item.state()
	if observed != reply.state() || observed.SiteURL != plan.SiteURL ||
		observed.MCPEnabled != plan.MCPEnabled || observed.WebhooksEnabled != plan.WebhooksEnabled ||
		(!plan.CloudID.IsUnknown() && !plan.CloudID.IsNull() && plan.CloudID != observed.CloudID) || item.CloudID == "" {
		return item, recovery("hub", errors.New("The configured Jira site did not match the requested configuration."))
	}
	return item, nil
}

func (r *configResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var before configState
	resp.Diagnostics.Append(req.State.Get(ctx, &before)...)
	if resp.Diagnostics.HasError() {
		return
	}
	_, ok := r.checkScope(ctx, req.Private, "", true, &resp.Diagnostics)
	if !ok {
		return
	}
	current, err := r.readConfig(ctx)
	if addError(&resp.Diagnostics, "Cannot read Jira site", err) || current.disconnected() {
		return
	}
	if current.state() != before {
		resp.Diagnostics.AddError("Cannot disconnect Jira site", changed)
		return
	}
	err = r.request(ctx, http.MethodDelete, configRoute, nil, nil, http.StatusNoContent)
	if addError(&resp.Diagnostics, "Cannot disconnect Jira site", err) {
		return
	}
	item, err := r.readConfig(ctx)
	if !addError(&resp.Diagnostics, "Cannot confirm Jira site disconnect", err) && !item.disconnected() {
		resp.Diagnostics.AddError("Cannot confirm Jira site disconnect", "The Hub still reports Jira site settings after the disconnect.")
	}
}

func (r *configResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if req.ID != "hub" {
		resp.Diagnostics.AddError("Invalid Jira site import ID", `Use "hub".`)
		return
	}
	scope, err := r.currentScope(ctx, "", false)
	if addError(&resp.Diagnostics, "Cannot verify Jira caller", err) {
		return
	}
	item, err := r.readConfig(ctx)
	if addError(&resp.Diagnostics, "Cannot import Jira site", err) {
		return
	}
	if !*item.Configured {
		resp.Diagnostics.AddAttributeError(path.Root("site_url"), "Cannot import Jira site", "No Jira site is connected.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, item.state())...)
	saveScope(ctx, resp.Private, scope, &resp.Diagnostics)
}
