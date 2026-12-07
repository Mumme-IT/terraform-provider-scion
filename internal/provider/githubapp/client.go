// Package githubapp exposes read-only Hub GitHub App data and explicit operator actions.
package githubapp

import (
	"context"
	"fmt"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
)

const (
	readPermission   = "hub.github_app.read"
	updatePermission = "hub.github_app.update"
	actionStateHint  = "The Hub may have made changes. Read the Hub state before invoking the action again."
)

type actionClient struct {
	client *hub.Client
}

func (a *actionClient) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

type dataSourceClient struct {
	client *hub.Client
}

func (d *dataSourceClient) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

func configureClient(data any, diagnostics *diag.Diagnostics) *hub.Client {
	if data == nil {
		return nil
	}
	client, ok := data.(*hub.Client)
	if !ok || client == nil {
		diagnostics.AddError("Unexpected Scion provider configuration", "This GitHub App operation requires a configured Hub client.")
		return nil
	}
	return client
}

func request(ctx context.Context, client *hub.Client, req hub.Request, result any, operation string, diagnostics *diag.Diagnostics) bool {
	if client == nil {
		diagnostics.AddError(operation, "Configure the Scion provider before using the GitHub App API.")
		return false
	}
	response, err := client.Do(ctx, req, result)
	var detail string
	switch {
	case response.StatusCode >= 200 && response.StatusCode < 300 && response.StatusCode != http.StatusOK:
		detail = fmt.Sprintf("The Hub returned HTTP %d; expected HTTP 200.", response.StatusCode)
	case err != nil:
		detail = err.Error()
	default:
		return true
	}
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		permission := readPermission
		if req.Method == http.MethodPost {
			permission = updatePermission
		}
		detail += " Use a user credential with " + permission + " in Hub scope."
	}
	if req.Method == http.MethodPost &&
		(response.StatusCode == 0 || response.StatusCode >= 500 || response.StatusCode >= 200 && response.StatusCode < 300) {
		detail += " " + actionStateHint
	}
	diagnostics.AddError(operation, detail)
	return false
}
