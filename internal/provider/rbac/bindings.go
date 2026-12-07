package rbac

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

const bindingPageSize = 100

type bindingTarget struct {
	PrincipalType string `json:"principalType"`
	PrincipalID   string `json:"principalId"`
	Scope         string `json:"scopeType"`
	ScopeID       string `json:"scopeId"`
}

func (t bindingTarget) validScope() bool {
	return t.Scope == systemScope && t.ScopeID == "" || t.Scope == projectScope && validUUID(t.ScopeID)
}

type bindingKey struct {
	bindingTarget
	RoleID string `json:"roleDefinitionId"`
}

type bindingWindow struct {
	NotBefore string `json:"notBefore,omitempty"`
	ExpiresAt string `json:"expiresAt,omitempty"`
}

type bindingGrant struct {
	bindingKey
	bindingWindow
}

type bindingRow struct {
	bindingGrant
	ID           string
	RoleName     string
	ManagedBy    string
	SourceRuleID string
	IssuanceID   string
}

type remoteBinding struct {
	ID            string          `json:"id"`
	RoleID        string          `json:"roleDefinitionId"`
	PrincipalType string          `json:"principalType"`
	PrincipalID   string          `json:"principalId"`
	Scope         string          `json:"scopeType"`
	ScopeID       *string         `json:"scopeId"`
	NotBefore     json.RawMessage `json:"notBefore"`
	ExpiresAt     json.RawMessage `json:"expiresAt"`
	RoleName      string          `json:"roleName"`
	Source        string          `json:"source"`
	ManagedBy     string          `json:"managedBy"`
	SourceRuleID  *string         `json:"sourceRuleId"`
	IssuanceID    *string         `json:"issuanceId"`
}

func (b remoteBinding) row() (bindingRow, error) {
	if !validUUID(b.ID) || !validUUID(b.RoleID) || !validUUID(b.PrincipalID) || b.ScopeID == nil ||
		!slices.Contains([]string{"user", "group", "agent"}, b.PrincipalType) || b.Source != "" {
		return bindingRow{}, errors.New("der Hub lieferte eine ungültige oder nicht direkte Bindung")
	}
	target := bindingTarget{b.PrincipalType, b.PrincipalID, b.Scope, *b.ScopeID}
	if !target.validScope() {
		return bindingRow{}, errors.New("die Bindung hat keinen eindeutigen Scope")
	}
	notBefore, err := bindingTime(b.NotBefore)
	if err != nil {
		return bindingRow{}, err
	}
	expires, err := bindingTime(b.ExpiresAt)
	if err != nil {
		return bindingRow{}, err
	}
	row := bindingRow{
		ID: b.ID, RoleName: b.RoleName, ManagedBy: b.ManagedBy,
		bindingGrant: bindingGrant{bindingKey{target, b.RoleID}, bindingWindow{notBefore, expires}},
	}
	if b.SourceRuleID != nil {
		if !validUUID(*b.SourceRuleID) {
			return bindingRow{}, errors.New("die Bindung hat eine ungültige Quellregel-ID")
		}
		row.SourceRuleID = *b.SourceRuleID
	}
	if b.IssuanceID != nil {
		if *b.IssuanceID == "" {
			return bindingRow{}, errors.New("die Bindung hat eine leere Issuance-ID")
		}
		row.IssuanceID = *b.IssuanceID
	}
	return row, nil
}

func bindingTime(raw json.RawMessage) (string, error) {
	var value *time.Time
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", errors.New("die Bindung enthält keine vollständige RFC3339-Gültigkeit")
	}
	if value == nil {
		return "", nil
	}
	return value.UTC().Format(time.RFC3339Nano), nil
}

func (b bindingRow) unowned() bool {
	return b.ManagedBy != "" || b.SourceRuleID != "" || b.IssuanceID != ""
}

type bindingCatalog map[string]bindingRow

func (c bindingCatalog) find(key bindingKey) (bindingRow, bool) {
	for _, row := range c {
		if row.bindingKey == key {
			return row, true
		}
	}
	return bindingRow{}, false
}

func bindingPages(ctx context.Context, client *hub.Client, size int) (bindingCatalog, error) {
	result := make(bindingCatalog)
	keys := make(map[bindingKey]struct{})
	total := -1
	for offset := 0; ; offset += size {
		var page catalogResponse[remoteBinding]
		if err := request(ctx, client, hub.Request{
			Method: http.MethodGet, Segments: []string{"admin", "role-bindings"},
			Query: url.Values{
				"limit": {strconv.Itoa(size)}, "offset": {strconv.Itoa(offset)},
				"sort_by": {"created"}, "sort_order": {"asc"},
			},
		}, &page, http.StatusOK); err != nil {
			return nil, err
		}
		if !page.validPage() || (total >= 0 && *page.TotalCount != total) ||
			offset > *page.TotalCount || len(page.Items) != min(size, *page.TotalCount-offset) {
			return nil, errors.New("der Hub lieferte eine unvollständige oder zwischen Seiten veränderte Bindungsliste")
		}
		total = *page.TotalCount
		for _, raw := range page.Items {
			row, err := raw.row()
			if err != nil {
				return nil, err
			}
			_, duplicateID := result[row.ID]
			_, duplicateKey := keys[row.bindingKey]
			if duplicateID || duplicateKey {
				return nil, errors.New("der Hub lieferte mehrdeutige Bindungs-IDs oder Bindungsschlüssel")
			}
			result[row.ID] = row
			keys[row.bindingKey] = struct{}{}
		}
		if len(result) == total {
			return result, nil
		}
	}
}

