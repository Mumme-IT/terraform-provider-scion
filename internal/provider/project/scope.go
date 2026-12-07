package project

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type projectBinding struct {
	Endpoint  types.String `tfsdk:"hub_fingerprint"`
	Principal types.String `tfsdk:"principal_fingerprint"`
}

func (r *projectResource) bindProject(ctx context.Context, id string, prior *projectBinding, diagnostics *diag.Diagnostics) projectBinding {
	const summary = "Cannot verify Scion project scope"
	binding := projectBinding{Endpoint: types.StringValue(r.client.EndpointFingerprint())}
	if prior != nil {
		if prior.Endpoint.ValueString() == "" {
			diagnostics.AddError(summary, "State has no Hub API base binding. Verify the project's Hub and UUID independently, then re-import the project.")
			return binding
		}
		if !prior.Endpoint.Equal(binding.Endpoint) {
			diagnostics.AddError(summary, "The configured Hub API base differs from the one recorded in project state. Restore the original provider configuration.")
			return binding
		}
	}

	principal, err := r.projectPrincipal(ctx, id)
	if err != nil {
		diagnostics.AddError(summary, fmt.Sprintf("Read the Hub self profile: %s.", err))
		return binding
	}
	binding.Principal = optionalString(principal)
	if prior != nil && prior.Principal.ValueString() != "" {
		switch {
		case binding.Principal.IsNull():
			diagnostics.AddError(summary, "The provider could not confirm the Hub principal recorded in project state. Restore a credential that identifies the same principal.")
		case !prior.Principal.Equal(binding.Principal):
			diagnostics.AddError(summary, "The authenticated Hub principal differs from the one recorded in project state.")
		}
	}
	return binding
}

func (r *projectResource) projectPrincipal(ctx context.Context, id string) (string, error) {
	var profile struct {
		ID         string `json:"id"`
		Principal  string `json:"principalKind"`
		Credential string `json:"credentialKind"`
		Scope      string `json:"credentialScope"`
	}
	res, err := r.client.Do(ctx, hub.Request{Method: http.MethodGet, Segments: []string{"auth", "me"}}, &profile)
	if res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusNotFound {
		// If there is no recorded principal, the Hub still authorizes each
		// item request. Do not require an additional profile permission.
		return "", nil
	}
	if err == nil {
		err = expectStatus(res, http.StatusOK)
	}
	if err != nil {
		return "", err
	}
	projectScope := "project:" + id
	isUAT := profile.Principal == "user" && profile.Credential == "uat"
	if isUAT && strings.HasPrefix(profile.Scope, "project:") && profile.Scope != projectScope {
		return "", errors.New("the Hub user access token is scoped to a different project UUID")
	}
	hubUser := profile.Principal == "user" && profile.Credential == "interactive" && profile.Scope == "hub"
	tokenUser := isUAT && (profile.Scope == "hub" || profile.Scope == projectScope)
	devUser := profile.Principal == "dev" && profile.Credential == "dev" && profile.Scope == "hub"
	if !validID(profile.ID) || !(hubUser || tokenUser || devUser) {
		return "", nil
	}
	// Credential kind, token and permission ceiling can change without
	// changing the principal. Identity kind separates users from dev.
	return fmt.Sprintf("%x", sha256.Sum256([]byte(profile.Principal+":"+profile.ID))), nil
}
