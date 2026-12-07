package quota

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const quotaScopeAttribute = "scope_fingerprint"

// The pinned Hub exposes liveness publicly and admits self-profile reads
// without a permission selector, including for quota-only user access tokens.
func hubUserScope(ctx context.Context, client *hub.Client, expected string, allowDev bool) (string, error) {
	if client == nil {
		return "", errors.New("configure the Scion provider before accessing the Hub")
	}
	ns, err := client.ScopeFingerprint(ctx)
	if err != nil {
		return "", fmt.Errorf("cannot verify the Hub: %w", err)
	}
	var user struct {
		ID        string `json:"id"`
		Principal string `json:"principalKind"`
		Kind      string `json:"credentialKind"`
		Scope     string `json:"credentialScope"`
	}
	err = send(ctx, client, hub.Request{Method: http.MethodGet, Segments: []string{"auth", "me"}}, http.StatusOK, &user)
	if err != nil {
		return "", fmt.Errorf("cannot verify the Hub user: %w", err)
	}
	hubUser := user.Principal == "user" && (user.Kind == "uat" || user.Kind == "interactive")
	devUser := allowDev && user.Principal == "dev" && user.Kind == "dev"
	if !validID(user.ID) || user.Scope != "hub" || !(hubUser || devUser) {
		return "", errors.New("the Hub did not confirm a Hub-scoped user credential")
	}
	principal := user.ID
	if devUser {
		principal = "dev:" + principal
	}
	sum := sha256.Sum256([]byte(ns + "/" + principal))
	scope := hex.EncodeToString(sum[:])
	if expected != "" && expected != scope {
		return "", errors.New("the Hub HTTPS namespace, reported Hub ID, or Hub user differs from the recorded scope")
	}
	return scope, nil
}

func quotaScopeSchema() schema.StringAttribute {
	return schema.StringAttribute{
		Computed:    true,
		Description: "Binds this resource to the Hub HTTPS namespace, reported Hub ID, and managing identity. Re-import existing unbound state from the verified original Hub.",
	}
}

func checkQuotaScope(ctx context.Context, client *hub.Client, scope types.String) error {
	if scope.ValueString() == "" {
		return errors.New("state or plan has no verified Hub and identity binding; verify and re-import existing resources, or create a new plan for new resources")
	}
	_, err := hubUserScope(ctx, client, scope.ValueString(), true)
	return err
}

func planQuotaScope(ctx context.Context, client *hub.Client, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	scopePath := path.Root(quotaScopeAttribute)
	var scope types.String
	var err error
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, scopePath, &scope)...)
		if resp.Diagnostics.HasError() {
			return
		}
		err = checkQuotaScope(ctx, client, scope)
	} else if !req.Plan.Raw.IsNull() {
		// Terraform compares this known value with the saved plan when it
		// plans the create again at apply, even when it sends no prior state.
		resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, scopePath, &scope)...)
		if resp.Diagnostics.HasError() {
			return
		}
		var verified string
		verified, err = hubUserScope(ctx, client, scope.ValueString(), true)
		scope = types.StringValue(verified)
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify planned quota scope", err.Error())
		return
	}
	if !req.Plan.Raw.IsNull() {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, scopePath, scope)...)
	}
}
