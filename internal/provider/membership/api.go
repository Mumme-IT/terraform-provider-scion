// Package membership manages built-in project memberships and direct visitor
// grants in Scion v0.4.0-preview.6 (8333e761).
package membership

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

const (
	ownerRole  = "project-owner"
	adminRole  = "project-admin"
	memberRole = "project-member"
	viewerRole = "project-viewer"
)

func builtinRole(role string) bool {
	return role == ownerRole || managedRole(role)
}

func managedRole(role string) bool {
	return role == adminRole || role == memberRole || role == viewerRole
}

func principalTypeValid(kind string) bool {
	return kind == "user" || kind == "group" || kind == "agent"
}

func projectPath(projectID, collection string, tail ...string) []string {
	return append([]string{"projects", projectID, collection}, tail...)
}

func parseImportID(id string) (string, string, bool) {
	projectID, itemID, ok := strings.Cut(id, "/")
	return projectID, itemID, ok && canonicalUUID.MatchString(projectID) && canonicalUUID.MatchString(itemID)
}

func request(ctx context.Context, client *hub.Client, req hub.Request, want int, out any) (hub.Response, error) {
	if client == nil {
		return hub.Response{}, errors.New("configure the Scion provider before accessing membership")
	}
	resp, err := client.Do(ctx, req, out)
	if err != nil {
		var apiErr *hub.APIError
		if !errors.As(err, &apiErr) && resp.StatusCode != 0 {
			err = responseError(resp, err.Error())
		}
		return resp, err
	}
	if resp.StatusCode != want {
		return resp, responseError(resp, fmt.Sprintf("expected HTTP %d", want))
	}
	return resp, nil
}

func responseError(resp hub.Response, msg string) error {
	if resp.RequestID != "" {
		return fmt.Errorf("Hub response HTTP %d (request ID %s): %s", resp.StatusCode, resp.RequestID, msg)
	}
	return fmt.Errorf("Hub response HTTP %d: %s", resp.StatusCode, msg)
}

type resultFlags struct {
	Error      json.RawMessage `json:"error"`
	Errors     json.RawMessage `json:"errors"`
	Warnings   json.RawMessage `json:"warnings"`
	Partial    bool            `json:"partial"`
	Truncated  bool            `json:"truncated"`
	NextCursor string          `json:"nextCursor"`
}

func (r resultFlags) incomplete() bool {
	return r.Partial || r.Truncated || r.NextCursor != "" ||
		(len(r.Error) != 0 && string(r.Error) != "null") ||
		hasMessages(r.Errors) || hasMessages(r.Warnings)
}

func hasMessages(raw json.RawMessage) bool {
	return len(raw) != 0 && string(raw) != "null" && string(raw) != "[]"
}

type identity struct {
	ID            string `json:"id"`
	PrincipalKind string `json:"principalKind"`
}

func caller(ctx context.Context, client *hub.Client) (identity, error) {
	var me identity
	resp, err := request(ctx, client, hub.Request{Method: http.MethodGet, Segments: []string{"auth", "me"}}, http.StatusOK, &me)
	if err == nil && (!canonicalUUID.MatchString(me.ID) || me.PrincipalKind == "") {
		err = responseError(resp, "the current Hub identity was not confirmed")
	}
	return me, err
}

type roleBinding struct {
	ID               string     `json:"id"`
	RoleDefinitionID string     `json:"roleDefinitionId"`
	PrincipalType    string     `json:"principalType"`
	PrincipalID      string     `json:"principalId"`
	ScopeType        string     `json:"scopeType"`
	ScopeID          string     `json:"scopeId"`
	NotBefore        *time.Time `json:"notBefore"`
	ExpiresAt        *time.Time `json:"expiresAt"`
	SourceRuleID     string     `json:"sourceRuleId,omitempty"`
}

func (b roleBinding) valid(projectID string) bool {
	return canonicalUUID.MatchString(b.ID) && canonicalUUID.MatchString(b.RoleDefinitionID) &&
		b.ScopeType == "project" && b.ScopeID == projectID && principalTypeValid(b.PrincipalType) &&
		canonicalUUID.MatchString(b.PrincipalID) && b.SourceRuleID == "" && orderedWindow(b.NotBefore, b.ExpiresAt)
}

