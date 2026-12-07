package githubrouting

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

const (
	noPrimary    = "none"
	activeRoute  = "ok"
	stalePrimary = "stale_primary"
)

type routeKey struct {
	installation int64
	repo         string
}

func (key routeKey) valid() bool {
	return key.installation > 0 && validRepo(key.repo)
}

func (key routeKey) id() string {
	return strconv.FormatInt(key.installation, 10) + "/" + key.repo
}

func (key routeKey) installationQuery() url.Values {
	return url.Values{"installation": {strconv.FormatInt(key.installation, 10)}}
}

func (key routeKey) itemPath() []string {
	owner, repo, _ := strings.Cut(key.repo, "/")
	return []string{"github-app", "repo-routing", owner, repo}
}

func parseRouteID(id string) (routeKey, error) {
	raw, repo, _ := strings.Cut(id, "/")
	installation, err := strconv.ParseInt(raw, 10, 64)
	key := routeKey{installation: installation, repo: repo}
	if err != nil || !key.valid() || key.id() != id {
		return routeKey{}, errors.New("use installationID/owner/repo with a positive canonical decimal ID and lowercase owner/repo")
	}
	return key, nil
}

type routeCandidate struct {
	ID                string `json:"id"`
	HasGitHubTriggers *bool  `json:"has_github_triggers"`
}

type routeEntry struct {
	Installation int64            `json:"installation_id"`
	Repo         string           `json:"repo"`
	Candidates   []routeCandidate `json:"projects"`
	Primary      json.RawMessage  `json:"primary_project_id"`
	Status       string           `json:"status"`
}

// primary validates the explicit target and distinguishes a JSON null from an
// omitted field. Candidate discovery can be cached or capped on the baseline,
// but persisted routes are added independently of the candidate scan.
func (entry routeEntry) primary(installation int64) (string, error) {
	var primary *string
	if entry.Installation != installation || !validRepo(entry.Repo) || entry.Candidates == nil ||
		json.Unmarshal(entry.Primary, &primary) != nil {
		return "", errors.New("the routing response did not confirm the requested installation and a complete route entry")
	}
	seen := make(map[string]bool, len(entry.Candidates))
	for _, candidate := range entry.Candidates {
		if !projectUUID.MatchString(candidate.ID) || candidate.HasGitHubTriggers == nil || seen[candidate.ID] {
			return "", errors.New("the routing response contains an invalid or duplicate candidate project")
		}
		seen[candidate.ID] = true
	}
	expectedStatus := noPrimary
	if primary != nil {
		if !projectUUID.MatchString(*primary) {
			return "", errors.New("the routing response did not identify a canonical primary project UUID")
		}
		expectedStatus = stalePrimary
		if seen[*primary] {
			expectedStatus = activeRoute
		}
	}
	if entry.Status != expectedStatus {
		return "", errors.New("the routing status conflicts with the explicit primary project or candidate list")
	}
	if primary == nil {
		return "", nil
	}
	return *primary, nil
}

type validatedRoute struct {
	entry   routeEntry
	primary string
}

func listRoutes(ctx context.Context, client *hub.Client, installation int64) ([]validatedRoute, error) {
	if err := confirmInstallation(ctx, client, installation); err != nil {
		return nil, err
	}
	filter := routeKey{installation: installation}
	var entries []routeEntry
	err := request(ctx, client, hub.Request{
		Method: http.MethodGet, Segments: []string{"github-app", "repo-routing"}, Query: filter.installationQuery(),
	}, &entries, http.StatusOK)
	if err != nil {
		return nil, err
	}
	if entries == nil {
		return nil, errors.New("the Hub did not return a routing list")
	}
	// The collection returns [] when the installation itself is missing.
	// Confirm that the parent still exists before accepting an empty list.
	if len(entries) == 0 {
		if err := confirmInstallation(ctx, client, installation); err != nil {
			return nil, err
		}
	}
	routes := make([]validatedRoute, 0, len(entries))
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		primary, err := entry.primary(installation)
		if err != nil {
			return nil, err
		}
		if seen[entry.Repo] {
			return nil, errors.New("the routing response contains duplicate entries for an installation and repository")
		}
		seen[entry.Repo] = true
		routes = append(routes, validatedRoute{entry: entry, primary: primary})
	}
	return routes, nil
}

func confirmInstallation(ctx context.Context, client *hub.Client, installation int64) error {
	if installation <= 0 {
		return errors.New(installationHelp)
	}
	var result struct {
		ID int64 `json:"installation_id"`
	}
	req := hub.Request{Method: http.MethodGet, Segments: []string{"github-app", "installations", strconv.FormatInt(installation, 10)}}
	if err := request(ctx, client, req, &result, http.StatusOK); err != nil {
		return err
	}
	if result.ID != installation {
		return errors.New("the Hub did not confirm the requested GitHub installation ID")
	}
	return nil
}

func readRoute(ctx context.Context, client *hub.Client, key routeKey) (validatedRoute, error) {
	if !key.valid() {
		return validatedRoute{}, errors.New("invalid installation or repository in the route identity")
	}
	routes, err := listRoutes(ctx, client, key.installation)
	if err != nil {
		return validatedRoute{}, err
	}
	for _, route := range routes {
		if route.entry.Repo == key.repo {
			return route, nil
		}
	}
	return validatedRoute{}, nil
}

func putRoute(ctx context.Context, client *hub.Client, key routeKey, primary string) error {
	if !key.valid() || !projectUUID.MatchString(primary) {
		return errors.New("invalid route or primary project identity")
	}
	body := struct {
		Installation int64  `json:"installation_id"`
		Primary      string `json:"primary_project_id"`
	}{key.installation, primary}
	var entry routeEntry
	req := hub.Request{Method: http.MethodPut, Segments: key.itemPath(), Body: body}
	if err := request(ctx, client, req, &entry, http.StatusOK); err != nil {
		return err
	}
	actual, err := entry.primary(key.installation)
	if err != nil {
		return err
	}
	if entry.Repo != key.repo || actual != primary {
		return errors.New("the write response did not confirm the requested repository and primary project")
	}
	return nil
}

func deleteRoute(ctx context.Context, client *hub.Client, key routeKey) error {
	if !key.valid() {
		return errors.New("invalid installation or repository in the route identity")
	}
	return request(ctx, client, hub.Request{
		Method: http.MethodDelete, Segments: key.itemPath(), Query: key.installationQuery(),
	}, nil, http.StatusNoContent)
}
