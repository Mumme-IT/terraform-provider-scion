package gitssh

import (
	"context"
	"math"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	actionschema "github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	dataschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewKnownHostsDataSource returns the read-only project Known Hosts view.
func NewKnownHostsDataSource() datasource.DataSource { return &knownHostsDataSource{} }

type knownHostsDataSource struct {
	client *hub.Client
}

var _ datasource.DataSourceWithConfigure = (*knownHostsDataSource)(nil)

type hostsModel struct {
	Project    types.String `tfsdk:"project_id"`
	Version    types.Int64  `tfsdk:"remote_version"`
	KnownHosts types.String `tfsdk:"known_hosts"`
	Source     types.String `tfsdk:"source"`
}

func (*knownHostsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_git_known_hosts"
}

func (*knownHostsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = dataschema.Schema{
		Description: "Reads existing project Known Hosts pins. Reading never scans, installs, or clears host keys.",
		Attributes: map[string]dataschema.Attribute{
			"project_id":     dataschema.StringAttribute{Required: true, Description: "Canonical project UUID."},
			"known_hosts":    dataschema.StringAttribute{Computed: true, Description: "Existing public Known Hosts pins. Empty when no pins are set."},
			"remote_version": dataschema.Int64Attribute{Computed: true, Description: "Hub version shared with the project Git SSH key."},
			"source":         dataschema.StringAttribute{Computed: true, Description: "Hub-reported source: pinned, scanned, or empty."},
		},
	}
}

func (d *knownHostsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	configure(req.ProviderData, &d.client, &resp.Diagnostics)
}

func (d *knownHostsDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var config hostsModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := config.Project.ValueString()
	if !verifyTarget(ctx, d.client, id, &resp.Diagnostics) {
		return
	}
	hosts, err := readHosts(ctx, d.client, id)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read project Known Hosts", err.Error())
		return
	}
	config.KnownHosts, config.Source = types.StringValue(hosts.KnownHosts), types.StringValue(hosts.Source)
	config.Version = types.Int64Value(hosts.Version)
	resp.Diagnostics.Append(resp.State.Set(ctx, &config)...)
}

// NewKnownHostsSetAction returns the explicit CAS action for changing project trust.
func NewKnownHostsSetAction() action.Action { return &knownHostsSetAction{} }

type knownHostsSetAction struct {
	client *hub.Client
}

var (
	_ action.ActionWithConfigure      = (*knownHostsSetAction)(nil)
	_ action.ActionWithValidateConfig = (*knownHostsSetAction)(nil)
)

type setModel struct {
	Project         types.String `tfsdk:"project_id"`
	KnownHosts      types.String `tfsdk:"known_hosts"`
	ExpectedVersion types.Int64  `tfsdk:"expected_version"`
	ConfirmTrust    types.Bool   `tfsdk:"confirm_trust"`
}

func (*knownHostsSetAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_git_known_hosts_set"
}

func (*knownHostsSetAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = actionschema.Schema{
		Description: "Replaces the complete Known Hosts pin set using a compare-and-swap. Verify the proposed host keys independently before invoking this action. It never scans or deletes the project SSH key.",
		Attributes: map[string]actionschema.Attribute{
			"project_id":       actionschema.StringAttribute{Required: true, Description: "Canonical project UUID."},
			"known_hosts":      actionschema.StringAttribute{Required: true, Description: "Explicitly verified public lines for one host and port. Set an empty string to deliberately clear all pins. Never supply secrets."},
			"expected_version": actionschema.Int64Attribute{Required: true, Description: "Current positive version from project Git Known Hosts or the project Git SSH key."},
			"confirm_trust":    actionschema.BoolAttribute{Required: true, Description: "Set true only after verifying the keys independently or deciding to clear the pins."},
		},
	}
}

func (a *knownHostsSetAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	configure(req.ProviderData, &a.client, &resp.Diagnostics)
}

func (*knownHostsSetAction) ValidateConfig(ctx context.Context, req action.ValidateConfigRequest, resp *action.ValidateConfigResponse) {
	var config setModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if !resp.Diagnostics.HasError() {
		config.requestBody(&resp.Diagnostics)
	}
}

func (a *knownHostsSetAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var config setModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body := config.requestBody(&resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if config.ConfirmTrust.IsUnknown() || config.KnownHosts.IsUnknown() || config.ExpectedVersion.IsUnknown() {
		resp.Diagnostics.AddError("Incomplete Known Hosts trust decision", "Resolve the explicit trust decision, pins, and expected version before invoking the action.")
		return
	}
	id := config.Project.ValueString()
	if !verifyTarget(ctx, a.client, id, &resp.Diagnostics) {
		return
	}
	prior, err := readHosts(ctx, a.client, id)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read project Known Hosts before setting pins", err.Error())
		return
	}
	if prior.Version != body.ExpectedVersion {
		resp.Diagnostics.AddError("Known Hosts version changed", "Read the current Known Hosts, review the trust decision, and provide its current version.")
		return
	}
	var written hostsMetadata
	err = exchange(ctx, a.client, projectRoute(id, "ssh-known-hosts", http.MethodPut, body), http.StatusOK, &written)
	if err != nil {
		resp.Diagnostics.AddError("Cannot confirm Known Hosts write", err.Error()+" Verify the target before attempting another write.")
		return
	}
	if written != (hostsMetadata{Project: id, Version: body.ExpectedVersion + 1, KnownHosts: body.KnownHosts, Source: body.Source}) {
		resp.Diagnostics.AddError("Unexpected Known Hosts write response", "The Hub did not confirm the requested pins and next version. Verify the target before attempting another write.")
		return
	}
	actual, err := readHosts(ctx, a.client, id)
	if err != nil || actual != written {
		resp.Diagnostics.AddError("Cannot read back the Known Hosts write", "The Hub did not confirm the returned pins and version. Verify the target before attempting another write.")
	}
}

func (m setModel) requestBody(diagnostics *diag.Diagnostics) hostsWrite {
	if !m.ConfirmTrust.IsUnknown() && !m.ConfirmTrust.ValueBool() {
		diagnostics.AddAttributeError(path.Root("confirm_trust"), "Explicit trust decision required", "Set confirm_trust to true after independent verification or a deliberate decision to clear the pins.")
	}
	version := m.ExpectedVersion.ValueInt64()
	if !m.ExpectedVersion.IsUnknown() && (version < 1 || version == math.MaxInt64) {
		diagnostics.AddAttributeError(path.Root("expected_version"), "Invalid Known Hosts version", "Use the current positive version returned by the Hub.")
	}
	if m.KnownHosts.IsUnknown() {
		return hostsWrite{}
	}
	if m.KnownHosts.IsNull() {
		diagnostics.AddAttributeError(path.Root("known_hosts"), "Explicit Known Hosts input required", "Set verified public lines or an explicit empty string to clear the pins.")
		return hostsWrite{}
	}
	normalized, err := normalizeKnownHosts(m.KnownHosts.ValueString())
	if err != nil {
		diagnostics.AddAttributeError(path.Root("known_hosts"), "Invalid Known Hosts input", err.Error())
	}
	body := hostsWrite{KnownHosts: normalized, ExpectedVersion: version}
	if normalized != "" {
		body.Source = "pinned"
	}
	return body
}

func verifyTarget(ctx context.Context, client *hub.Client, id string, diagnostics *diag.Diagnostics) bool {
	if _, err := checkScope(ctx, client, id, projectScope{}); err != nil {
		diagnostics.AddError("Cannot verify project Git SSH scope", err.Error())
		return false
	}
	return true
}
