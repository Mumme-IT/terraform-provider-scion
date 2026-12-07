// Package agent implements Scion agent definitions, lookups, and explicit lifecycle actions.
package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
var canonicalName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func validUUID(id string) bool {
	return canonicalUUID.MatchString(id) && id != "00000000-0000-0000-0000-000000000000"
}

func validName(name string) bool {
	switch name {
	case "admin", "hub", "scion", "system", "user":
		return false
	}
	return len(name) <= 63 && canonicalName.MatchString(name) && !canonicalUUID.MatchString(name)
}

type agentRow struct {
	ID              string            `json:"id"`
	ProjectID       string            `json:"projectId"`
	Name            string            `json:"name"`
	Slug            string            `json:"slug"`
	Labels          map[string]string `json:"labels"`
	Phase           string            `json:"phase"`
	Activity        string            `json:"activity"`
	ContainerStatus string            `json:"containerStatus"`
	RuntimeBrokerID string            `json:"runtimeBrokerId"`
	ProvisionedOnly bool              `json:"provisionedOnly"`
	StateVersion    int64             `json:"stateVersion"`
	DeletedAt       time.Time         `json:"deletedAt"`
	Deletion        *struct{}         `json:"deletion"`
	Launch          *agentLaunch      `json:"launch"`
	AppliedConfig   struct {
		TemplateID string `json:"templateId"`
	} `json:"appliedConfig"`
	Error *struct{} `json:"error"`
}

type agentLaunch struct {
	State  string `json:"state"`
	Active bool   `json:"active"`
}

func (row agentRow) pendingLifecycle() bool {
	// The Hub retains the most recent async launch, even after it ends.
	return (row.Launch != nil && (row.Launch.Active || row.Launch.State != "ended")) ||
		row.ContainerStatus == "stop_queued"
}

func (row agentRow) verify(projectID, id string) error {
	if row.Error != nil || row.ProjectID != projectID || !validUUID(row.ID) ||
		(id != "" && row.ID != id) || row.Name == "" || !canonicalName.MatchString(row.Slug) {
		return errors.New("the Hub response did not verify the agent UUID, project, name, and slug")
	}
	if (row.RuntimeBrokerID != "" && !validUUID(row.RuntimeBrokerID)) ||
		(row.AppliedConfig.TemplateID != "" && !validUUID(row.AppliedConfig.TemplateID)) {
		return errors.New("the Hub returned an invalid runtime broker or applied template UUID")
	}
	switch row.Phase {
	case "created", "provisioning", "cloning", "starting", "running", "suspended", "stopping", "stopped", "error", "halted":
		return nil
	default:
		return errors.New("the Hub did not report a recognized agent lifecycle phase")
	}
}

func (row agentRow) live() bool {
	return row.DeletedAt.IsZero() && row.Deletion == nil
}

func managedLabels(labels map[string]string) map[string]string {
	filtered := make(map[string]string, len(labels))
	for key, value := range labels {
		if userLabel(key) {
			filtered[key] = value
		}
	}
	return filtered
}

func userLabel(key string) bool {
	key = strings.ToLower(key)
	switch key {
	case "", "trigger", "trigger_event", "trigger_source", "scion_project_id", "agent_id":
		return false
	}
	return !strings.HasPrefix(key, "scion.")
}

func projectAgents(projectID string) []string { return []string{"projects", projectID, "agents"} }

// Use the global UUID route: the nested item handler tries a slug first.
func agentPath(id string) []string { return []string{"agents", id} }

func exchange(ctx context.Context, client *hub.Client, req hub.Request, status int, target any) error {
	response, err := client.Do(ctx, req, target)
	if err != nil {
		return err
	}
	if response.StatusCode != status {
		if response.RequestID != "" {
			return fmt.Errorf("unexpected Hub HTTP %d (request ID %s)", response.StatusCode, response.RequestID)
		}
		return fmt.Errorf("unexpected Hub HTTP %d", response.StatusCode)
	}
	return nil
}

type projectScope struct {
	binding       string
	workspaceMode string
	git           bool
}

func scope(ctx context.Context, client *hub.Client, projectID, binding string) (projectScope, error) {
	if client == nil || !validUUID(projectID) {
		return projectScope{}, errors.New("a configured Hub and canonical project UUID are required")
	}
	var user struct {
		ID        string    `json:"id"`
		Principal string    `json:"principalKind"`
		Kind      string    `json:"credentialKind"`
		Scope     string    `json:"credentialScope"`
		Error     *struct{} `json:"error"`
	}
	err := exchange(ctx, client, hub.Request{Method: http.MethodGet, Segments: []string{"auth", "me"}}, http.StatusOK, &user)
	if err != nil {
		return projectScope{}, err
	}
	if user.Error != nil || user.Principal != "user" || !validUUID(user.ID) ||
		!((user.Kind == "interactive" && user.Scope == "hub") ||
			(user.Kind == "uat" && (user.Scope == "hub" || user.Scope == "project:"+projectID))) {
		return projectScope{}, errors.New("the Hub did not verify a user credential for this project")
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{client.Endpoint(), user.ID, user.Kind, user.Scope, projectID}, "\x00")))
	current := hex.EncodeToString(sum[:])
	if binding != "" && binding != current {
		return projectScope{}, errors.New("the Hub, user, credential boundary, or project differs from the binding in state")
	}
	var project struct {
		ID        string            `json:"id"`
		GitRemote string            `json:"gitRemote"`
		Labels    map[string]string `json:"labels"`
		Error     *struct{}         `json:"error"`
	}
	err = exchange(ctx, client, hub.Request{Method: http.MethodGet, Segments: []string{"projects", projectID}}, http.StatusOK, &project)
	if err != nil {
		return projectScope{}, err
	}
	if project.Error != nil || project.ID != projectID {
		return projectScope{}, errors.New("the Hub did not verify the requested project UUID")
	}
	return projectScope{current, project.Labels["scion.dev/workspace-mode"], project.GitRemote != ""}, nil
}

