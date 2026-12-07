package githubproject

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestTerraformGitHubPermissionsAndGitIdentity(t *testing.T) {
	var mu sync.Mutex
	var pendingWrites atomic.Int32
	permission, identity, updates, resets := "", "", 0, 0
	appGrantKnown := true
	failObservation := false
	f := newTerraformFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut || r.Method == http.MethodDelete {
			// The Hub writes the project snapshot for each of these routes.
			if pendingWrites.Add(1) != 1 {
				t.Error("overlapping writes could overwrite each other's project fields")
			}
			defer pendingWrites.Add(-1)
			time.Sleep(50 * time.Millisecond)
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/auth/me":
			fixtureProjectUser(w)
		case "GET " + projectPath:
			fmt.Fprintf(w, `{"id":%q`, projectID)
			if permission != "" {
				fmt.Fprintf(w, `,"githubPermissions":{"contents":%q}`, permission)
			}
			if identity != "" {
				fmt.Fprintf(w, `,"gitIdentity":{"mode":%q}`, identity)
			}
			fmt.Fprint(w, "}")
		case "GET " + projectPath + "/github":
			mode, requested := "default", "read"
			if permission != "" {
				mode, requested = "custom", permission
			}
			if !appGrantKnown {
				fmt.Fprintf(w, `{"project_id":%q,"permissions":{"mode":%q,"requested":{"contents":%q},"app_grant_known":false,"app_granted":null,"effective":{},"capped":[],"cap_reasons":{}}}`, projectID, mode, requested)
				return
			}
			fmt.Fprintf(w, `{"project_id":%q,"permissions":{"mode":%q,"requested":{"contents":%q},"app_grant_known":true,"app_granted":{"contents":"read"},"effective":{"contents":"read"},"capped":["contents"],"cap_reasons":{"contents":"app_grant"}}}`, projectID, mode, requested)
		case "GET " + projectPath + "/github-permissions":
			if failObservation && permission != "" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if permission == "" {
				fmt.Fprint(w, `{"contents":"read"}`)
			} else {
				fmt.Fprintf(w, `{"contents":%q}`, permission)
			}
		case "GET " + projectPath + "/git-identity":
			if failObservation && identity != "" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			mode := identity
			if mode == "" {
				mode = "bot"
			}
			fmt.Fprintf(w, `{"mode":%q}`, mode)
		case "PUT " + projectPath + "/github-permissions":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 || body["contents"] == "" {
				t.Errorf("unexpected GitHub permissions body: %v (%v)", body, err)
			}
			updates++
			permission = body["contents"]
			fmt.Fprintf(w, `{"contents":%q}`, permission)
		case "PUT " + projectPath + "/git-identity":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 || body["mode"] == "" {
				t.Errorf("unexpected Git identity body: %v (%v)", body, err)
			}
			updates++
			identity = body["mode"]
			fmt.Fprintf(w, `{"mode":%q}`, identity)
		case "DELETE " + projectPath + "/github-permissions":
			permission = ""
			resets++
			w.WriteHeader(204)
		case "DELETE " + projectPath + "/git-identity":
			identity = ""
			resets++
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	})
	config := func(permission, identity string) {
		f.config(fmt.Sprintf(`
resource "scion_project_github_permissions" "permissions" {
  project_id = %[1]q
  contents = %[2]q
}
resource "scion_project_git_identity" "identity" {
  project_id = %[1]q
  mode = %[3]q
}`, projectID, permission, identity))
	}
	config("write", "bot")
	const permissions = "scion_project_github_permissions.permissions"
	const gitIdentity = "scion_project_git_identity.identity"
	f.mustFail("has no stored override", "import", "-no-color", permissions, projectID)
	f.mustFail("has no stored override", "import", "-no-color", gitIdentity, projectID)
	mu.Lock()
	permission, identity = "write", "bot"
	mu.Unlock()
	f.mustFail("Import required", "apply", "-no-color", "-auto-approve")
	f.mustRun("import", "-no-color", permissions, projectID)
	f.mustRun("import", "-no-color", gitIdentity, projectID)
	state := f.mustRun("show", "-json")
	for _, field := range []string{`"contents":"write"`, `"effective":{"contents":"read"}`, `"mode":"bot"`} {
		if !strings.Contains(state, field) {
			t.Errorf("state does not contain %s: %s", field, state)
		}
	}
	f.mustRun("plan", "-detailed-exitcode", "-no-color")
	mu.Lock()
	appGrantKnown = false
	mu.Unlock()
	f.mustRun("apply", "-no-color", "-auto-approve", "-refresh-only")
	state = f.mustRun("show", "-json")
	for _, field := range []string{`"app_grant_known":false`, `"app_granted":null`, `"effective":{}`, `"contents":"write"`} {
		if !strings.Contains(state, field) {
			t.Errorf("state does not contain %s: %s", field, state)
		}
	}
	mu.Lock()
	if updates != 0 || resets != 0 {
		t.Errorf("refusal, import, and refresh wrote project settings: %d writes, %d resets", updates, resets)
	}
	mu.Unlock()
	config("read", "co-authored")
	f.mustRun("apply", "-no-color", "-auto-approve")
	f.mustRun("plan", "-detailed-exitcode", "-no-color")
	f.mustRun("plan", "-destroy", "-out=destroy.plan", "-no-color")
	mu.Lock()
	identity = "bot"
	mu.Unlock()
	f.mustFail("Git identity changed", "apply", "-no-color", "destroy.plan")
	mu.Lock()
	if identity != "bot" {
		t.Errorf("stale destroy reset the externally changed Git identity")
	}
	mu.Unlock()
	f.mustRun("destroy", "-no-color", "-auto-approve")
	mu.Lock()
	if permission != "" || identity != "" || updates != 2 || resets != 2 {
		t.Errorf("unexpected result after reset: %q, %q, %d writes, %d resets", permission, identity, updates, resets)
	}
	mu.Unlock()
	f.mustRun("apply", "-no-color", "-auto-approve")
	f.mustRun("plan", "-detailed-exitcode", "-no-color")

	f.mustRun("destroy", "-no-color", "-auto-approve")
	mu.Lock()
	failObservation = true
	mu.Unlock()
	out, err := f.run("apply", "-no-color", "-auto-approve")
	if err == nil || !strings.Contains(out, "Cannot verify saved GitHub token permissions") ||
		!strings.Contains(out, "Cannot verify saved Git identity") {
		t.Fatalf("want both post-write reads to fail, got %v\n%s", err, out)
	}
	state = f.mustRun("show", "-json")
	for _, field := range []string{`"contents":"read"`, `"mode":"co-authored"`, `"effective":null`} {
		if !strings.Contains(state, field) {
			t.Errorf("partial state does not contain %s: %s", field, state)
		}
	}
	mu.Lock()
	failObservation = false
	mu.Unlock()
	f.mustRun("plan", "-refresh-only", "-no-color")
}
