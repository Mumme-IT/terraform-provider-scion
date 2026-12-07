package githubproject

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
)

func TestTerraformInstallation(t *testing.T) {
	var mu sync.Mutex
	installation, authorized, puts, deletes := int64(42), false, 0, 0
	readCode := 200
	failObservation := false
	principal, credentialKind, scope := "user", "uat", "project:"+projectID
	canUpdate, canAppUpdate := true, false
	f := newTerraformFixture(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/auth/me":
			fmt.Fprintf(w, `{"id":%q,"principalKind":%q,"credentialKind":%q,"credentialScope":%q}`, fixtureUser, principal, credentialKind, scope)
		case "GET " + projectPath + "/github":
			if readCode != 200 {
				w.WriteHeader(readCode)
				return
			}
			var id *int64
			if installation > 0 {
				id = &installation
			}
			json.NewEncoder(w).Encode(map[string]any{
				"project_id": projectID, "association": map[string]any{
					"installation_id": id, "authorized": authorized, "verified": true,
					"write_allowed": authorized, "error_code": "association_unauthorized",
				},
				"can": map[string]bool{"bind": canUpdate && canAppUpdate, "unbind": canUpdate, "discover": canAppUpdate},
			})
		case "PUT " + projectPath + "/github-installation":
			puts++
			var body struct {
				Installation int64 `json:"installation_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || (body.Installation != 42 && body.Installation != 44) {
				t.Errorf("unexpected bind request: %+v (%v)", body, err)
			}
			installation, authorized = body.Installation, true
			fmt.Fprintf(w, `{"project_id":%q,"installation_id":%d,"status":"associated"}`, projectID, installation)
			if failObservation {
				readCode = http.StatusServiceUnavailable
			}
		case "DELETE " + projectPath + "/github-installation":
			deletes++
			installation, authorized = 0, false
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	})
	config := func(installation int64) {
		f.config(fmt.Sprintf(`
resource "scion_project_github_installation" "binding" {
  project_id = %q
  installation_id = %d
}`, projectID, installation))
	}
	config(42)
	f.mustFail("Import required", "apply", "-auto-approve", "-no-color")
	f.mustRun("import", "-no-color", "scion_project_github_installation.binding", projectID)
	s := f.mustRun("show", "-json")
	if !strings.Contains(s, `"installation_id":42`) || !strings.Contains(s, `"authorized":false`) {
		t.Fatalf("import discarded the unauthorized association: %s", s)
	}
	f.mustRun("plan", "-detailed-exitcode", "-no-color")
	mu.Lock()
	readCode = 404
	mu.Unlock()
	f.mustFail("HTTP 404", "plan", "-no-color")
	mu.Lock()
	readCode = 200
	if puts != 0 || deletes != 0 {
		t.Errorf("refusal, import, and refresh must not mutate: PUT=%d DELETE=%d", puts, deletes)
	}
	mu.Unlock()
	f.mustRun("destroy", "-auto-approve", "-no-color")
	f.mustFail("Hub-scoped User Access Token", "apply", "-auto-approve", "-no-color")
	mu.Lock()
	principal, credentialKind = "agent", "agent_jwt"
	mu.Unlock()
	f.mustFail("requires a user identity", "apply", "-auto-approve", "-no-color")
	mu.Lock()
	principal, credentialKind, scope = "user", "uat", "hub"
	canUpdate = false
	mu.Unlock()
	f.mustFail("missing project.update", "apply", "-auto-approve", "-no-color")
	mu.Lock()
	canUpdate, canAppUpdate = true, false
	mu.Unlock()
	f.mustFail("missing hub.github_app.update", "apply", "-auto-approve", "-no-color")
	mu.Lock()
	canAppUpdate = true
	mu.Unlock()
	f.mustRun("apply", "-auto-approve", "-no-color")
	if s := f.mustRun("show", "-json"); !strings.Contains(s, `"authorized":true`) {
		t.Fatalf("new binding has no authorization observation: %s", s)
	}
	mu.Lock()
	authorized = false
	mu.Unlock()
	f.mustRun("apply", "-refresh-only", "-auto-approve", "-no-color")
	if s := f.mustRun("show", "-json"); !strings.Contains(s, `"installation_id":42`) || !strings.Contains(s, `"authorized":false`) {
		t.Fatalf("refresh discarded the unauthorized association: %s", s)
	}
	f.mustRun("plan", "-detailed-exitcode", "-no-color")
	config(44)
	f.mustRun("apply", "-auto-approve", "-no-color")
	f.mustRun("plan", "-detailed-exitcode", "-no-color")
	f.mustRun("plan", "-destroy", "-no-color", "-out=destroy.plan")
	mu.Lock()
	installation = 43
	mu.Unlock()
	f.mustFail("Project GitHub binding changed", "apply", "-no-color", "destroy.plan")
	mu.Lock()
	if installation != 43 || puts != 2 || deletes != 1 {
		t.Errorf("want one delete, two accepted explicit binds and the externally changed binding intact, got installation %d PUT=%d DELETE=%d", installation, puts, deletes)
	}
	installation, authorized, failObservation = 0, false, true
	mu.Unlock()

	const address = "scion_project_github_installation.binding"
	f.mustRun("state", "rm", address)
	f.mustFail("Cannot verify saved GitHub binding", "apply", "-auto-approve", "-no-color")
	state := f.mustRun("show", "-json")
	if !strings.Contains(state, `"installation_id":44`) || !strings.Contains(state, `"authorized":null`) {
		t.Fatalf("partial state must include the confirmed installation and leave observations unset: %s", state)
	}
	mu.Lock()
	readCode = http.StatusOK
	mu.Unlock()
	f.mustRun("plan", "-refresh-only", "-no-color")
}