func (s projectScope) validateWorkspace() error {
	switch s.workspaceMode {
	case "", "shared", "per-agent":
		return nil
	case "worktree-per-agent":
		if s.git {
			return nil
		}
	}
	return errors.New("the project workspace mode could not be verified for provision-only creation")
}

func getLiveAgent(ctx context.Context, client *hub.Client, projectID, id string) (agentRow, error) {
	var row agentRow
	if !validUUID(id) {
		return row, errors.New("a canonical agent UUID is required")
	}
	err := exchange(ctx, client, hub.Request{Method: http.MethodGet, Segments: agentPath(id)}, http.StatusOK, &row)
	if err != nil {
		return row, err
	}
	if err := row.verify(projectID, id); err != nil {
		return row, err
	}
	if !row.live() {
		return row, errors.New("the Hub reports a deleted agent or an outstanding deletion")
	}
	return row, nil
}

func checkTemplate(ctx context.Context, client *hub.Client, projectID, templateID string) error {
	if !validUUID(templateID) {
		return errors.New("a canonical template UUID is required")
	}
	var template struct {
		ID        string    `json:"id"`
		Scope     string    `json:"scope"`
		ScopeID   string    `json:"scopeId"`
		ProjectID string    `json:"projectId"`
		Status    string    `json:"status"`
		Error     *struct{} `json:"error"`
	}
	err := exchange(ctx, client, hub.Request{Method: http.MethodGet, Segments: []string{"templates", templateID}}, http.StatusOK, &template)
	if err != nil {
		return err
	}
	if template.Error == nil && template.ID == templateID && template.Status == "active" {
		switch template.Scope {
		case "global":
			if template.ScopeID == "" && template.ProjectID == "" {
				return nil
			}
		case "project":
			if template.ScopeID == projectID && (template.ProjectID == "" || template.ProjectID == projectID) {
				return nil
			}
		}
	}
	return errors.New("the Hub did not verify an active global or same-project template")
}

type agentPage struct {
	Agents      []agentRow `json:"agents"`
	NextCursor  string     `json:"nextCursor"`
	TotalCount  *int       `json:"totalCount"`
	Approximate bool       `json:"totalCountApproximate"`
	Complete    *bool      `json:"complete"`
	Error       *struct{}  `json:"error"`
}

func listAgents(ctx context.Context, client *hub.Client, projectID string) ([]agentRow, bool, error) {
	query := url.Values{"view": {"compact"}}
	rows := []agentRow{}
	ids, cursors := map[string]bool{}, map[string]bool{}
	approximate := false
	for {
		var page agentPage
		err := exchange(ctx, client, hub.Request{Method: http.MethodGet, Segments: projectAgents(projectID), Query: query}, http.StatusOK, &page)
		if err != nil {
			return nil, false, err
		}
		if page.Error != nil || page.Agents == nil || page.TotalCount == nil || *page.TotalCount < 0 ||
			(page.Complete != nil && !*page.Complete) {
			return nil, false, errors.New("the Hub did not return a valid compact agent page")
		}
		for _, row := range page.Agents {
			if err := row.verify(projectID, ""); err != nil {
				return nil, false, err
			}
			if ids[row.ID] {
				return nil, false, errors.New("agent pagination returned a duplicate UUID")
			}
			ids[row.ID] = true
			rows = append(rows, row)
		}
		approximate = approximate || page.Approximate
		if page.NextCursor == "" {
			if !approximate && len(rows) != *page.TotalCount {
				return nil, false, errors.New("the number of agents changed while reading pages")
			}
			return rows, approximate, nil
		}
		if cursors[page.NextCursor] {
			return nil, false, errors.New("agent pagination returned a repeated cursor")
		}
		cursors[page.NextCursor] = true
		query.Set("cursor", page.NextCursor)
	}
}

type provisionRequest struct {
	Name          string            `json:"name"`
	ProjectID     string            `json:"projectId"`
	Template      string            `json:"template,omitempty"`
	Labels        map[string]string `json:"labels,omitempty"`
	ProvisionOnly bool              `json:"provisionOnly"`
}

type provisionResponse struct {
	Agent          agentRow        `json:"agent"`
	Provisioned    *bool           `json:"provisioned"`
	Warnings       []string        `json:"warnings"`
	AlreadyRunning bool            `json:"alreadyRunning"`
	UploadURLs     json.RawMessage `json:"uploadUrls"`
	EnvGather      *struct{}       `json:"envGather"`
	Error          *struct{}       `json:"error"`
}

type labelPatch struct {
	Set          map[string]string `json:"set,omitempty"`
	Remove       []string          `json:"remove,omitempty"`
	StateVersion int64             `json:"stateVersion"`
}
