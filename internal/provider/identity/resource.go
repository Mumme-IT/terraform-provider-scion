package identity

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
)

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
	if me.CredentialScope != "hub" || !slices.Contains([]string{"interactive", "dev", "uat"}, me.CredentialKind) {
		return me, errors.New("this operation requires an authenticated user credential scoped to the Hub")
	}
	return me, nil
}

func (c connection) verifyActor(ctx context.Context, id string) error {
	if !validID(id) {
		return errors.New("the state has no verified managing user ID; re-import this resource")
	}
	_, err := c.hubUser(ctx, id)
	return err
}

func stableOutput(description string) schema.StringAttribute {
	return schema.StringAttribute{Computed: true, Description: description,
		PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}}
}

func refreshError(kind string, err error) string {
	return fmt.Sprintf("Cannot verify the %s or its authorization scope. Terraform state is retained: %s", kind, err)
}
