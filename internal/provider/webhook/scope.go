package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
)

const scopeKey = "webhook_endpoint_scope_v1"

type endpointScope struct {
	Namespace string `json:"namespace"`
	UserID    string `json:"user_id,omitempty"`
}

type scopeReader interface {
	GetKey(context.Context, string) ([]byte, diag.Diagnostics)
}

type scopeWriter interface {
	SetKey(context.Context, string, []byte) diag.Diagnostics
}

func currentScope(ctx context.Context, client *hub.Client, projectID string) endpointScope {
	scope := endpointScope{Namespace: client.EndpointFingerprint()}
	var actor struct {
		ID        string `json:"id"`
		Principal string `json:"principalKind"`
		Kind      string `json:"credentialKind"`
		Scope     string `json:"credentialScope"`
	}
	response, err := client.Do(ctx, hub.Request{Method: http.MethodGet, Segments: []string{"auth", "me"}}, &actor)
	if expectStatus(response, err, http.StatusOK) == nil && actor.Principal == "user" && canonicalUUID.MatchString(actor.ID) &&
		((actor.Kind == "interactive" && actor.Scope == "hub") ||
			(actor.Kind == "uat" && (actor.Scope == "hub" || actor.Scope == "project:"+projectID))) {
		scope.UserID = actor.ID
	}
	return scope
}

func checkScope(ctx context.Context, client *hub.Client, private scopeReader, projectID string, diagnostics *diag.Diagnostics) (endpointScope, bool) {
	raw, diags := private.GetKey(ctx, scopeKey)
	diagnostics.Append(diags...)
	var stored endpointScope
	if len(raw) != 0 && (json.Unmarshal(raw, &stored) != nil || stored.Namespace == "") {
		diagnostics.AddError("Unreadable webhook endpoint scope", "Restore the state or re-import the endpoint in its verified scope.")
	}
	if diagnostics.HasError() {
		return endpointScope{}, false
	}
	if stored.Namespace != "" && stored.Namespace != client.EndpointFingerprint() {
		diagnostics.AddError("Webhook endpoint Hub changed", "Use the same Hub API as the one recorded in webhook endpoint state.")
		return endpointScope{}, false
	}
	current := currentScope(ctx, client, projectID)
	if stored.UserID != "" && stored.UserID != current.UserID {
		diagnostics.AddError("Cannot verify webhook endpoint user", "The Hub did not confirm the same user recorded in webhook endpoint state.")
		return endpointScope{}, false
	}
	return current, stored.Namespace != "" && stored.UserID != ""
}

func saveScope(ctx context.Context, private scopeWriter, scope endpointScope, diagnostics *diag.Diagnostics) {
	raw, err := json.Marshal(scope)
	if err != nil {
		diagnostics.AddError("Cannot encode webhook endpoint scope", "The provider could not save the verified Hub scope.")
		return
	}
	diagnostics.Append(private.SetKey(ctx, scopeKey, raw)...)
}

// Only call confirmAbsence after an exact webhook item GET 404.
func confirmAbsence(ctx context.Context, client *hub.Client, projectID, id string, verified bool) error {
	if !verified {
		return errors.New("state has no verified Hub and user binding")
	}
	var project struct {
		ID string `json:"id"`
	}
	response, err := client.Do(ctx, hub.Request{Method: http.MethodGet, Segments: []string{"projects", projectID}}, &project)
	if err := expectStatus(response, err, http.StatusOK); err != nil {
		return fmt.Errorf("cannot verify the parent project: %w", err)
	}
	if project.ID != projectID {
		return errors.New("the Hub did not return the canonical parent project")
	}
	list, err := listEndpoints(ctx, client, projectID)
	if err != nil {
		return fmt.Errorf("cannot verify complete webhook endpoint visibility: %w", err)
	}
	if list.Scope != "" {
		return errors.New("the webhook endpoint list uses caller-only visibility")
	}
	for _, row := range list.Rows {
		if row.ID == id {
			return errors.New("the webhook endpoint is still present in the project list")
		}
	}
	return nil
}
