package scim

import (
	"context"
	"errors"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ action.ActionWithConfigure = (*configSetAction)(nil)
	_ action.ActionWithConfigure = (*tokenRevokeAction)(nil)
)

type configSetAction struct{ connection }
type tokenRevokeAction struct{ connection }

// NewConfigSetAction returns the explicit partial SCIM settings update action.
func NewConfigSetAction() action.Action {
	return &configSetAction{}
}

// NewTokenRevokeAction returns the explicit SCIM token revocation action.
func NewTokenRevokeAction() action.Action {
	return &tokenRevokeAction{}
}

func (*configSetAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_scim_config_set"
}

func (*configSetAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Sets only the specified SCIM settings. Requires at least one field, the hub.scim_provisioning experiment, DB-backed operational settings, and a pre-supplied super-admin session JWT with hub.scim.update. Read scim_config afterwards to verify the effective settings.",
		Attributes: map[string]schema.Attribute{
			"enabled":               schema.BoolAttribute{Optional: true},
			"default_role":          schema.StringAttribute{Optional: true, Description: "Either member or viewer."},
			"max_tokens":            schema.Int64Attribute{Optional: true, Description: "Maximum active tokens, from 1 to 50."},
			"token_max_expiry_days": schema.Int64Attribute{Optional: true, Description: "Maximum token lifetime in days, from 1 to 365."},
			"rate_limit_per_minute": schema.Int64Attribute{Optional: true, Description: "Request limit per minute, from 1 to 10000."},
			"delete_mode":           schema.StringAttribute{Optional: true, Description: "Either safe_delete or deactivate."},
		},
	}
}

func (a *configSetAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.configure(req.ProviderData, &resp.Diagnostics)
}

func (a *configSetAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var update configValues
	resp.Diagnostics.Append(req.Config.Get(ctx, &update)...)
	if resp.Diagnostics.HasError() || !a.ready(&resp.Diagnostics) {
		return
	}
	switch {
	case update == (configValues{}):
		resp.Diagnostics.AddError("Empty SCIM configuration update", "Specify at least one SCIM setting to update.")
	case update.DefaultRole != nil && *update.DefaultRole != "member" && *update.DefaultRole != "viewer":
		resp.Diagnostics.AddAttributeError(path.Root("default_role"), "Invalid default role", "Use member or viewer.")
	case update.DeleteMode != nil && *update.DeleteMode != "safe_delete" && *update.DeleteMode != "deactivate":
		resp.Diagnostics.AddAttributeError(path.Root("delete_mode"), "Invalid delete mode", "Use safe_delete or deactivate.")
	case outOfRange(update.MaxTokens, 1, 50):
		resp.Diagnostics.AddAttributeError(path.Root("max_tokens"), "Invalid maximum token count", "Use an integer from 1 to 50.")
	case outOfRange(update.TokenMaxExpiryDays, 1, 365):
		resp.Diagnostics.AddAttributeError(path.Root("token_max_expiry_days"), "Invalid maximum token lifetime", "Use an integer from 1 to 365.")
	case outOfRange(update.RateLimitPerMinute, 1, 10000):
		resp.Diagnostics.AddAttributeError(path.Root("rate_limit_per_minute"), "Invalid rate limit", "Use an integer from 1 to 10000.")
	}
	if resp.Diagnostics.HasError() {
		return
	}

	var result configValues
	response, err := a.client.Do(ctx, hub.Request{Method: http.MethodPut, Segments: configRoute(), Body: update}, &result)
	if !writeSucceeded(&resp.Diagnostics, "Cannot set SCIM configuration", "scim_config", response, err, http.StatusOK) {
		return
	}
	if !result.complete() || !update.matches(result) {
		resp.Diagnostics.AddError("SCIM configuration update not confirmed", "The Hub did not return the requested effective settings. Read scim_config before invoking this action again.")
	}
}

func outOfRange(value *int64, min, max int64) bool {
	return value != nil && (*value < min || *value > max)
}

func (v configValues) matches(result configValues) bool {
	return matchesField(v.Enabled, result.Enabled) && matchesField(v.DefaultRole, result.DefaultRole) &&
		matchesField(v.MaxTokens, result.MaxTokens) && matchesField(v.TokenMaxExpiryDays, result.TokenMaxExpiryDays) &&
		matchesField(v.RateLimitPerMinute, result.RateLimitPerMinute) && matchesField(v.DeleteMode, result.DeleteMode)
}

func matchesField[T comparable](requested, effective *T) bool {
	return requested == nil || effective != nil && *requested == *effective
}

func (*tokenRevokeAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_scim_token_revoke"
}

func (*tokenRevokeAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Revokes one SCIM bearer token immediately. Requires a pre-supplied super-admin session JWT with hub.scim.update and the hub.scim_provisioning experiment. Read scim_tokens with include_revoked = true afterwards to verify revocation.",
		Attributes: map[string]schema.Attribute{
			"token_id": schema.StringAttribute{Required: true, Description: "Canonical UUID from SCIM token metadata."},
		},
	}
}

func (a *tokenRevokeAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.configure(req.ProviderData, &resp.Diagnostics)
}

func (a *tokenRevokeAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var config struct {
		TokenID types.String `tfsdk:"token_id"`
	}
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() || !a.ready(&resp.Diagnostics) {
		return
	}
	id := config.TokenID.ValueString()
	if !tokenIDPattern.MatchString(id) {
		resp.Diagnostics.AddAttributeError(path.Root("token_id"), "Invalid SCIM token ID", "Use a canonical token UUID from scim_tokens.")
		return
	}
	response, err := a.client.Do(ctx, hub.Request{
		Method: http.MethodPost, Segments: []string{"admin", "scim", "tokens", id, "revoke"},
	}, nil)
	writeSucceeded(&resp.Diagnostics, "Cannot revoke SCIM token", "scim_tokens with include_revoked = true", response, err, http.StatusNoContent)
}

func writeSucceeded(diags *diag.Diagnostics, summary, readback string, response hub.Response, err error, expected int) bool {
	err = requestError(response, err, expected)
	if err == nil {
		return true
	}
	detail := err.Error()
	var apiError *hub.APIError
	switch {
	case response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden:
		detail += " " + scimWrite
	case response.StatusCode == http.StatusNotFound:
		detail += " Check the Hub build, the " + scimGate + " experiment, and the target. HTTP 404 does not confirm the requested change."
	case response.StatusCode == http.StatusNotImplemented && expected == http.StatusOK &&
		errors.As(err, &apiError) && apiError.Code == "not_implemented":
		detail += " Setting SCIM configuration requires DB-backed operational settings."
	case response.StatusCode == http.StatusConflict:
		detail += " Read " + readback + " and review the current values before invoking this action again."
	case response.StatusCode < http.StatusBadRequest || response.StatusCode >= http.StatusInternalServerError:
		detail += " The result is unknown. Read " + readback + " before invoking this action again."
	}
	diags.AddError(summary, detail)
	return false
}