func (b roleBinding) active(now time.Time) bool {
	return (b.NotBefore == nil || !b.NotBefore.After(now)) && (b.ExpiresAt == nil || b.ExpiresAt.After(now))
}

type member struct {
	roleBinding
	RoleName string `json:"roleName"`
	RoleKind string `json:"roleKind"`
	Source   string `json:"source"`
}

func (m member) valid(projectID string) bool {
	return m.roleBinding.valid(projectID) && m.Source == "direct" && m.RoleName != "" &&
		(m.RoleKind == "custom" || m.RoleKind == "builtin" && builtinRole(m.RoleName)) &&
		(m.RoleKind != "builtin" || m.RoleName != ownerRole || m.PrincipalType == "user")
}

func (m member) managed() bool {
	return m.RoleKind == "builtin" && managedRole(m.RoleName)
}

func (m member) samePrincipal(kind, id string) bool {
	return m.PrincipalType == kind && m.PrincipalID == id
}

func listMembers(ctx context.Context, client *hub.Client, projectID string) ([]member, error) {
	// The pinned handler accepts any positive limit; its default is 100.
	// Ask for one snapshot. The flat list does not order results or provide
	// a revision, so paging cannot prove absence under concurrent edits.
	// The shared client rejects lists exceeding its response size limit.
	var list struct {
		resultFlags
		Items []member `json:"items"`
		Total *int     `json:"totalCount"`
	}
	resp, err := request(ctx, client, hub.Request{
		Method:   http.MethodGet,
		Segments: projectPath(projectID, "members"),
		Query:    url.Values{"limit": {"2147483647"}},
	}, http.StatusOK, &list)
	if err != nil {
		return nil, err
	}
	if list.incomplete() || list.Items == nil || list.Total == nil || *list.Total != len(list.Items) {
		return nil, responseError(resp, "the Hub did not return a complete project member snapshot")
	}
	seen := make(map[string]bool, len(list.Items))
	builtins := make(map[[2]string]bool)
	for _, row := range list.Items {
		key := [2]string{row.PrincipalType, row.PrincipalID}
		if !row.valid(projectID) || seen[row.ID] || row.RoleKind == "builtin" && builtins[key] {
			return nil, responseError(resp, "the member list contains an invalid, out-of-scope, or duplicate binding")
		}
		seen[row.ID] = true
		if row.RoleKind == "builtin" {
			builtins[key] = true
		}
	}
	slices.SortFunc(list.Items, func(a, b member) int { return strings.Compare(a.ID, b.ID) })
	return list.Items, nil
}

func builtinFor(rows []member, kind, id string) *member {
	for _, m := range rows {
		if m.RoleKind == "builtin" && m.samePrincipal(kind, id) {
			return &m
		}
	}
	return nil
}

func memberByID(rows []member, id string) *member {
	for _, m := range rows {
		if m.ID == id {
			return &m
		}
	}
	return nil
}

func lookupRole(ctx context.Context, client *hub.Client, projectID, name string) (string, error) {
	// The UUIDs of seeded roles are generated per Hub. Resolve names in the
	// project catalogue without requiring hub-level role.read.
	var list struct {
		resultFlags
		Items []struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			RoleKind string `json:"roleKind"`
		} `json:"items"`
	}
	resp, err := request(ctx, client, hub.Request{Method: http.MethodGet, Segments: projectPath(projectID, "members", "assignable-roles")}, http.StatusOK, &list)
	if err != nil {
		return "", err
	}
	if list.incomplete() || list.Items == nil {
		return "", responseError(resp, "the project role catalogue is incomplete")
	}
	var id string
	for _, row := range list.Items {
		if row.Name != name || row.RoleKind != "builtin" {
			continue
		}
		if id != "" || !canonicalUUID.MatchString(row.ID) {
			return "", responseError(resp, "the built-in role definition is ambiguous")
		}
		id = row.ID
	}
	if id == "" {
		return "", responseError(resp, "the requested built-in role definition is missing")
	}
	return id, nil
}

