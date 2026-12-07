package lookups

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

const (
	labelAddedPreset  = "github.label_added"
	labelAddedVersion = 1
)

var githubRepository = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)

type triggerDialect struct {
	Dialect  string `json:"dialect"`
	Admitted bool   `json:"admitted"`
	Reason   string `json:"reason"`
}

type triggerPreset struct {
	ID      string `json:"id"`
	Source  string `json:"source"`
	Version int    `json:"version"`
}

type githubTriggerSettingsResponse struct {
	Readiness *appReadiness `json:"readiness"`
	Routing   struct {
		PrimaryProject *struct {
			ID string `json:"id"`
		} `json:"primary_project"`
		IsPrimary     *bool    `json:"is_primary"`
		OtherProjects []string `json:"other_projects"`
		Status        string   `json:"status"`
	} `json:"routing"`
	Warnings []string `json:"warnings"`
}

func readGitHubTriggerSettings(ctx context.Context, client *hub.Client, projectID, repository string, installationID int64) (githubTriggerSettingsResponse, error) {
	var settings githubTriggerSettingsResponse
	if err := checkTriggerDialect(ctx, client, projectID); err != nil {
		return settings, err
	}
	if err := checkGitHubPreset(ctx, client); err != nil {
		return settings, err
	}
	project, err := readProjectGitHub(ctx, client, projectID)
	if err != nil {
		return settings, err
	}
	if err := project.checkAssociation(repository, installationID); err != nil {
		return settings, err
	}
	if err := project.TriggersReadiness.check("project GitHub association"); err != nil {
		return settings, err
	}
	if err := getHubJSON(ctx, client, []string{"projects", projectID, "trigger-sources", "github"}, nil, &settings); err != nil {
		return settings, fmt.Errorf("read project GitHub trigger source: %w", err)
	}
	if err := settings.Readiness.check("project GitHub trigger source"); err != nil {
		return settings, err
	}
	return settings, settings.checkRouting(projectID)
}

func checkTriggerDialect(ctx context.Context, client *hub.Client, projectID string) error {
	var dialects []triggerDialect
	if err := getHubJSON(ctx, client, []string{"projects", projectID, "triggers", "dialects"}, nil, &dialects); err != nil {
		return fmt.Errorf("read project trigger dialects: %w", err)
	}
	count := 0
	for _, dialect := range dialects {
		if dialect.Dialect != "cel" {
			continue
		}
		count++
		if !dialect.Admitted {
			return fmt.Errorf("the CEL trigger dialect is not admitted for this project (reason: %q)", dialect.Reason)
		}
	}
	if count != 1 {
		return errors.New("the project trigger dialect response must include exactly one CEL entry")
	}
	return nil
}

func checkGitHubPreset(ctx context.Context, client *hub.Client) error {
	var presets []triggerPreset
	if err := getHubJSON(ctx, client, []string{"trigger-presets"}, url.Values{"source": {"github"}}, &presets); err != nil {
		return fmt.Errorf("read GitHub preset catalog: %w", err)
	}
	count := 0
	for _, preset := range presets {
		if preset.ID != labelAddedPreset {
			continue
		}
		count++
		if preset.Source != "github" || preset.Version != labelAddedVersion {
			return fmt.Errorf("the GitHub preset catalog must report %s from source github at version %d", labelAddedPreset, labelAddedVersion)
		}
	}
	if count != 1 {
		return fmt.Errorf("the GitHub preset catalog must contain exactly one %s entry", labelAddedPreset)
	}
	return nil
}

