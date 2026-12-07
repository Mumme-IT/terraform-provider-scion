package rbac

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

const (
	projectScope = "project"
	systemScope  = "system"
)

type roleDefinition struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Permissions []string `json:"permissions"`
}

func (d roleDefinition) validate() error {
	if d.Name == "" || d.Name != strings.TrimSpace(d.Name) {
		return errors.New("name darf nicht leer sein oder mit Leerraum beginnen oder enden")
	}
	for _, permission := range d.Permissions {
		if !permissionID.MatchString(permission) {
			return errors.New("permissions muss kanonische Permission-IDs enthalten")
		}
	}
	return nil
}

func (d roleDefinition) equal(other roleDefinition) bool {
	return d.Name == other.Name && d.Description == other.Description &&
		slices.Equal(d.Permissions, other.Permissions)
}

type remoteRole struct {
	ID                string          `json:"id"`
	Name              string          `json:"name"`
	Description       *string         `json:"description"`
	Permissions       json.RawMessage `json:"permissions"`
	Scope             string          `json:"scopeType"`
	System            *bool           `json:"system"`
	ConfersMembership *bool           `json:"confersMembership"`
	IssuanceID        *string         `json:"issuanceId"`
}

func (r remoteRole) definition() (roleDefinition, error) {
	if !validUUID(r.ID) || (r.Scope != projectScope && r.Scope != systemScope) || r.System == nil ||
		r.Description == nil || r.Permissions == nil {
		return roleDefinition{}, errors.New("der Hub lieferte eine unvollständige oder ungültige Rollendefinition")
	}
	// A stored role with no permissions may serialize as null. An omitted
	// field is never interpreted as an empty grant.
	var permissions []string
	if err := json.Unmarshal(r.Permissions, &permissions); err != nil {
		return roleDefinition{}, errors.New("der Hub lieferte ungültige permissions")
	}
	if permissions == nil {
		permissions = []string{}
	}
	slices.Sort(permissions)
	def := roleDefinition{r.Name, *r.Description, slices.Compact(permissions)}
	return def, def.validate()
}

func (r remoteRole) confersMembership() bool {
	return r.ConfersMembership == nil || *r.ConfersMembership
}

func (r remoteRole) managed(id string) (roleDefinition, error) {
	def, err := r.definition()
	if err != nil {
		return roleDefinition{}, err
	}
	if r.ID != id || r.Scope != projectScope || *r.System || !r.confersMembership() || r.IssuanceID != nil {
		return roleDefinition{}, errors.New("die Antwort bestätigt keine eigene benutzerdefinierte Projektrollendefinition mit dieser UUID")
	}
	return def, nil
}

func listRoles(ctx context.Context, client *hub.Client) ([]remoteRole, error) {
	var response catalogResponse[remoteRole]
	if err := request(ctx, client, hub.Request{
		Method: http.MethodGet, Segments: []string{"admin", "roles"},
	}, &response, http.StatusOK); err != nil {
		return nil, err
	}
	if !response.complete() {
		return nil, errors.New("der Hub lieferte keinen vollständigen Rollenkatalog")
	}
	seenIDs := make(map[string]bool, len(response.Items))
	seenNames := make(map[[2]string]bool, len(response.Items))
	for _, item := range response.Items {
		if _, err := item.definition(); err != nil {
			return nil, err
		}
		key := [2]string{item.Scope, item.Name}
		if seenIDs[item.ID] || seenNames[key] {
			return nil, errors.New("der Hub lieferte mehrdeutige Rollendefinitionen")
		}
		seenIDs[item.ID], seenNames[key] = true, true
	}
	return response.Items, nil
}

func getManagedRole(ctx context.Context, client *hub.Client, id string) (roleDefinition, error) {
	var item remoteRole
	if err := request(ctx, client, hub.Request{
		Method: http.MethodGet, Segments: []string{"admin", "roles", id},
	}, &item, http.StatusOK); err != nil {
		return roleDefinition{}, err
	}
	return item.managed(id)
}
