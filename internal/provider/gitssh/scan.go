package gitssh

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewKnownHostsScanAction returns the explicit, non-pinning host key scan.
func NewKnownHostsScanAction() action.Action { return &knownHostsScanAction{} }

type knownHostsScanAction struct {
	client *hub.Client
}

var _ action.ActionWithConfigure = (*knownHostsScanAction)(nil)

type scanModel struct {
	Project types.String `tfsdk:"project_id"`
	Host    types.String `tfsdk:"host"`
	Port    types.Int64  `tfsdk:"port"`
}

type scanRequest struct {
	Host string `json:"host"`
	Port int    `json:"port"`
}

type scanResult struct {
	Host       string `json:"host"`
	Port       int    `json:"port"`
	KnownHosts string `json:"known_hosts"`
	Keys       []struct {
		KeyType     string `json:"key_type"`
		Fingerprint string `json:"fingerprint"`
		PublicKey   string `json:"public_key"`
		Line        string `json:"known_hosts_line"`
	} `json:"keys"`
}

func (*knownHostsScanAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_git_known_hosts_scan"
}

func (*knownHostsScanAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Asks the Hub to scan one host for public SSH key proposals. The action performs no trust decision and never changes Known Hosts. Independently verify the proposals before pinning any key.",
		Attributes: map[string]schema.Attribute{
			"project_id": schema.StringAttribute{Required: true, Description: "Canonical project UUID."},
			"host":       schema.StringAttribute{Required: true, Description: "Explicit hostname or IP address, without a port."},
			"port":       schema.Int64Attribute{Optional: true, Description: "SSH port between 1 and 65535. Defaults to 22."},
		},
	}
}

func (a *knownHostsScanAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	configure(req.ProviderData, &a.client, &resp.Diagnostics)
}

func (a *knownHostsScanAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var config scanModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	host, port := config.Host.ValueString(), config.Port.ValueInt64()
	if config.Port.IsNull() {
		port = 22
	}
	if len(host) > 253 || !explicitHost(host) || port < 1 || port > 65535 {
		resp.Diagnostics.AddError("Invalid SSH scan target", "Specify one explicit hostname or IP address and an optional port between 1 and 65535.")
		return
	}
	id := config.Project.ValueString()
	if !verifyTarget(ctx, a.client, id, &resp.Diagnostics) {
		return
	}
	request := projectRoute(id, "ssh-known-hosts", http.MethodPost, scanRequest{Host: host, Port: int(port)})
	request.Segments = append(request.Segments, "scan")
	var result scanResult
	if err := exchange(ctx, a.client, request, http.StatusOK, &result); err != nil {
		resp.Diagnostics.AddError("Cannot scan SSH host keys", err.Error())
		return
	}
	if result.Host != host || result.Port != int(port) || len(result.Keys) == 0 ||
		len(result.Keys) > 4 || len(result.KnownHosts) > maxSSHInput {
		resp.Diagnostics.AddError("Unexpected SSH scan response", "The Hub did not confirm proposals for the requested host and port.")
		return
	}
	lines, proposals := make([]string, 0, len(result.Keys)), make([]string, 0, len(result.Keys))
	token := knownHostToken(host, int(port))
	for _, k := range result.Keys {
		if !matchesPublicKey(k.PublicKey, k.KeyType, k.Fingerprint) || k.Line != token+" "+k.PublicKey {
			resp.Diagnostics.AddError("Unexpected SSH scan response", "The Hub did not return valid public key proposals for the requested host and port.")
			return
		}
		lines = append(lines, k.Line)
		proposals = append(proposals, fmt.Sprintf("%s\n%s", k.Fingerprint, k.Line))
	}
	if strings.Join(lines, "\n") != result.KnownHosts {
		resp.Diagnostics.AddError("Unexpected SSH scan response", "The Hub returned inconsistent Known Hosts proposals.")
		return
	}
	resp.Diagnostics.AddWarning("Unverified SSH host key proposals",
		"No pins were changed by this scan. Verify the fingerprints independently before accepting any key.\n\n"+strings.Join(proposals, "\n\n"))
}