func (r projectGitHubResponse) checkAssociation(repository string, installationID int64) error {
	if !r.App.Configured || r.App.WebHost == "" {
		return errors.New("the project view does not identify a configured GitHub App")
	}
	if actual := r.repository(); !r.Remote.OnAppHost || !strings.EqualFold(actual, repository) {
		return fmt.Errorf("expected repository %q on the configured GitHub App host; the project reported %q (on_app_host=%t)",
			repository, actual, r.Remote.OnAppHost)
	}
	assoc := r.Association
	if assoc.InstallationID == nil {
		return fmt.Errorf("the project has no installation association; expected installation %d", installationID)
	}
	if *assoc.InstallationID != installationID {
		return fmt.Errorf("expected installation %d; the project reported installation %d", installationID, *assoc.InstallationID)
	}
	if assoc.Verified == nil || !*assoc.Verified {
		return fmt.Errorf("the project installation association is not verified (code: %q)", assoc.ErrorCode)
	}
	if assoc.Authorized == nil || !*assoc.Authorized {
		return fmt.Errorf("the project installation association is not authorized (code: %q)", assoc.ErrorCode)
	}
	if !strings.EqualFold(assoc.AccountLogin, r.Remote.Owner) {
		return fmt.Errorf("installation account %q does not match repository owner %q", assoc.AccountLogin, r.Remote.Owner)
	}
	if assoc.ErrorCode != "" || assoc.WriteAllowed == nil {
		return fmt.Errorf("the project returned incomplete or conflicting association evidence (code: %q)", assoc.ErrorCode)
	}
	if status := r.Status; status != nil &&
		(status.ErrorCode != "" || (status.State != "ok" && status.State != "unchecked")) {
		return fmt.Errorf("the project installation reports state %q (code: %q)", status.State, status.ErrorCode)
	}
	return r.checkPermissions(*assoc.WriteAllowed)
}

func (r projectGitHubResponse) checkPermissions(writeAllowed bool) error {
	if !r.Permissions.AppGrantKnown {
		return errors.New("the project does not have known GitHub App grants")
	}
	for _, requirement := range []struct{ name, level string }{
		{"contents", "write"}, {"issues", "write"}, {"metadata", "read"}, {"pull_requests", "write"},
	} {
		if permissionRank(r.Permissions.AppGranted[requirement.name]) < permissionRank(requirement.level) {
			return fmt.Errorf("the GitHub App grant lacks %s:%s", requirement.name, requirement.level)
		}
	}
	// The baseline task reads the repository and pull request. App webhook
	// requirements are stricter than these installation token permissions.
	for _, name := range []string{"contents", "metadata", "pull_requests"} {
		if permissionRank(r.Permissions.Effective[name]) < permissionRank("read") {
			return fmt.Errorf("the effective installation token lacks %s:read", name)
		}
	}
	// Custom token permissions can exceed the App grant in the Hub read view.
	// Minting would request the whole effective set, including such a scope.
	for _, name := range slices.Sorted(maps.Keys(r.Permissions.Effective)) {
		level := r.Permissions.Effective[name]
		if (level != "read" && level != "write") || (level == "write" && !writeAllowed) ||
			permissionRank(level) > permissionRank(r.Permissions.AppGranted[name]) {
			return fmt.Errorf("the effective installation token permission %s:%s exceeds or conflicts with the GitHub App grant or association", name, level)
		}
	}
	return nil
}

func permissionRank(level string) int {
	switch level {
	case "read":
		return 1
	case "write", "admin":
		return 2
	default:
		return 0
	}
}

func (r *appReadiness) check(view string) error {
	if r == nil {
		return fmt.Errorf("the %s view omitted GitHub App readiness", view)
	}
	if !r.Ready || r.Error != "" || len(r.MissingEvents) != 0 || len(r.MissingPermissions) != 0 {
		return fmt.Errorf("the %s view reports the GitHub App is not trigger-ready (missing events: %q; missing permissions: %q; metadata error: %t)",
			view, r.MissingEvents, r.MissingPermissions, r.Error != "")
	}
	return nil
}

func (s githubTriggerSettingsResponse) checkRouting(projectID string) error {
	route := s.Routing
	if route.Status == "stale_primary" {
		return errors.New("the Hub reported stale_primary routing; resolve the primary project before continuing")
	}
	if len(s.Warnings) != 0 {
		return fmt.Errorf("the project GitHub route returned warnings: %q; resolve the warnings before continuing", s.Warnings)
	}
	if route.IsPrimary == nil || route.OtherProjects == nil {
		return errors.New("the Hub did not establish a GitHub route with complete routing evidence")
	}
	switch route.Status {
	case "ok":
		if route.PrimaryProject == nil || route.PrimaryProject.ID != projectID || !*route.IsPrimary {
			return errors.New("GitHub routing selects another primary project or does not confirm this project as primary")
		}
	case "none":
		if route.PrimaryProject != nil || *route.IsPrimary || len(route.OtherProjects) != 0 {
			return errors.New("GitHub routing does not confirm a single recipient without a primary project")
		}
	default:
		return fmt.Errorf("the Hub did not establish a GitHub route (routing status: %q)", route.Status)
	}
	return nil
}
