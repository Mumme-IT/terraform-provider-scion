// Package scim provides the Hub SCM catalog and SCIM administration.
package scim

import (
	"fmt"
	"net/http"
	"regexp"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
)

const (
	scmGate   = "scm.multi_provider"
	scimGate  = "hub.scim_provisioning"
	scmRead   = "Use an authenticated Hub credential."
	scimRead  = "Use a super-admin credential with hub.scim.read. A User Access Token must have the Hub boundary and hub_scim:read scope."
	scimWrite = "Supply an existing super-admin session JWT with hub.scim.update. User Access Tokens cannot perform this action."
)

var tokenIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type connection struct {
	client *hub.Client
}

func (c *connection) configure(data any, diags *diag.Diagnostics) {
	if data == nil {
		return
	}
	client, ok := data.(*hub.Client)
	if !ok || client == nil {
		diags.AddError("Unexpected Scion provider configuration", "This operation requires a configured Hub client.")
		return
	}
	c.client = client
}

func (c *connection) ready(diags *diag.Diagnostics) bool {
	if c.client == nil {
		diags.AddError("Scion Hub client not configured", "Configure the Scion provider before using this operation.")
		return false
	}
	return true
}

func requestError(response hub.Response, err error, expected int) error {
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return err
	}
	if response.StatusCode != expected {
		err = fmt.Errorf("The Hub returned HTTP %d; expected HTTP %d.", response.StatusCode, expected)
	} else if err != nil {
		err = fmt.Errorf("The Hub returned HTTP %d: %w.", response.StatusCode, err)
	}
	if err != nil && response.RequestID != "" {
		err = fmt.Errorf("%w Request ID: %s.", err, response.RequestID)
	}
	return err
}

func readSucceeded(diags *diag.Diagnostics, summary, gate, access string, response hub.Response, err error) bool {
	err = requestError(response, err, http.StatusOK)
	if err == nil {
		return true
	}
	detail := err.Error()
	switch response.StatusCode {
	case http.StatusNotFound:
		detail += " Check the Hub build and the " + gate + " experiment. This response does not distinguish an unavailable route from a disabled gate."
	case http.StatusUnauthorized, http.StatusForbidden:
		detail += " " + access
	}
	diags.AddError(summary, detail)
	return false
}
