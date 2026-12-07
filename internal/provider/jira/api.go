// Package jira manages the Jira integration exposed by the baseline Scion Hub.
package jira

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/credentials"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	uuidPattern    = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	jiraIDPattern  = regexp.MustCompile(`^[0-9]{1,32}$`)
	jiraKeyPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)
	sitePattern    = regexp.MustCompile(`^https://[a-z0-9]([a-z0-9-]*[a-z0-9])?\.atlassian\.net$`)

	configRoute  = []string{"jira"}
	accountRoute = []string{"jira", "service-accounts"}
	linksRoute   = []string{"jira", "links"}
)

const (
	sessionRequired = "This Jira operation requires a previously supplied Scion interactive session credential. A user access token can only read."
	unconfirmed     = "The write outcome could not be confirmed. Refresh and check the Hub before repeating the operation."
	changed         = "The Jira object changed since refresh. Refresh and plan again before writing."
)

type clientData struct{ client *hub.Client }

func (c *clientData) configure(data any, diagnostics *diag.Diagnostics) {
	if data == nil {
		return
	}
	client, ok := data.(*hub.Client)
	if !ok || client == nil {
		diagnostics.AddError("Cannot configure Jira feature", "Expected a Scion Hub client.")
		return
	}
	c.client = client
}

func validateString(check func(string) bool, detail string) validator.String {
	return stringCheck{check: check, detail: detail}
}

type stringCheck struct {
	check  func(string) bool
	detail string
}

func (v stringCheck) Description(context.Context) string         { return v.detail }
func (v stringCheck) MarkdownDescription(context.Context) string { return v.detail }
func (v stringCheck) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() && !v.check(req.ConfigValue.ValueString()) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid Jira attribute", v.detail)
	}
}

func validUUID(value string) bool {
	return uuidPattern.MatchString(value) && value != "00000000-0000-0000-0000-000000000000"
}
func validAccess(value string) bool { return value == "read" || value == "read_write" }
func validText(value string, limit int) bool {
	return len(value) > 0 && len(value) <= limit && strings.TrimSpace(value) == value && strings.IndexFunc(value, unicode.IsControl) == -1
}

var uuidValidator = validateString(validUUID, "Use a canonical lowercase UUID.")

func projectRoute(id string) []string  { return []string{"projects", id, "jira"} }
func accountItem(id string) []string   { return []string{"jira", "service-accounts", id} }
func timestamp(value time.Time) string { return value.UTC().Format(time.RFC3339Nano) }

func optionalString(value string) types.String {
	if value == "" {
		return types.StringNull()
	}
	return types.StringValue(value)
}

func addError(d *diag.Diagnostics, op string, err error) bool {
	if err == nil {
		return false
	}
	d.AddError(op, err.Error())
	return true
}

func (c clientData) request(ctx context.Context, method string, route []string, body, result any, expected ...int) error {
	_, err := c.exchange(ctx, method, route, body, result, expected...)
	return err
}

func (c clientData) exchange(ctx context.Context, method string, route []string, body, result any, expected ...int) (int, error) {
	reply, err := c.client.Do(ctx, hub.Request{Method: method, Segments: route, Body: body}, result)
	for _, status := range expected {
		if err == nil && reply.StatusCode == status {
			return status, nil
		}
	}
	detail := credentials.RequestFailure(reply.StatusCode, err)
	var failure *hub.APIError
	if errors.As(err, &failure) {
		// Only interpolate codes with pinned meanings. Even a valid-looking
		// arbitrary code or request ID can echo a submitted credential.
		switch failure.Code {
		case "not_found":
			detail += " Verify the target and the hub.jira_integration experiment; a 404 does not establish absence."
		case "forbidden", "unauthorized":
			detail += " (" + failure.Code + ")"
		case "version_conflict", "concurrent_update", "site_changed":
			detail += " (" + failure.Code + ") " + changed
		case "jira_site_has_links":
			detail += " (jira_site_has_links) Remove the affected project links before changing or disconnecting the site."
		case "asa_in_use":
			detail += " (asa_in_use) Remove the account's project links before deleting it."
		case "asa_name_conflict", "asa_account_id_conflict", "conflict":
			detail += " (" + failure.Code + ") Check whether the object already exists and should be imported."
		case "previous_site_binding_conflict":
			detail += " (previous_site_binding_conflict) Check the binding from the previous Jira site."
		case "validation_error", "invalid_request", "updated_required", "jira_site_not_configured",
			"asa_account_id_mismatch", "secret_backend_error", "invalid_jira_project_key", "jira_link_not_assigned",
			"access_level_not_allowed", "asa_not_found", "jira_project_not_visible", "asa_auth_failed", "invalid_scope",
			"atlassian_timeout", "atlassian_network_error", "atlassian_upstream_error", "jira_invalid_config",
			"mcp_api_token_auth_disabled", "mcp_forbidden":
			detail += " (" + failure.Code + ")"
		}
	}
	if method != http.MethodGet && (reply.StatusCode < 300 || reply.StatusCode >= 500) {
		detail += " " + unconfirmed
	}
	return reply.StatusCode, errors.New(detail)
}

