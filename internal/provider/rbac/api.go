// Package rbac implements the pinned Scion Hub's RBAC routes.
package rbac

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	permissionID  = regexp.MustCompile(`^[a-z][a-zA-Z0-9_]*(\.[a-z][a-zA-Z0-9_]*)+$`)
)

func validUUID(id string) bool {
	return canonicalUUID.MatchString(id) && id != "00000000-0000-0000-0000-000000000000"
}

type clientConfig struct {
	client *hub.Client
}

type rbacOwner struct {
	Hub       types.String `tfsdk:"hub_fingerprint"`
	Principal types.String `tfsdk:"principal_fingerprint"`
}

func (c clientConfig) verifyOwner(ctx context.Context, prior *rbacOwner, sessionOnly bool) (rbacOwner, error) {
	if c.client == nil {
		return rbacOwner{}, errors.New("der Scion Hub ist nicht konfiguriert")
	}
	owner := rbacOwner{Hub: types.StringValue(c.client.EndpointFingerprint())}
	if prior != nil && !owner.Hub.Equal(prior.Hub) {
		return rbacOwner{}, errors.New("der konfigurierte Hub stimmt nicht mit dem Hub im State überein")
	}
	var caller struct {
		ID         string `json:"id"`
		Kind       string `json:"principalKind"`
		Credential string `json:"credentialKind"`
		Scope      string `json:"credentialScope"`
	}
	if err := request(ctx, c.client, hub.Request{
		Method: http.MethodGet, Segments: []string{"auth", "me"},
	}, &caller, http.StatusOK); err != nil {
		return rbacOwner{}, err
	}
	user := validUUID(caller.ID) && caller.Kind == "user" &&
		(caller.Credential == "interactive" || caller.Credential == "uat")
	if !user || caller.Scope != "hub" {
		return rbacOwner{}, errors.New("die Rollenverwaltung benötigt einen identifizierbaren Hub-Benutzer mit Hub-Credential")
	}
	if sessionOnly && caller.Credential != "interactive" {
		return rbacOwner{}, errors.New("Anlage und Rollenwechsel von Systembindungen benötigen eine interaktive Hub-Sitzung")
	}
	hash := sha256.Sum256([]byte(caller.Kind + ":" + caller.ID))
	owner.Principal = types.StringValue(fmt.Sprintf("%x", hash))
	if prior != nil && !owner.Principal.Equal(prior.Principal) {
		return rbacOwner{}, errors.New("der authentifizierte Principal stimmt nicht mit dem Principal im State überein")
	}
	return owner, nil
}

func (c *clientConfig) configure(data any, diagnostics *diag.Diagnostics) {
	if data == nil {
		return
	}
	client, ok := data.(*hub.Client)
	if !ok || client == nil {
		diagnostics.AddError("Scion-Konfiguration ungültig", "RBAC benötigt einen konfigurierten Hub-Client.")
		return
	}
	c.client = client
}

func request(ctx context.Context, client *hub.Client, req hub.Request, result any, expected int) error {
	if client == nil {
		return errors.New("der Scion Hub ist nicht konfiguriert")
	}
	response, err := client.Do(ctx, req, result)
	var apiError *hub.APIError
	if errors.As(err, &apiError) {
		return err
	}
	if err == nil && response.StatusCode != expected {
		err = fmt.Errorf("der Hub antwortete mit HTTP %d statt HTTP %d", response.StatusCode, expected)
	}
	if err != nil && response.RequestID != "" {
		err = fmt.Errorf("%w; Request-ID %s", err, response.RequestID)
	}
	return err
}

// Catalogs and offset lists return an array and a count at the pin.
type catalogResponse[T any] struct {
	Items      []T             `json:"items"`
	TotalCount *int            `json:"totalCount"`
	NextCursor string          `json:"nextCursor"`
	Truncated  bool            `json:"truncated"`
	Error      json.RawMessage `json:"error"`
}

func (c catalogResponse[T]) complete() bool {
	return c.validPage() && len(c.Items) == *c.TotalCount
}

func (c catalogResponse[T]) validPage() bool {
	return c.Items != nil && c.TotalCount != nil && *c.TotalCount >= 0 &&
		c.NextCursor == "" && !c.Truncated && (c.Error == nil || string(c.Error) == "null")
}
