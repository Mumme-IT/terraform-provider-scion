package identity

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const endpointFingerprintAttribute = "endpoint_fingerprint"

type capabilities struct {
	Actions []string `json:"actions"`
}

func (c capabilities) can(action string) bool { return slices.Contains(c.Actions, action) }

type lifecycle struct{ connection }

func (r *lifecycle) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.configure(req.ProviderData, &resp.Diagnostics)
}

func (c connection) hubUser(ctx context.Context, expected string) (authIdentity, error) {
	me, err := c.userIdentity(ctx, expected, false)
	if err != nil {
		return me, err
	}
	if me.CredentialScope != "hub" || (me.CredentialKind != "interactive" && me.CredentialKind != "uat") {
		return me, errors.New("this operation requires an authenticated user credential scoped to the Hub")
	}
	return me, nil
}

func (c connection) endpointFingerprint() types.String {
	return types.StringValue(c.client.EndpointFingerprint())
}

func (c connection) verifyEndpoint(fingerprint types.String) error {
	if fingerprint.ValueString() == "" {
		return errors.New("the state has no verified Hub API base; re-import this resource at its verified endpoint")
	}
	if c.client == nil {
		return errors.New("configure the Scion provider before verifying the Hub API base")
	}
	if fingerprint != c.endpointFingerprint() {
		return errors.New("the configured endpoint has a different Hub API base than the recorded resource")
	}
	return nil
}

func (c connection) verifyActor(ctx context.Context, id, fingerprint types.String) error {
	if err := c.verifyEndpoint(fingerprint); err != nil {
		return err
	}
	if !validID(id.ValueString()) {
		return errors.New("the state has no verified managing user ID; re-import this resource")
	}
	_, err := c.hubUser(ctx, id.ValueString())
	return err
}

func (r *lifecycle) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	endpoint := path.Root(endpointFingerprintAttribute)
	if !req.State.Raw.IsNull() {
		var fingerprint types.String
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, endpoint, &fingerprint)...)
		if resp.Diagnostics.HasError() {
			return
		}
		if err := r.verifyEndpoint(fingerprint); err != nil {
			resp.Diagnostics.AddError("Cannot verify Scion resource endpoint", err.Error())
			return
		}
	}
	// Bind replacement plans too, including create-before-destroy with refresh disabled.
	if !req.Plan.Raw.IsNull() && r.client != nil {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, endpoint, r.endpointFingerprint())...)
	}
}

func (r *lifecycle) createActor(ctx context.Context, fingerprint types.String) (authIdentity, error) {
	if !fingerprint.IsNull() && !fingerprint.IsUnknown() {
		if err := r.verifyEndpoint(fingerprint); err != nil {
			return authIdentity{}, err
		}
	}
	return r.hubUser(ctx, "")
}

func endpointFingerprintOutput() schema.StringAttribute {
	return resourceOutput("Fingerprint of the normalized Hub API base, without credentials. A change to the server behind the same base is not detected.")
}

func resourceOutput(description string) schema.StringAttribute {
	return schema.StringAttribute{Computed: true, Description: description}
}

func refreshError(kind string, err error) string {
	return fmt.Sprintf("Cannot verify the %s or its authorization scope. Terraform state is retained: %s", kind, err)
}
