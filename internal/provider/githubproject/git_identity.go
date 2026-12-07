package githubproject

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const identityRoute = "git-identity"

var identityModes = oneOf{"bot", "custom", "co-authored"}

// NewGitIdentityResource returns the project git attribution override.
func NewGitIdentityResource() resource.Resource {
	s := singletonSchema("Overrides how Git commits are attributed in a project. " +
		"Import a stored override with the project UUID. Destroy clears the override and restores the inherited bot mode. " +
		"The Hub does not offer an identity CAS; use one writer per project.")
	s.Attributes["mode"] = schema.StringAttribute{Required: true, Validators: []validator.String{identityModes}}
	s.Attributes["name"] = schema.StringAttribute{Optional: true, Validators: []validator.String{nonempty{}}, Description: "Required in custom mode."}
	s.Attributes["email"] = schema.StringAttribute{Optional: true, Validators: []validator.String{nonempty{}}, Description: "Required in custom mode."}
	return &overrideResource[gitIdentityState, gitIdentity]{
		suffix: "_project_git_identity", route: identityRoute, label: "Git identity", settingsSchema: s,
		read: readGitIdentity, fromState: gitIdentityFromState, validate: validateGitIdentity, confirmedState: gitIdentity.state,
	}
}

type gitIdentityState struct {
	singleton
	Mode  types.String `tfsdk:"mode"`
	Name  types.String `tfsdk:"name"`
	Email types.String `tfsdk:"email"`
}

type gitIdentity struct {
	Mode  string `json:"mode"`
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
}

func validateGitIdentity(identity gitIdentity) error {
	if !slices.Contains(identityModes, identity.Mode) {
		return errors.New("mode must be bot, custom or co-authored")
	}
	if identity.Mode == "custom" && (identity.Name == "" || identity.Email == "") {
		return errors.New("name and email are required in custom mode")
	}
	return nil
}

func gitIdentityFromState(s gitIdentityState) (string, gitIdentity) {
	return s.ProjectID.ValueString(), gitIdentity{Mode: s.Mode.ValueString(), Name: s.Name.ValueString(), Email: s.Email.ValueString()}
}

func (identity gitIdentity) state(project singleton) gitIdentityState {
	return gitIdentityState{
		singleton: project, Mode: types.StringValue(identity.Mode),
		Name: stringOrNull(identity.Name), Email: stringOrNull(identity.Email),
	}
}

func readGitIdentity(ctx context.Context, c projectClient, project string) (gitIdentityState, *gitIdentity, error) {
	var state gitIdentityState
	var current gitIdentity
	if err := c.call(ctx, project, identityRoute, http.MethodGet, nil, nil, &current, http.StatusOK); err != nil {
		return state, nil, err
	}
	// The settings endpoint returns bot mode both for an explicit override and
	// when there is no override. Only the project includes the stored pointer.
	var record struct {
		ID       string       `json:"id"`
		Identity *gitIdentity `json:"gitIdentity"`
	}
	if err := c.call(ctx, project, "", http.MethodGet, nil, nil, &record, http.StatusOK); err != nil {
		return state, nil, err
	}
	if record.ID != project || validateGitIdentity(current) != nil {
		return state, nil, errors.New("the Hub did not return a complete Git identity view for the requested project")
	}
	if record.Identity == nil && current == (gitIdentity{Mode: "bot"}) {
		return state, nil, nil
	}
	if record.Identity == nil || *record.Identity != current {
		return state, nil, errors.New("the Hub returned inconsistent project and settings identities; review the setting and retry")
	}
	return current.state(c.projectState(project)), &current, nil
}
