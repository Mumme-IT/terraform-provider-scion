package githubproject

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"testing"
)

func TestTerraformExtraReposCAS(t *testing.T) {
	var mu sync.Mutex
	version, repos, policy, enabled := "v1", []string{"example/legacy"}, "project_admin", true
	var revisions []string
	f := newTerraformFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/auth/me" {
			fixtureProjectUser(w)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		view := func() map[string]any {
			entries := make([]map[string]string, 0, len(repos))
			for _, repo := range repos {
				entries = append(entries, map[string]string{"repo": repo, "status": "ok"})
			}
			return map[string]any{"repos": entries, "version": version, "max": 20, "policy": policy}
		}
		if r.Method == "GET" && r.URL.Path == projectPath+"/github" {
			result := map[string]any{"project_id": projectID}
			if enabled {
				result["extra_repos"] = view()
			}
			json.NewEncoder(w).Encode(result)
			return
		}
		if r.URL.Path != projectPath+"/github-extra-repos" || (r.Method != "PUT" && r.Method != "DELETE") {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
			return
		}
		if policy == "off" {
			w.WriteHeader(403)
			fmt.Fprint(w, `{"error":{"code":"extra_repos_disabled"}}`)
			return
		}
		var next []string
		expected := r.URL.Query().Get("expected_version")
		if r.Method == "PUT" {
			var body struct {
				Expected string   `json:"expected_version"`
				Repos    []string `json:"repos"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			expected, next = body.Expected, body.Repos
		}
		revisions = append(revisions, expected)
		if expected != version {
			w.WriteHeader(409)
			fmt.Fprint(w, `{"error":{"code":"conflict","message":"extra repositories list was modified concurrently; reload and retry"}}`)
			return
		}
		repos, version = next, "applied-"+version
		json.NewEncoder(w).Encode(view())
	})
	config := func(repo string) {
		f.config(fmt.Sprintf(`
resource "scion_project_github_extra_repos" "extra" {
  project_id = %q
  repos = [%q]
}`, projectID, repo))
	}
	config("example/legacy")
	f.mustFail("Import required", "apply", "-auto-approve", "-no-color")
	f.mustRun("import", "-no-color", "scion_project_github_extra_repos.extra", projectID)
	f.mustRun("plan", "-detailed-exitcode", "-no-color")

	config("example/next")
	f.mustRun("plan", "-no-color", "-out=old")
	mu.Lock()
	version, repos = "v2", []string{"example/other-writer"}
	mu.Unlock()
	f.mustFail("HTTP 409", "apply", "-no-color", "old")
	mu.Lock()
	if !slices.Equal(repos, []string{"example/other-writer"}) {
		t.Errorf("stale apply overwrote other writer: %v", repos)
	}
	enabled = false
	mu.Unlock()
	f.mustFail("Extra repositories are unavailable", "plan", "-no-color")
	mu.Lock()
	enabled = true
	mu.Unlock()
	f.mustRun("apply", "-auto-approve", "-no-color")

	f.mustRun("plan", "-destroy", "-no-color", "-out=destroy")
	mu.Lock()
	version, repos = "v3", []string{"example/last-writer"}
	mu.Unlock()
	f.mustFail("HTTP 409", "apply", "-no-color", "destroy")
	mu.Lock()
	policy = "off"
	mu.Unlock()
	f.mustFail("extra_repos_disabled", "destroy", "-auto-approve", "-no-color")
	mu.Lock()
	policy = "hub_admin"
	mu.Unlock()
	f.mustRun("destroy", "-auto-approve", "-no-color")
	f.mustRun("apply", "-auto-approve", "-no-color")
	f.mustRun("plan", "-detailed-exitcode", "-no-color")

	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(repos, []string{"example/next"}) || !reflect.DeepEqual(revisions, []string{"v1", "v2", "applied-v2", "v3", "applied-v3"}) {
		t.Errorf("unexpected CAS requests: repos=%v, expected_version=%v", repos, revisions)
	}
}