func confirmBindings(ctx context.Context, client *hub.Client, size int, prior bindingCatalog) error {
	result, err := bindingPages(ctx, client, size)
	if err == nil && !maps.Equal(prior, result) {
		err = errors.New("die autorisierte Bindungsliste hat sich während des Lesens geändert")
	}
	return err
}

// Page counts do not give an offset query a snapshot. Check a second full
// snapshot if multiple pages or the absence of an ID matter.
func listBindings(ctx context.Context, client *hub.Client, size int, absentID string) (bindingCatalog, error) {
	items, err := bindingPages(ctx, client, size)
	if err != nil {
		return nil, err
	}
	if _, found := items[absentID]; len(items) > size || (absentID != "" && !found) {
		if err := confirmBindings(ctx, client, size, items); err != nil {
			return nil, err
		}
	}
	return items, nil
}

type readableID struct {
	ID  string `json:"id"`
	Cap struct {
		Actions []string `json:"actions"`
	} `json:"_capabilities"`
}

func (t bindingTarget) verifyProject(ctx context.Context, client *hub.Client) error {
	if t.Scope != projectScope {
		return nil
	}
	// The project item GET can backfill collaboration groups. Use only a
	// positive, UUID-matched result from the authorized project list.
	for _, templates := range []string{"false", "true"} {
		found, err := t.projectVisible(ctx, client, templates)
		if err != nil || found {
			return err
		}
	}
	return errors.New("der Hub hat den Projekt-Scope nicht als lesbar bestätigt")
}

func (t bindingTarget) projectVisible(ctx context.Context, client *hub.Client, templates string) (bool, error) {
	query := url.Values{"isTemplate": {templates}, "limit": {"100"}}
	seenCursors := make(map[string]bool)
	for {
		var page struct {
			Projects   []readableID    `json:"projects"`
			NextCursor string          `json:"nextCursor"`
			Truncated  bool            `json:"truncated"`
			Error      json.RawMessage `json:"error"`
		}
		if err := request(ctx, client, hub.Request{
			Method: http.MethodGet, Segments: []string{"projects"}, Query: query,
		}, &page, http.StatusOK); err != nil {
			return false, err
		}
		if page.Projects == nil || page.Truncated || (page.Error != nil && string(page.Error) != "null") {
			return false, errors.New("der Hub lieferte keine auswertbare Projektliste")
		}
		for _, row := range page.Projects {
			if row.ID == t.ScopeID {
				if !slices.Contains(row.Cap.Actions, "read") {
					return false, errors.New("der Hub hat den Projekt-Scope nicht als lesbar bestätigt")
				}
				return true, nil
			}
		}
		if page.NextCursor == "" {
			return false, nil
		}
		if seenCursors[page.NextCursor] {
			return false, errors.New("der Hub wiederholte einen Projekt-Cursor")
		}
		seenCursors[page.NextCursor] = true
		query.Set("cursor", page.NextCursor)
	}
}

func (t bindingTarget) verifyPrincipal(ctx context.Context, client *hub.Client) error {
	// Match the I01 item checks. /principals itself is not proof of
	// per-item user visibility or group scope at this pin.
	p := struct {
		readableID
		Slug        string            `json:"slug"`
		GroupType   string            `json:"groupType"`
		ProjectID   *string           `json:"projectId"`
		Annotations map[string]string `json:"annotations"`
	}{}
	path := "users"
	if t.PrincipalType == "group" {
		path = "groups"
	}
	if err := request(ctx, client, hub.Request{
		Method: http.MethodGet, Segments: []string{path, t.PrincipalID},
	}, &p, http.StatusOK); err != nil {
		return err
	}
	if p.ID != t.PrincipalID || !slices.Contains(p.Cap.Actions, "read") {
		return errors.New("der Hub hat den angegebenen Principal nicht als lesbar bestätigt")
	}
	if t.PrincipalType == "group" {
		_, managed := p.Annotations["scion.io/project-members-group"]
		_, legacy := p.Annotations["scion.io/system-project-members-group"]
		if p.GroupType != "explicit" || p.Slug == "" || p.Slug == "hub-members" ||
			strings.HasPrefix(p.Slug, "project:") || managed || legacy {
			return errors.New("nur explizite, nicht vom Hub verwaltete Gruppen können gebunden werden")
		}
		if p.ProjectID != nil && (t.Scope != projectScope || *p.ProjectID != t.ScopeID) {
			return errors.New("die Gruppe gehört zu einem anderen Projekt-Scope")
		}
	}
	return nil
}

func (k bindingKey) verifyRole(ctx context.Context, client *hub.Client) error {
	var role remoteRole
	if err := request(ctx, client, hub.Request{
		Method: http.MethodGet, Segments: []string{"admin", "roles", k.RoleID},
	}, &role, http.StatusOK); err != nil {
		return err
	}
	if _, err := role.definition(); err != nil {
		return err
	}
	if role.ID != k.RoleID || role.Scope != k.Scope || !role.confersMembership() || role.IssuanceID != nil {
		return errors.New("der Hub hat keine passende und bindbare Rollendefinition bestätigt")
	}
	if k.Scope == projectScope && *role.System {
		return errors.New("eingebaute Projektrollen gehören zur Projekt-Governance; verwenden Sie keine zweite Bindungsressource")
	}
	if k.Scope == systemScope && (role.Name == "super-admin" || role.Name == "hub-viewer") {
		return errors.New("super-admin und hub-viewer unterliegen der Hub- und Benutzer-Governance")
	}
	return nil
}