type siteConfig struct {
	SiteURL                 string     `json:"site_url"`
	CloudID                 string     `json:"cloud_id"`
	Configured              *bool      `json:"configured"`
	WebhooksEnabled         *bool      `json:"webhooks_enabled"`
	MCPEnabled              *bool      `json:"mcp_enabled"`
	MCPURL                  string     `json:"mcp_url"`
	APIBaseURL              string     `json:"api_base_url"`
	AuthURL                 string     `json:"auth_url"`
	WebhookSecretSet        *bool      `json:"webhook_secret_set"`
	PreviousSecretExpiresAt *time.Time `json:"previous_secret_expires_at"`
	CloudIDError            string     `json:"cloud_id_error"`
}

func (s siteConfig) valid() bool {
	return s.Configured != nil && *s.Configured == (s.SiteURL != "") &&
		(s.SiteURL == "" || sitePattern.MatchString(s.SiteURL)) &&
		(s.CloudID == "" || validUUID(s.CloudID)) &&
		s.WebhooksEnabled != nil && s.MCPEnabled != nil && s.WebhookSecretSet != nil
}

func (s siteConfig) disconnected() bool {
	return !*s.Configured && s.CloudID == "" && !*s.WebhooksEnabled && !*s.MCPEnabled
}

func (c clientData) readConfig(ctx context.Context) (siteConfig, error) {
	var site siteConfig
	err := c.request(ctx, http.MethodGet, configRoute, nil, &site, http.StatusOK)
	if err == nil && !site.valid() {
		err = errors.New("The Hub returned incomplete or unexpected Jira configuration.")
	}
	return site, err
}

type status struct {
	State     string `json:"state"`
	MCPOK     *bool  `json:"mcp_ok"`
	MCPReadOK *bool  `json:"mcp_read_ok"`
}

type account struct {
	ID                   string     `json:"id"`
	Name                 string     `json:"name"`
	ClientID             string     `json:"client_id"`
	AccountID            string     `json:"account_id"`
	DisplayName          string     `json:"display_name"`
	MCPKeyPresent        *bool      `json:"mcp_key_present"`
	MCPReadKeyPresent    *bool      `json:"mcp_read_key_present"`
	MCPKeySetAt          *time.Time `json:"mcp_key_set_at"`
	MCPReadKeySetAt      *time.Time `json:"mcp_read_key_set_at"`
	AssignedProjectCount int64      `json:"assigned_project_count"`
	Status               status     `json:"status"`
	Updated              time.Time  `json:"updated"`
}

func (a account) valid() bool {
	return validUUID(a.ID) && validText(a.Name, 128) && validText(a.ClientID, 256) && a.AccountID != "" &&
		!a.Updated.IsZero() && a.MCPKeyPresent != nil && a.MCPReadKeyPresent != nil
}

func (c clientData) accounts(ctx context.Context) ([]account, error) {
	var list struct {
		Accounts []account `json:"service_accounts"`
		Total    *int      `json:"total"`
	}
	if err := c.request(ctx, http.MethodGet, accountRoute, nil, &list, http.StatusOK); err != nil {
		return nil, err
	}
	if list.Total == nil {
		return nil, errors.New("The Hub did not report the Jira account list size.")
	}
	err := validateList(list.Total, list.Accounts, func(a account) (string, bool) { return a.ID, a.valid() })
	return list.Accounts, err
}