type visitor struct {
	ID             string     `json:"id"`
	BindingID      string     `json:"bindingId"`
	Principal      string     `json:"principal"`
	Issuer         string     `json:"issuer"`
	Email          string     `json:"email"`
	Subject        string     `json:"subject"`
	Status         string     `json:"status"`
	IssuerAccepted *bool      `json:"issuerAccepted"`
	WorkloadClass  string     `json:"workloadClass"`
	Source         string     `json:"source"`
	SourceRuleID   string     `json:"sourceRuleId"`
	NotBefore      *time.Time `json:"notBefore"`
	ExpiresAt      *time.Time `json:"expiresAt"`
}

func (v visitor) valid() bool {
	if !canonicalUUID.MatchString(v.ID) || !canonicalUUID.MatchString(v.BindingID) ||
		!validIssuer(v.Issuer) || v.IssuerAccepted == nil || v.Status == "" || !orderedWindow(v.NotBefore, v.ExpiresAt) {
		return false
	}
	switch v.Principal {
	case "person":
		return validEmail(v.Email) && v.Subject == "" &&
			(v.Source == "email" && v.SourceRuleID == "" || v.Source == "rule" && canonicalUUID.MatchString(v.SourceRuleID))
	case "workload":
		// The list can show a workload without a resolvable subject. Such
		// a row is observable, but cannot be imported as a direct grant.
		return v.Email == "" && v.Source == "subject" && v.SourceRuleID == ""
	}
	return false
}

func (v visitor) managed() bool {
	return v.Source == "email" || v.Source == "subject" && validSubject(v.Subject)
}

func listVisitors(ctx context.Context, client *hub.Client, projectID string) ([]visitor, error) {
	var list struct {
		resultFlags
		Visitors []visitor `json:"visitors"`
	}
	resp, err := request(ctx, client, hub.Request{Method: http.MethodGet, Segments: projectPath(projectID, "visitors")}, http.StatusOK, &list)
	if err != nil {
		return nil, fmt.Errorf("%w; project visitors require federation.project_visitors, project.manage_visitors, and a session or dev credential", err)
	}
	if list.incomplete() || list.Visitors == nil {
		return nil, responseError(resp, "the Hub did not return a complete project visitor list")
	}
	ids, bindings := make(map[string]bool), make(map[string]bool)
	addresses := make(map[[3]string]bool)
	for _, row := range list.Visitors {
		address := [3]string{row.Issuer, row.Email, row.Subject}
		hasAddress := row.Email != "" || row.Subject != ""
		if !row.valid() || ids[row.ID] || bindings[row.BindingID] || hasAddress && addresses[address] {
			return nil, responseError(resp, "the visitor list contains an invalid or duplicate grant")
		}
		ids[row.ID], bindings[row.BindingID] = true, true
		if hasAddress {
			addresses[address] = true
		}
	}
	slices.SortFunc(list.Visitors, func(a, b visitor) int { return strings.Compare(a.ID, b.ID) })
	return list.Visitors, nil
}

func visitorByID(rows []visitor, id string) *visitor {
	for _, v := range rows {
		if v.ID == id {
			return &v
		}
	}
	return nil
}

func validIssuer(value string) bool {
	return value != "" && value == strings.TrimRight(strings.TrimSpace(value), "/")
}

func validEmail(value string) bool {
	local, domain, ok := strings.Cut(value, "@")
	return ok && local != "" && domain != "" && !strings.Contains(domain, "@") &&
		!strings.HasSuffix(domain, ".") && value == strings.ToLower(strings.TrimSpace(value)) &&
		!(strings.HasPrefix(local, "fed+") && strings.HasSuffix(domain, ".invalid"))
}

func validSubject(value string) bool {
	return value != "" && value == strings.TrimSpace(value)
}

func orderedWindow(start, end *time.Time) bool {
	return start == nil || end == nil || end.After(*start)
}

func equalWindow(aStart, aEnd, bStart, bEnd *time.Time) bool {
	return equalTime(aStart, bStart) && equalTime(aEnd, bEnd)
}

func equalTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}
