package identity

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
)

type scopeEligibility struct {
	Boundary          tokenBoundary `json:"boundary" tfsdk:"boundary"`
	Eligible          bool          `json:"eligible" tfsdk:"eligible"`
	Reason            string        `json:"reason" tfsdk:"reason"`
	Note              string        `json:"note" tfsdk:"note"`
	IneligibleMembers []string      `json:"ineligibleMembers" tfsdk:"ineligible_members"`
}

type authScope struct {
	ID                     string            `json:"id" tfsdk:"id"`
	Resource               string            `json:"resource" tfsdk:"resource"`
	Action                 string            `json:"action" tfsdk:"action"`
	Description            string            `json:"description" tfsdk:"description"`
	PermissionID           string            `json:"permissionId" tfsdk:"permission_id"`
	AllowedBoundaries      []string          `json:"allowedBoundaries" tfsdk:"allowed_boundaries"`
	EligibilityKind        string            `json:"eligibilityKind" tfsdk:"eligibility_kind"`
	Relationships          []string          `json:"relationships" tfsdk:"relationships"`
	RequiresExistingTarget bool              `json:"requiresExistingTarget" tfsdk:"requires_existing_target"`
	Eligibility            *scopeEligibility `json:"eligibility" tfsdk:"eligibility"`
}

type scopeAlias struct {
	ID          string            `json:"id" tfsdk:"id"`
	Description string            `json:"description" tfsdk:"description"`
	ExpandsTo   []string          `json:"expands_to" tfsdk:"expands_to"`
	Eligibility *scopeEligibility `json:"eligibility" tfsdk:"eligibility"`
}

type scopeCatalog struct {
	Scopes  []authScope  `json:"scopes" tfsdk:"scopes"`
	Aliases []scopeAlias `json:"aliases" tfsdk:"aliases"`
}

type authScopesModel struct {
	Boundary  *string      `tfsdk:"boundary"`
	ProjectID *string      `tfsdk:"project_id"`
	Scopes    []authScope  `tfsdk:"scopes"`
	Aliases   []scopeAlias `tfsdk:"aliases"`
}

func scopeEligibilityAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{Computed: true, Attributes: map[string]schema.Attribute{
		"boundary": boundaryAttribute(), "eligible": schema.BoolAttribute{Computed: true},
		"reason": stringOutput(), "note": stringOutput(), "ineligible_members": stringSetOutput(),
	}}
}

// NewAuthScopesDataSource returns the access token scope catalog lookup.
func NewAuthScopesDataSource() datasource.DataSource {
	return &lookup[authScopesModel]{
		name: "auth_scopes",
		definition: schema.Schema{
			Description: "Reads token selectors and aliases. An explicit boundary requests session-only eligibility information, not effective permissions.",
			Attributes: map[string]schema.Attribute{
				"boundary":   schema.StringAttribute{Optional: true, Description: "hub or project; omit for the catalog alone."},
				"project_id": optionalID(),
				"scopes": nestedList(map[string]schema.Attribute{
					"id": stringOutput(), "resource": stringOutput(), "action": stringOutput(),
					"description": stringOutput(), "permission_id": stringOutput(), "allowed_boundaries": stringSetOutput(),
					"eligibility_kind": stringOutput(), "relationships": stringSetOutput(),
					"requires_existing_target": schema.BoolAttribute{Computed: true},
					"eligibility":              scopeEligibilityAttribute(),
				}),
				"aliases": nestedList(map[string]schema.Attribute{
					"id": stringOutput(), "description": stringOutput(), "expands_to": stringSetOutput(),
					"eligibility": scopeEligibilityAttribute(),
				}),
			},
		},
		read: readAuthScopes,
	}
}

func readAuthScopes(ctx context.Context, c connection, model *authScopesModel) error {
	var boundary tokenBoundary
	if model.Boundary != nil {
		boundary.Kind = *model.Boundary
	}
	if model.ProjectID != nil {
		boundary.ProjectID = *model.ProjectID
		if model.Boundary == nil {
			boundary.Kind = "project"
		}
	}
	query := make(url.Values)
	if model.ProjectID != nil || model.Boundary != nil {
		if !validBoundary(boundary) {
			return errors.New("use boundary hub without project_id, or project with a canonical project_id")
		}
		me, err := c.identity(ctx)
		if err != nil {
			return err
		}
		dev := me.PrincipalKind == "dev" && me.CredentialKind == "dev" && me.CredentialScope == "hub"
		if !me.interactiveUser() && !dev {
			return errors.New("scope eligibility requires an existing Hub session credential or dev credential")
		}
		query.Set("boundary", boundary.Kind)
		if boundary.ProjectID != "" {
			query.Set("projectId", boundary.ProjectID)
		}
	}
	var response scopeCatalog
	if err := c.request(ctx, hub.Request{Method: http.MethodGet, Segments: []string{"auth", "scopes"}, Query: query}, http.StatusOK, &response); err != nil {
		return err
	}
	if response.Scopes == nil || response.Aliases == nil {
		return errors.New("the Hub returned an incomplete scope catalog")
	}
	seen := make(map[string]bool)
	check := func(id string, eligibility *scopeEligibility) error {
		if id == "" || seen[id] {
			return errors.New("the Hub returned a missing or duplicate scope selector")
		}
		seen[id] = true
		if boundary.Kind == "" && eligibility != nil || boundary.Kind != "" && (eligibility == nil || eligibility.Boundary != boundary) {
			return errors.New("the Hub returned eligibility for a different scope boundary")
		}
		return nil
	}
	for _, scope := range response.Scopes {
		if err := check(scope.ID, scope.Eligibility); err != nil {
			return err
		}
	}
	for _, alias := range response.Aliases {
		if err := check(alias.ID, alias.Eligibility); err != nil {
			return err
		}
	}
	model.Scopes, model.Aliases = response.Scopes, response.Aliases
	return nil
}
