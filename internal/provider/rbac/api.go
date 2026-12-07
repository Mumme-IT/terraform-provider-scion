// Package rbac implements the pinned Scion Hub's role definitions and read-only authorization views.
package rbac

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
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

// The role and permission catalogs are unpaginated at the pin. The handlers
// return an array and a count; a continuation or partial result is not usable.
type catalogResponse[T any] struct {
	Items      []T             `json:"items"`
	TotalCount *int            `json:"totalCount"`
	NextCursor string          `json:"nextCursor"`
	Truncated  bool            `json:"truncated"`
	Error      json.RawMessage `json:"error"`
}

func (c catalogResponse[T]) complete() bool {
	return c.Items != nil && c.TotalCount != nil && len(c.Items) == *c.TotalCount &&
		c.NextCursor == "" && !c.Truncated && (c.Error == nil || string(c.Error) == "null")
}
