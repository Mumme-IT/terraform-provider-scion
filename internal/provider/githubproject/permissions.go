package githubproject

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const permissionsRoute = "github-permissions"

var permissionKeys = []string{"contents", "pull_requests", "issues", "metadata", "checks", "actions"}
var permissionLevels = oneOf{"read", "write"}

// NewPermissionsResource returns the project GitHub token permissions override.
func NewPermissionsResource() resource.Resource {
	s := singletonSchema("Overrides the permissions requested for GitHub App installation tokens. " +
		"Import a stored override with the project UUID. Destroy clears the override and restores inherited defaults. " +
		"The Hub does not offer a permission CAS; use one writer per project.")
	for _, k := range permissionKeys {
		s.Attributes[k] = schema.StringAttribute{Optional: true, Validators: []validator.String{permissionLevels}}
	}
	s.Attributes["app_grant_known"] = schema.BoolAttribute{Computed: true}
	s.Attributes["app_granted"] = schema.MapAttribute{Computed: true, ElementType: types.StringType, Description: "Permissions granted to the GitHub App; null if unavailable."}
	s.Attributes["effective"] = schema.MapAttribute{Computed: true, ElementType: types.StringType, Description: "Permissions reported effective by the Hub after evaluating the association and caps."}
	s.Attributes["capped"] = schema.SetAttribute{Computed: true, ElementType: types.StringType}
	s.Attributes["cap_reasons"] = schema.MapAttribute{Computed: true, ElementType: types.StringType}
	return &overrideResource[permissionsState, tokenPermissions]{
		suffix: "_project_github_permissions", route: permissionsRoute, label: "GitHub token permissions",
		settingsSchema: s, read: readPermissions, fromState: permissionsFromState, validate: validatePermissions,
		confirmedState: tokenPermissions.state,
	}
}

type tokenPermissions struct {
	Contents     string `json:"contents,omitempty"`
	PullRequests string `json:"pull_requests,omitempty"`
	Issues       string `json:"issues,omitempty"`
	Metadata     string `json:"metadata,omitempty"`
	Checks       string `json:"checks,omitempty"`
	Actions      string `json:"actions,omitempty"`
}

func (p tokenPermissions) requested() map[string]string {
	values := map[string]string{
		"contents": p.Contents, "pull_requests": p.PullRequests, "issues": p.Issues,
		"metadata": p.Metadata, "checks": p.Checks, "actions": p.Actions,
	}
	maps.DeleteFunc(values, func(_, v string) bool { return v == "" })
	return values
}

func validatePermissions(p tokenPermissions) error {
	if p == (tokenPermissions{}) {
		return errors.New("set at least one requested permission")
	}
	for _, v := range p.requested() {
		if !slices.Contains(permissionLevels, v) {
			return errors.New("each requested permission must be read or write")
		}
	}
	return nil
}

type permissionsState struct {
	singleton
	Contents      types.String `tfsdk:"contents"`
	PullRequests  types.String `tfsdk:"pull_requests"`
	Issues        types.String `tfsdk:"issues"`
	Metadata      types.String `tfsdk:"metadata"`
	Checks        types.String `tfsdk:"checks"`
	Actions       types.String `tfsdk:"actions"`
	AppGrantKnown types.Bool   `tfsdk:"app_grant_known"`
	AppGranted    types.Map    `tfsdk:"app_granted"`
	Effective     types.Map    `tfsdk:"effective"`
	Capped        types.Set    `tfsdk:"capped"`
	CapReasons    types.Map    `tfsdk:"cap_reasons"`
}

func permissionsFromState(s permissionsState) (string, tokenPermissions) {
	return s.ProjectID.ValueString(), tokenPermissions{
		Contents: s.Contents.ValueString(), PullRequests: s.PullRequests.ValueString(), Issues: s.Issues.ValueString(),
		Metadata: s.Metadata.ValueString(), Checks: s.Checks.ValueString(), Actions: s.Actions.ValueString(),
	}
}

func (p tokenPermissions) state(project singleton) permissionsState {
	return permissionsState{
		singleton: project,
		Contents:  stringOrNull(p.Contents), PullRequests: stringOrNull(p.PullRequests),
		Issues: stringOrNull(p.Issues), Metadata: stringOrNull(p.Metadata),
		Checks: stringOrNull(p.Checks), Actions: stringOrNull(p.Actions),
		AppGranted: types.MapNull(types.StringType), Effective: types.MapNull(types.StringType),
		Capped: types.SetNull(types.StringType), CapReasons: types.MapNull(types.StringType),
	}
}

func readPermissions(ctx context.Context, c projectClient, project string) (permissionsState, *tokenPermissions, error) {
	var state permissionsState
	var current *tokenPermissions
	if err := c.call(ctx, project, permissionsRoute, http.MethodGet, nil, nil, &current, http.StatusOK); err != nil {
		return state, nil, err
	}
	// Both GitHub read models can fall back to defaults for an unusable
	// stored override. Check the project record before treating it as absent.
	var record struct {
		ID          string            `json:"id"`
		Permissions *tokenPermissions `json:"githubPermissions"`
	}
	if err := c.call(ctx, project, "", http.MethodGet, nil, nil, &record, http.StatusOK); err != nil {
		return state, nil, err
	}
	if record.ID != project || current == nil {
		return state, nil, errors.New("the Hub did not return complete permissions for the requested project")
	}
	view, err := c.github(ctx, project)
	if err != nil {
		return state, nil, err
	}
	p := view.Permissions
	if p == nil || p.AppGrantKnown == nil || p.Requested == nil || p.Effective == nil ||
		p.Capped == nil || p.CapReasons == nil || *p.AppGrantKnown != (p.AppGranted != nil) {
		return state, nil, errors.New("the Hub did not return a complete project permissions view")
	}
	if record.Permissions == nil && p.Mode == "default" {
		return state, nil, nil
	}
	if record.Permissions == nil || *record.Permissions != *current || p.Mode != "custom" ||
		validatePermissions(*current) != nil || !maps.Equal(p.Requested, current.requested()) {
		return state, nil, errors.New("the Hub returned inconsistent stored and requested permissions; review the setting and retry")
	}
	state = current.state(c.projectState(project))
	state.AppGrantKnown = types.BoolPointerValue(p.AppGrantKnown)
	var grantDiags, effectiveDiags, cappedDiags, capReasonDiags diag.Diagnostics
	state.AppGranted, grantDiags = types.MapValueFrom(ctx, types.StringType, p.AppGranted)
	state.Effective, effectiveDiags = types.MapValueFrom(ctx, types.StringType, p.Effective)
	state.Capped, cappedDiags = types.SetValueFrom(ctx, types.StringType, p.Capped)
	state.CapReasons, capReasonDiags = types.MapValueFrom(ctx, types.StringType, p.CapReasons)
	if grantDiags.HasError() || effectiveDiags.HasError() || cappedDiags.HasError() || capReasonDiags.HasError() {
		return state, nil, errors.New("cannot convert project permissions observations to Terraform state")
	}
	return state, current, nil
}
