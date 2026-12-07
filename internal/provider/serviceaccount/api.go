// Package serviceaccount manages Scion registrations for GCP service accounts.
package serviceaccount

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	hubScope     = "hub"
	userScope    = "user"
	projectScope = "project"
	collection   = "gcp-service-accounts"
)

var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type locator struct {
	scope, scopeID, id string
}

func parseImportID(input string) (locator, error) {
	parts := strings.Split(input, "/")
	if len(parts) == 2 && parts[0] == hubScope {
		return newLocator(parts[0], "", parts[1])
	}
	if len(parts) == 3 && (parts[0] == userScope || parts[0] == projectScope) {
		return newLocator(parts[0], parts[1], parts[2])
	}
	return locator{}, errors.New("use hub/<registration UUID>, user/<user UUID>/<registration UUID>, or project/<project UUID>/<registration UUID>")
}

func newLocator(scope, scopeID, id string) (locator, error) {
	target, err := newScope(scope, scopeID)
	if err != nil {
		return locator{}, err
	}
	if !canonicalUUID.MatchString(id) {
		return locator{}, errors.New("the registration ID must be a canonical lowercase UUID")
	}
	target.id = id
	return target, nil
}

func newScope(scope, scopeID string) (locator, error) {
	switch scope {
	case hubScope:
		if scopeID != "" {
			return locator{}, errors.New("omit scope_id for hub scope; the Hub resolves it")
		}
	case userScope, projectScope:
		if !canonicalUUID.MatchString(scopeID) {
			return locator{}, errors.New("scope_id must be a canonical lowercase UUID for user or project scope")
		}
	default:
		return locator{}, errors.New("scope must be hub, user, or project")
	}
	return locator{scope: scope, scopeID: scopeID}, nil
}

func (l locator) String() string {
	if l.scope == hubScope {
		return l.scope + "/" + l.id
	}
	return l.scope + "/" + l.scopeID + "/" + l.id
}

func (l locator) collectionRoute() ([]string, url.Values) {
	if l.scope == projectScope {
		return []string{"projects", l.scopeID, collection}, nil
	}
	return []string{collection}, url.Values{"scope": {hubScope}}
}

func (l locator) itemRoute() []string {
	if l.scope == projectScope {
		return []string{"projects", l.scopeID, collection, l.id}
	}
	return []string{collection, l.id}
}

type registrationSpec struct {
	Email       string   `json:"email"`
	ProjectID   string   `json:"projectId"`
	DisplayName string   `json:"displayName"`
	Scopes      []string `json:"defaultScopes,omitempty"`
}

type registration struct {
	registrationSpec
	ID                 string `json:"id"`
	Scope              string `json:"scope"`
	ScopeID            string `json:"scopeId"`
	CreatedBy          string `json:"createdBy"`
	Managed            *bool  `json:"managed"`
	Verified           *bool  `json:"verified"`
	VerificationStatus string `json:"verificationStatus"`
}

func (l locator) checkIdentity(item registration) error {
	if !canonicalUUID.MatchString(item.ID) || (l.id != "" && item.ID != l.id) ||
		item.Scope != l.scope || (l.scope != hubScope && item.ScopeID != l.scopeID) ||
		(l.scope == userScope && item.CreatedBy != l.scopeID) {
		return errors.New("the Hub returned a registration with a different or invalid ID, scope, or owner")
	}
	// Hub scopeId is registration provenance, not a Hub identifier.
	return nil
}

func (item registration) checkFields() error {
	if !validEmail(item.Email) || item.ProjectID == "" || item.Managed == nil || item.Verified == nil {
		return errors.New("the Hub did not return the required registration metadata")
	}
	switch item.VerificationStatus {
	case "", "unverified", "verified", "failed":
		return nil
	default:
		return errors.New("the Hub returned an unsupported verification status")
	}
}

func (item registration) status() string {
	if item.VerificationStatus != "" {
		return item.VerificationStatus
	}
	if *item.Verified {
		return "verified"
	}
	return "unverified"
}

func validEmail(email string) bool {
	local, domain, ok := strings.Cut(email, "@")
	return ok && local != "" && domain != "" && email == strings.TrimSpace(email) &&
		!strings.ContainsAny(email, " \t\r\n/") && !strings.ContainsRune(domain, '@')
}

func readCaller(ctx context.Context, client *hub.Client, target locator, prior string) (string, error) {
	if client == nil {
		return "", errors.New("no configured Scion Hub client")
	}
	var caller struct {
		ID   string `json:"id"`
		Kind string `json:"principalKind"`
	}
	err := request(ctx, client, hub.Request{Method: http.MethodGet, Segments: []string{"auth", "me"}}, http.StatusOK, &caller)
	if err != nil {
		return "", fmt.Errorf("cannot confirm the authenticated Hub user: %w", err)
	}
	if !canonicalUUID.MatchString(caller.ID) || (caller.Kind != "user" && caller.Kind != "dev" && caller.Kind != "federated_user") {
		return "", errors.New("this operation requires an authenticated Hub user")
	}
	if (prior != "" && caller.ID != prior) || (target.scope == userScope && caller.ID != target.scopeID) {
		return "", errors.New("the authenticated Hub user does not match the registration binding")
	}
	return caller.ID, nil
}

