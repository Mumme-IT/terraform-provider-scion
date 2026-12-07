package experiments

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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

func (b overrideBinding) validate() error {
	if b.HubFingerprint.ValueString() == "" || b.PrincipalFingerprint.ValueString() == "" {
		return errors.New("the state has no verified Hub and principal binding; verify the original Hub, principal, and override before removing the state entry and re-importing hub/name")
	}
	return nil
}

func endpointFingerprint(client *hub.Client) types.String {
	return types.StringValue(client.EndpointFingerprint())
}

func verifyEndpoint(client *hub.Client, expected types.String, source string) error {
	if client == nil {
		return errors.New("configure the Scion provider before verifying the experiment override scope")
	}
	if !expected.Equal(endpointFingerprint(client)) {
		return fmt.Errorf("the configured Hub endpoint differs from the one recorded in %s", source)
	}
	return nil
}

func resolveBinding(ctx context.Context, client *hub.Client, prior *overrideBinding) (overrideBinding, error) {
	if prior != nil {
		if err := prior.validate(); err != nil {
			return overrideBinding{}, err
		}
		if err := verifyEndpoint(client, prior.HubFingerprint, "state"); err != nil {
			return overrideBinding{}, err
		}
	} else if client == nil {
		return overrideBinding{}, errors.New("configure the Scion provider before verifying the experiment override scope")
	}
	current := overrideBinding{HubFingerprint: endpointFingerprint(client)}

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
