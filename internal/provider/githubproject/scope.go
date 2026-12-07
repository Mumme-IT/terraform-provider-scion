package githubproject

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
)

const scopeKey = "github_project_scope_v1"

type principal struct {
	ID   string `json:"id"`
	Kind string `json:"principalKind"`
}

func (p principal) valid() bool {
	switch p.Kind {
	case "user", "dev", "agent", "visitor":
		return projectUUID.MatchString(p.ID)
	default:
		return false
	}
}

type hubCaller struct {
	principal
	CredentialKind  string `json:"credentialKind"`
	CredentialScope string `json:"credentialScope"`
}

type stateScope struct {
	Endpoint  string    `json:"endpoint"`
	Principal principal `json:"principal"`
}

type scopeReader interface {
	GetKey(context.Context, string) ([]byte, diag.Diagnostics)
}

type scopeWriter interface {
	SetKey(context.Context, string, []byte) diag.Diagnostics
}

func (c projectClient) identifyCaller(ctx context.Context, diagnostics *diag.Diagnostics) (hubCaller, bool) {
	// On supported Hubs the self-profile route requires authentication, but
	// no extra permissions, including for project-scoped User Access Tokens.
	var caller hubCaller
	if err := c.callHub(ctx, hub.Request{Method: http.MethodGet, Segments: []string{"auth", "me"}}, &caller, http.StatusOK); err != nil {
		diagnostics.AddError("Cannot verify project GitHub principal", err.Error())
		return hubCaller{}, false
	}
	if !caller.valid() {
		diagnostics.AddError("Cannot verify project GitHub principal", "The Hub did not return a recognized principal type and canonical principal UUID.")
		return hubCaller{}, false
	}
	return caller, true
}

// Only Create and explicit Import may establish a scope. Save it before any
// write so a confirmed partial Create result is bound too.
func (c projectClient) initializeScope(ctx context.Context, private scopeWriter, diagnostics *diag.Diagnostics) (hubCaller, bool) {
	caller, ok := c.identifyCaller(ctx, diagnostics)
	if !ok {
		return hubCaller{}, false
	}
	scope := stateScope{Endpoint: c.client.EndpointFingerprint(), Principal: caller.principal}
	raw, err := json.Marshal(scope)
	if err != nil {
		diagnostics.AddError("Cannot save project GitHub scope", "The provider could not encode the verified Hub and principal.")
		return hubCaller{}, false
	}
	diagnostics.Append(private.SetKey(ctx, scopeKey, raw)...)
	return caller, !diagnostics.HasError()
}

func (c projectClient) verifyScope(ctx context.Context, private scopeReader, diagnostics *diag.Diagnostics) (hubCaller, bool) {
	raw, diags := private.GetKey(ctx, scopeKey)
	diagnostics.Append(diags...)
	if diagnostics.HasError() {
		return hubCaller{}, false
	}
	var scope stateScope
	if len(raw) == 0 || json.Unmarshal(raw, &scope) != nil || scope.Endpoint == "" || !scope.Principal.valid() {
		diagnostics.AddError("Unverified project GitHub state scope",
			"Verify the original Hub, principal and project independently. Back up the state, remove this resource address from state without destroying the remote setting, then re-import it using the project UUID.")
		return hubCaller{}, false
	}
	if c.client == nil || c.client.EndpointFingerprint() != scope.Endpoint {
		diagnostics.AddError("Project GitHub Hub endpoint changed", "Use the same Hub API endpoint recorded in this resource's state.")
		return hubCaller{}, false
	}
	caller, ok := c.identifyCaller(ctx, diagnostics)
	if !ok {
		return hubCaller{}, false
	}
	if caller.principal != scope.Principal {
		diagnostics.AddError("Project GitHub principal changed", "Use a credential for the same principal recorded in this resource's state.")
		return hubCaller{}, false
	}
	return caller, true
}
