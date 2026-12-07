package githubproject

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestTerraformStatusAndCheck(t *testing.T) {
	var mu sync.Mutex
	checked, outcome, stored := 0, "degraded", ""
	f := newTerraformFixture(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path != projectPath+"/github-status" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
			return
		}
		switch r.Method {
		case http.MethodGet:
			if stored == "" {
				fmt.Fprintf(w, `{"project_id":%q,"installation_id":null,"status":null}`, projectID)
				return
			}
			fmt.Fprintf(w, `{"project_id":%q,"installation_id":42,"status":{"state":%q,"last_checked":"2026-07-07T10:00:00Z"}}`, projectID, stored)
		case http.MethodPost:
			checked++
			switch outcome {
			case "degraded":
				stored = outcome
				fmt.Fprintf(w, `{"project_id":%q,"installation_id":42,"status":{"state":"degraded","error_code":"permission_denied","last_checked":"2026-07-07T10:00:00Z"},"check_error":"upstream raw text"}`, projectID)
			case "ok":
				stored = outcome
				fmt.Fprintf(w, `{"project_id":%q,"installation_id":42,"status":{"state":"ok","last_checked":"2026-07-07T10:00:00Z"}}`, projectID)
			case "forbidden":
				w.WriteHeader(403)
			}
		default:
			t.Errorf("unexpected status method %s", r.Method)
			w.WriteHeader(405)
		}
	})
	data := fmt.Sprintf(`
data "scion_project_github_status" "observed" {
  project_id = %[1]q
}
output "state" {
  value = data.scion_project_github_status.observed.state
}`, projectID)
	f.config(data)
	f.mustRun("apply", "-no-color", "-auto-approve")
	state := f.mustRun("show", "-json")
	if !strings.Contains(state, `"installation_id":null`) || !strings.Contains(state, `"state":null`) {
		t.Fatalf("absent GitHub status did not produce null observations: %s", state)
	}
	mu.Lock()
	stored = "unchecked"
	mu.Unlock()
	if out := f.mustRun("apply", "-no-color", "-auto-approve", "-refresh-only"); !strings.Contains(out, `state = "unchecked"`) {
		t.Errorf("status did not display the stored state: %s", out)
	}
	if !supportsActions(f) {
		t.Log("Terraform 1.14 or newer is required for Actions; tested the status data source only")
		return
	}
	f.config(data + fmt.Sprintf(`
action "scion_project_github_check" "explicit" {
  config {
    project_id = %q
  }
}`, projectID))
	f.mustRun("apply", "-no-color", "-auto-approve")
	mu.Lock()
	if checked != 0 {
		t.Errorf("ordinary apply invoked %d active checks", checked)
	}
	mu.Unlock()
	const invoke = "-invoke=action.scion_project_github_check.explicit"
	output, err := f.run("apply", "-no-color", "-auto-approve", invoke)
	if err == nil || !strings.Contains(output, "permission_denied") || strings.Contains(output, "upstream raw text") {
		t.Fatalf("want safe check failure diagnostic: %v\n%s", err, output)
	}
	mu.Lock()
	outcome = "forbidden"
	mu.Unlock()
	f.mustFail("HTTP 403", "apply", "-no-color", "-auto-approve", invoke)
	mu.Lock()
	outcome = "ok"
	mu.Unlock()
	f.mustRun("apply", "-no-color", "-auto-approve", invoke)
	if out := f.mustRun("apply", "-no-color", "-auto-approve", "-refresh-only"); !strings.Contains(out, `state = "ok"`) {
		t.Errorf("refresh did not display the new stored state: %s", out)
	}
	mu.Lock()
	defer mu.Unlock()
	if checked != 3 {
		t.Errorf("want one POST per explicit invoke, got %d", checked)
	}
}

func supportsActions(f terraformFixture) bool {
	f.t.Helper()
	var version struct {
		Terraform string `json:"terraform_version"`
	}
	if err := json.Unmarshal([]byte(f.mustRun("version", "-json")), &version); err != nil {
		f.t.Fatal(err)
	}
	parts := strings.Split(version.Terraform, ".")
	major, minor := 0, 0
	if len(parts) >= 2 {
		major, _ = strconv.Atoi(parts[0])
		minor, _ = strconv.Atoi(parts[1])
	}
	return major > 1 || (major == 1 && minor >= 14)
}
