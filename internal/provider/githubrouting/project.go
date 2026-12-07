package githubrouting

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type projectInput struct {
	ProjectID    types.String `tfsdk:"project_id"`
	Installation types.Int64  `tfsdk:"installation_id"`
	Repository   types.String `tfsdk:"repository"`
}

func (p projectInput) scope() (projectScope, error) {
	project := p.ProjectID.ValueString()
	key := routeKey{installation: p.Installation.ValueInt64(), repo: p.Repository.ValueString()}
	if !projectUUID.MatchString(project) {
		return projectScope{}, errors.New(projectDescription)
	}
	if !key.valid() {
		return projectScope{}, errors.New(installationHelp + " " + repoDescription)
	}
	return projectScope{project: project, route: key}, nil
}

type projectScope struct {
	project string
	route   routeKey
}

func (p projectScope) path(segments ...string) []string {
	return append([]string{"projects", p.project}, segments...)
}

type projectAssociation struct {
	Authorized *bool  `json:"authorized"`
	Verified   *bool  `json:"verified"`
	ErrorCode  string `json:"error_code"`
}

func (a projectAssociation) hasAccess() bool {
	return a.Authorized != nil && *a.Authorized && a.Verified != nil && *a.Verified && a.ErrorCode == ""
}

func (p projectScope) confirmAccess(ctx context.Context, client *hub.Client) error {
	association, err := p.confirm(ctx, client)
	if err != nil {
		return err
	}
	if !association.hasAccess() {
		return errors.New("the Hub did not report verified authorization for the requested GitHub association")
	}
	return nil
}

func (p projectScope) confirm(ctx context.Context, client *hub.Client) (projectAssociation, error) {
	if !projectUUID.MatchString(p.project) || !p.route.valid() {
		return projectAssociation{}, errors.New("invalid project, repository, or installation identity")
	}
	var result struct {
		ProjectID string `json:"project_id"`
		Remote    struct {
			Owner     string `json:"owner"`
			Repo      string `json:"repo"`
			OnAppHost bool   `json:"on_app_host"`
		} `json:"remote"`
		Association struct {
			Installation int64 `json:"installation_id"`
			projectAssociation
		} `json:"association"`
	}
	req := hub.Request{Method: http.MethodGet, Segments: p.path("github")}
	if err := request(ctx, client, req, &result, http.StatusOK); err != nil {
		return projectAssociation{}, err
	}
	repo := strings.ToLower(result.Remote.Owner + "/" + result.Remote.Repo)
	if result.ProjectID != p.project || !result.Remote.OnAppHost || repo != p.route.repo ||
		result.Association.Installation != p.route.installation || result.Association.Authorized == nil || result.Association.Verified == nil {
		return projectAssociation{}, errors.New("the Hub did not confirm the requested project, GitHub repository, and installation together")
	}
	return result.Association.projectAssociation, nil
}

// updatedAt bounds acceptance of cached repo options. The pinned Hub cache key
// does not contain the installation ID; a rebind can reuse a previous cache key.
func (p projectScope) updatedAt(ctx context.Context, client *hub.Client) (time.Time, error) {
	var result struct {
		ID           string    `json:"id"`
		Updated      time.Time `json:"updated"`
		Installation int64     `json:"githubInstallationId"`
	}
	req := hub.Request{Method: http.MethodGet, Segments: p.path()}
	if err := request(ctx, client, req, &result, http.StatusOK); err != nil {
		return time.Time{}, err
	}
	if result.ID != p.project || result.Installation != p.route.installation || result.Updated.IsZero() {
		return time.Time{}, errors.New("the Hub did not confirm the project, installation, and last update time")
	}
	return result.Updated, nil
}
