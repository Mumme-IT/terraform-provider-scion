package experiments

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type overrideBinding struct {
	HubFingerprint       types.String `tfsdk:"hub_fingerprint"`
	PrincipalFingerprint types.String `tfsdk:"principal_fingerprint"`
}

var principalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func resolveBinding(ctx context.Context, client *hub.Client, prior *overrideBinding) (overrideBinding, error) {
	if prior != nil && (prior.HubFingerprint.ValueString() == "" || prior.PrincipalFingerprint.ValueString() == "") {
		return overrideBinding{}, errors.New("the state has no verified Hub and principal binding; verify the original Hub, principal, and override before removing the state entry and re-importing hub/name")
	}
	if client == nil {
		return overrideBinding{}, errors.New("configure the Scion provider before verifying the experiment override scope")
	}
	current := overrideBinding{HubFingerprint: types.StringValue(client.EndpointFingerprint())}
	if prior != nil && !prior.HubFingerprint.Equal(current.HubFingerprint) {
		return overrideBinding{}, errors.New("the configured Hub endpoint differs from the one recorded in state")
	}

	var caller struct {
		ID         string `json:"id"`
		Principal  string `json:"principalKind"`
		Credential string `json:"credentialKind"`
		Scope      string `json:"credentialScope"`
	}
	requestID, err := experimentRequest(ctx, client, hub.Request{
		Method:   http.MethodGet,
		Segments: []string{"auth", "me"},
	}, &caller)
	if err != nil {
		return overrideBinding{}, err
	}
	user := caller.Principal == "user" && (caller.Credential == "interactive" || caller.Credential == "uat")
	dev := caller.Principal == "dev" && caller.Credential == "dev"
	if !(user || dev) || caller.Scope != "hub" || !principalUUID.MatchString(caller.ID) ||
		caller.ID == "00000000-0000-0000-0000-000000000000" {
		return overrideBinding{}, withRequestID(errors.New("the Hub did not identify a Hub-scoped user or development principal via /auth/me"), requestID)
	}

	// Bind the principal, not the credential. The Hub still authorizes each object request.
	digest := sha256.Sum256([]byte(caller.Principal + "\n" + caller.ID))
	current.PrincipalFingerprint = types.StringValue(hex.EncodeToString(digest[:]))
	if prior != nil && !prior.PrincipalFingerprint.Equal(current.PrincipalFingerprint) {
		return overrideBinding{}, errors.New("the authenticated Hub principal differs from the one recorded in state")
	}
	return current, nil
}
