package broker

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	hubFingerprintAttr       = "hub_fingerprint"
	principalFingerprintAttr = "principal_fingerprint"
)

type projectProviderScope struct {
	HubFingerprint       types.String `tfsdk:"hub_fingerprint"`
	PrincipalFingerprint types.String `tfsdk:"principal_fingerprint"`
}

func (r *projectProviderResource) confirmEndpoint(expected types.String) (types.String, error) {
	if r.client == nil {
		return types.StringNull(), errors.New("configure the Scion provider before verifying the project provider scope")
	}
	actual := types.StringValue(r.client.EndpointFingerprint())
	if expected.ValueString() != "" && !actual.Equal(expected) {
		return types.StringNull(), errors.New("the configured Hub API base differs from the one recorded for the project provider")
	}
	return actual, nil
}

func (r *projectProviderResource) confirmScope(ctx context.Context, expected projectProviderScope) (projectProviderScope, error) {
	endpoint, err := r.confirmEndpoint(expected.HubFingerprint)
	if err != nil {
		return projectProviderScope{}, err
	}
	// The pinned Hub authorizes /auth/me for the caller's own profile without
	// a permission selector, including for a project-scoped user access token.
	var caller struct {
		resultFlags
		ID   string `json:"id"`
		Kind string `json:"principalKind"`
	}
	if err := request(ctx, r.client, hub.Request{
		Method: http.MethodGet, Segments: []string{"auth", "me"},
	}, http.StatusOK, &caller); err != nil {
		return projectProviderScope{}, fmt.Errorf("cannot verify the authenticated Hub principal via GET /auth/me: %w", err)
	}
	if caller.incomplete() || strings.TrimSpace(caller.ID) == "" ||
		!slices.Contains([]string{"user", "dev", "agent", "visitor"}, caller.Kind) {
		return projectProviderScope{}, errors.New("GET /auth/me did not confirm an identifiable Hub principal")
	}
	sum := sha256.Sum256([]byte(caller.Kind + "\x00" + caller.ID))
	principal := types.StringValue(fmt.Sprintf("%x", sum))
	if expected.PrincipalFingerprint.ValueString() != "" && !principal.Equal(expected.PrincipalFingerprint) {
		return projectProviderScope{}, errors.New("the authenticated Hub principal differs from the one recorded for the project provider")
	}
	return projectProviderScope{HubFingerprint: endpoint, PrincipalFingerprint: principal}, nil
}

func (r *projectProviderResource) verifyStateScope(ctx context.Context, scope projectProviderScope) error {
	if scope.HubFingerprint.ValueString() == "" || scope.PrincipalFingerprint.ValueString() == "" {
		return errors.New("state has no verified Hub and principal binding; verify the link on its original Hub and re-import it")
	}
	_, err := r.confirmScope(ctx, scope)
	return err
}

func plannedProjectProviderScope(ctx context.Context, plan tfsdk.Plan, diags *diag.Diagnostics) projectProviderScope {
	var scope projectProviderScope
	diags.Append(plan.GetAttribute(ctx, path.Root(hubFingerprintAttr), &scope.HubFingerprint)...)
	diags.Append(plan.GetAttribute(ctx, path.Root(principalFingerprintAttr), &scope.PrincipalFingerprint)...)
	return scope
}

func (r *projectProviderResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if !req.State.Raw.IsNull() {
		var state projectProviderState
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
		if resp.Diagnostics.HasError() {
			return
		}
		if err := r.verifyStateScope(ctx, state.projectProviderScope); err != nil {
			resp.Diagnostics.AddError("Cannot verify project provider scope before planning", err.Error())
			return
		}
	}
	if req.Plan.Raw.IsNull() {
		return
	}

	// Terraform expands a saved create plan without supplying the original
	// planned values. Set the endpoint locally so Terraform checks consistency
	// before Create can contact a different Hub. Confirm the principal in Create.
	endpoint, err := r.confirmEndpoint(types.StringNull())
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify project provider scope before planning", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root(hubFingerprintAttr), endpoint)...)
}