func validateList[T any](total *int, entries []T, identify func(T) (string, bool)) error {
	if entries == nil || total != nil && *total != len(entries) {
		return errors.New("The Hub returned an incomplete Jira list.")
	}
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		id, valid := identify(entry)
		if !valid || seen[id] {
			return errors.New("The Hub returned an invalid or duplicate Jira list entry.")
		}
		seen[id] = true
	}
	return nil
}

func (c clientData) readAccount(ctx context.Context, id string) (account, error) {
	rows, err := c.accounts(ctx)
	for _, row := range rows {
		if row.ID == id {
			return row, err
		}
	}
	return account{}, err
}

type binding struct {
	ID             string    `json:"id"`
	JiraProjectID  string    `json:"jira_project_id"`
	JiraProjectKey string    `json:"jira_project_key"`
	CloudID        string    `json:"cloud_id"`
	State          string    `json:"state"`
	VerifiedAt     time.Time `json:"verified_at"`
}

func (b binding) valid() bool {
	return validUUID(b.ID) && jiraIDPattern.MatchString(b.JiraProjectID) &&
		jiraKeyPattern.MatchString(b.JiraProjectKey) && validUUID(b.CloudID) && b.State != ""
}

type projectJira struct {
	Linked          *bool  `json:"linked"`
	SiteConfigured  *bool  `json:"site_configured"`
	CloudIDResolved *bool  `json:"cloud_id_resolved"`
	CloudID         string `json:"cloud_id"`
	ServiceAccount  *struct {
		ID     string `json:"id"`
		Status status `json:"status"`
	} `json:"service_account"`
	AccessLevel    string     `json:"access_level"`
	EffectiveReady *bool      `json:"effective_ready"`
	MCPAvailable   *bool      `json:"mcp_available"`
	CanAssign      *bool      `json:"can_assign"`
	CanBind        *bool      `json:"can_bind"`
	Status         *status    `json:"status"`
	Updated        *time.Time `json:"updated"`
	Bindings       []binding  `json:"bindings"`
}

func (p projectJira) valid() error {
	if p.Linked == nil || p.SiteConfigured == nil || p.CloudIDResolved == nil ||
		p.CanAssign == nil || p.CanBind == nil || *p.CloudIDResolved != (p.CloudID != "") ||
		(p.CloudID != "" && !validUUID(p.CloudID)) {
		return errors.New("The Hub returned incomplete or unexpected Jira project metadata.")
	}
	if *p.Linked {
		if p.ServiceAccount == nil || !validUUID(p.ServiceAccount.ID) || !validAccess(p.AccessLevel) ||
			p.Updated == nil || p.Updated.IsZero() || p.Status == nil {
			return errors.New("The Hub returned incomplete Jira project link metadata.")
		}
	} else if p.ServiceAccount != nil || len(p.Bindings) != 0 || p.Updated != nil || p.AccessLevel != "" {
		return errors.New("The Hub returned inconsistent Jira project link metadata.")
	}
	return validateList(nil, p.Bindings, func(b binding) (string, bool) { return b.JiraProjectID, b.valid() })
}

func (p projectJira) binding(id string) binding {
	for _, entry := range p.Bindings {
		if entry.JiraProjectID == id {
			return entry
		}
	}
	return binding{}
}

func (p projectJira) requirePermission(assign bool) error {
	if assign && *p.CanAssign {
		return nil
	}
	if !assign && *p.CanBind {
		return nil
	}
	if assign {
		return errors.New("The Hub did not grant Jira assignment permission. Check hub.jira.update in the target scope.")
	}
	return errors.New("The Hub did not grant Jira binding permission. Check project.update or hub.jira.update.")
}

func (c clientData) readProject(ctx context.Context, id string) (projectJira, error) {
	var p projectJira
	err := c.request(ctx, http.MethodGet, projectRoute(id), nil, &p, http.StatusOK)
	if err == nil {
		err = p.valid()
	}
	return p, err
}

func recovery(id string, err error) error {
	return fmt.Errorf("%s Check the confirmed target and, if needed, import with %q. %w", unconfirmed, id, err)
}

func requireImport(d *diag.Diagnostics, summary, attribute, id string) {
	d.AddAttributeError(path.Root(attribute), summary, "Import the existing object before managing it: "+id)
}
