package agent

import (
	"net/http"
	"strings"
	"testing"
)

func TestCompactAgentPages(t *testing.T) {
	first := agentRow{ID: fixtureAgent, ProjectID: fixtureProject, Name: "worker", Slug: "worker", Phase: "created"}
	second := agentRow{ID: "00000000-0000-0000-0000-000000000007", ProjectID: fixtureProject, Name: "second", Slug: "second", Phase: "running"}
	wrongProject := second
	wrongProject.ProjectID = otherProject
	const nextCursor = "opaque+cursor/with=="
	for _, tc := range []struct {
		name        string
		last        agentRow
		next        string
		approximate bool
		partial     bool
		wantError   string
	}{
		{name: "exact", last: second},
		{name: "approximate", last: second, approximate: true},
		{name: "wrong project", last: wrongProject, wantError: "did not verify the agent UUID, project"},
		{name: "repeated UUID", last: first, wantError: "duplicate UUID"},
		{name: "repeated cursor", last: second, next: nextCursor, wantError: "repeated cursor"},
		{name: "partial page", last: second, partial: true, wantError: "valid compact agent page"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.override = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodGet || r.URL.Path != collectionPath || r.URL.Query().Get("view") != "compact" {
					t.Errorf("unexpected list request: %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusBadRequest)
					return true
				}
				page := map[string]any{"totalCount": 2}
				switch r.URL.Query().Get("cursor") {
				case "":
					page["agents"] = []agentRow{first}
					page["nextCursor"] = nextCursor
					if tc.approximate {
						page["totalCount"] = 1
						page["totalCountApproximate"] = true
					}
				case nextCursor:
					page["agents"] = []agentRow{tc.last}
					page["nextCursor"] = tc.next
					if tc.partial {
						page["complete"] = false
					}
				default:
					t.Errorf("cursor %q changed in transit", r.URL.RawQuery)
					w.WriteHeader(http.StatusBadRequest)
					return true
				}
				writeJSON(w, http.StatusOK, page)
				return true
			}
			rows, approximate, err := listAgents(t.Context(), f.client(), fixtureProject)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || len(rows) != 0 {
					t.Fatalf("want %q with no rows, got rows=%d, error=%v", tc.wantError, len(rows), err)
				}
				return
			}
			if err != nil || len(rows) != 2 || rows[0].ID != first.ID || rows[1].ID != second.ID || approximate != tc.approximate {
				t.Fatalf("unexpected list result: rows=%d, approximate=%t, error=%v", len(rows), approximate, err)
			}
		})
	}
}

func TestAgentScopeVerification(t *testing.T) {
	f := newFixture(t)
	client := f.client()
	project, err := scope(t.Context(), client, fixtureProject, "")
	if err != nil || project.binding == "" || project.validateWorkspace() != nil {
		t.Fatalf("expected a bound Git project with worktrees, got %v", err)
	}
	for _, tc := range []struct {
		name        string
		userID      string
		credScope   string
		projectID   string
		withRemote  bool
		workspace   string
		workspaceOK bool
		wantError   string
	}{
		{name: "changed user", userID: fixtureAgent, credScope: "project:" + fixtureProject, wantError: "differs from the binding"},
		{name: "other project token", userID: fixtureUser, credScope: "project:" + otherProject, wantError: "did not verify a user credential"},
		{name: "other project response", userID: fixtureUser, credScope: "project:" + fixtureProject, projectID: otherProject, wantError: "did not verify the requested project UUID"},
		{name: "per-agent directories", userID: fixtureUser, credScope: "project:" + fixtureProject, projectID: fixtureProject, workspace: "per-agent", workspaceOK: true},
		{name: "worktree without Git", userID: fixtureUser, credScope: "project:" + fixtureProject, projectID: fixtureProject, workspace: "worktree-per-agent"},
		{name: "unknown mode", userID: fixtureUser, credScope: "project:" + fixtureProject, projectID: fixtureProject, withRemote: true, workspace: "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.mu.Lock()
			f.override = func(w http.ResponseWriter, r *http.Request) bool {
				switch r.URL.Path {
				case "/api/v1/auth/me":
					writeJSON(w, http.StatusOK, map[string]string{
						"id": tc.userID, "principalKind": "user", "credentialKind": "uat", "credentialScope": tc.credScope,
					})
				case projectPath:
					remote := ""
					if tc.withRemote {
						remote = "https://example.invalid/repository"
					}
					writeJSON(w, http.StatusOK, map[string]any{
						"id": tc.projectID, "gitRemote": remote,
						"labels": map[string]string{"scion.dev/workspace-mode": tc.workspace},
					})
				default:
					return false
				}
				return true
			}
			f.mu.Unlock()
			bound, err := scope(t.Context(), client, fixtureProject, project.binding)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("want error %q, got %v", tc.wantError, err)
				}
				return
			}
			if err != nil || (bound.validateWorkspace() == nil) != tc.workspaceOK {
				t.Fatalf("unexpected workspace verification: %v / %v", err, bound.validateWorkspace())
			}
		})
	}
	requireWrites(t, f)
}