func readItem(ctx context.Context, client *hub.Client, target locator) (registration, error) {
	var item registration
	if err := request(ctx, client, hub.Request{Method: http.MethodGet, Segments: target.itemRoute()}, http.StatusOK, &item); err != nil {
		return registration{}, err
	}
	if err := target.checkIdentity(item); err != nil {
		return registration{}, err
	}
	if err := item.checkFields(); err != nil {
		return registration{}, err
	}
	return item, nil
}

// readCurrent permits absence only when the item returns a Hub not_found and
// the corresponding authorized, unfiltered collection also excludes the ID.
// The flat item endpoint masks user ownership failures and has no user list.
func readCurrent(ctx context.Context, client *hub.Client, target locator) (registration, bool, error) {
	item, err := readItem(ctx, client, target)
	var apiErr *hub.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound || apiErr.Code != "not_found" {
		return item, false, err
	}
	if target.scope == userScope {
		return item, false, fmt.Errorf("cannot confirm absence of a user registration: %w", err)
	}

	segments, query := target.collectionRoute()
	var list struct {
		Items      *[]registration `json:"items"`
		NextCursor string          `json:"nextCursor"`
		Truncated  bool            `json:"truncated"`
	}
	if err := request(ctx, client, hub.Request{Method: http.MethodGet, Segments: segments, Query: query}, http.StatusOK, &list); err != nil {
		return item, false, fmt.Errorf("cannot confirm absence with the scoped collection: %w", err)
	}
	if list.Items == nil || list.NextCursor != "" || list.Truncated {
		return item, false, errors.New("the scoped collection did not return a complete list")
	}
	expected := target
	expected.id = ""
	for _, row := range *list.Items {
		if err := expected.checkIdentity(row); err != nil {
			return item, false, fmt.Errorf("cannot confirm absence with the scoped collection: %w", err)
		}
		if row.ID == target.id {
			return item, false, errors.New("the item was not found but the scoped collection still contains the registration")
		}
	}
	return item, true, nil
}

func request(ctx context.Context, client *hub.Client, req hub.Request, want int, result any) error {
	resp, err := client.Do(ctx, req, result)
	if err != nil {
		return err
	}
	if resp.StatusCode != want {
		if resp.RequestID != "" {
			return fmt.Errorf("expected Hub HTTP %d, received HTTP %d; request ID %s", want, resp.StatusCode, resp.RequestID)
		}
		return fmt.Errorf("expected Hub HTTP %d, received HTTP %d", want, resp.StatusCode)
	}
	return nil
}

type selector struct {
	ID      types.String `tfsdk:"id"`
	Scope   types.String `tfsdk:"scope"`
	ScopeID types.String `tfsdk:"scope_id"`
}

func (s selector) locator() (locator, error) {
	return newLocator(s.Scope.ValueString(), s.ScopeID.ValueString(), s.ID.ValueString())
}

const scopeIDDescription = "Scion project or user UUID. Omit for hub scope."

func validateScope(s selector, diagnostics *diag.Diagnostics) {
	if s.Scope.IsNull() || s.Scope.IsUnknown() || s.ScopeID.IsUnknown() {
		return
	}
	if s.Scope.ValueString() == hubScope && !s.ScopeID.IsNull() {
		diagnostics.AddAttributeError(path.Root("scope_id"), "Unexpected scope ID", scopeIDDescription)
		return
	}
	if _, err := newScope(s.Scope.ValueString(), s.ScopeID.ValueString()); err != nil {
		diagnostics.AddError("Invalid registration scope", err.Error())
	}
}

func validateSelector(s selector, diagnostics *diag.Diagnostics) {
	validateScope(s, diagnostics)
	if !s.ID.IsNull() && !s.ID.IsUnknown() && !canonicalUUID.MatchString(s.ID.ValueString()) {
		diagnostics.AddAttributeError(path.Root("id"), "Invalid registration ID", "The registration ID must be a canonical lowercase UUID.")
	}
}

func configure(data any, client **hub.Client, diagnostics *diag.Diagnostics) {
	if data == nil {
		return
	}
	configured, ok := data.(*hub.Client)
	if !ok || configured == nil {
		diagnostics.AddError("Unexpected Scion client", "The provider did not supply a configured Hub client.")
		return
	}
	*client = configured
}
