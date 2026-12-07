package projectsettings

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
)

const policyAddress = "scion_project_message_policy.one"

func policyConfig(project string) string {
	return fmt.Sprintf(`
resource "scion_project_message_policy" "one" {
  project_id = %q
  name       = "message-guard"
  surfaces   = ["agent_to_conversation", "agent_to_user"]
  steps      = [{step_id = "guard", role = "guard", expr = "true"}, {step_id = "violation", role = "violation", expr = "false"}]
  on_failed  = "reject"
}
`, project)
}

type policyFixture struct {
	mu       sync.Mutex
	rows     map[string]map[string]any
	itemCode int
	listCode int
	editCode int
	user     string
	writes   []string
}

func (f *policyFixture) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rel := strings.TrimPrefix(r.URL.Path, "/api/v1/")
	if r.Header.Get("Authorization") != "Bearer "+marker {
		t.Error("missing fixture Authorization header")
	}
	if r.Method != http.MethodGet {
		f.writes = append(f.writes, r.Method+" "+rel)
	}
	if rel == "auth/me" && r.Method == http.MethodGet {
		fmt.Fprintf(w, `{"id":%q,"principalKind":"user","credentialKind":"uat","credentialScope":"hub","token":%q}`, f.user, marker)
		return
	}
	parts := strings.Split(rel, "/")
	if len(parts) < 2 || parts[0] != "projects" || (parts[1] != projectA && parts[1] != projectB) {
		t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	project := parts[1]
	policy := policyA
	if project == projectB {
		policy = policyB
	}
	row := f.rows[project]
	switch {
	case len(parts) == 2 && r.Method == http.MethodGet:
		fmt.Fprintf(w, `{"id":%q}`, project)
	case len(parts) == 3 && parts[2] == "message-policies":
		switch r.Method {
		case http.MethodGet:
			if f.listCode != 0 {
				writeFailure(w, f.listCode, "not_found")
				return
			}
			if r.URL.RawQuery != "limit=200" {
				t.Error("absence confirmation did not request an unfiltered exhaustive page")
			}
			rows := []map[string]any{}
			if row != nil {
				rows = append(rows, row)
			}
			writeJSON(w, http.StatusOK, map[string]any{"policies": rows, "total_count": len(rows)})
		case http.MethodPost:
			var body map[string]any
			readBody(t, r, &body)
			if row != nil {
				writeFailure(w, http.StatusConflict, "conflict")
				return
			}
			if project != projectA || body["enabled"] != true || body["mode"] != "shadow" ||
				body["on_failed"] != "reject" || len(body) != 6 {
				t.Errorf("unexpected policy create body: %v", body)
			}
			f.rows[project] = newPolicyRow(body, project, policy)
			writeJSON(w, http.StatusCreated, f.rows[project])
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	case len(parts) == 4 && parts[2] == "message-policies":
		if parts[3] != policy {
			writeFailure(w, http.StatusNotFound, "not_found")
			return
		}
		if r.Method == http.MethodGet && f.itemCode != 0 {
			writeFailure(w, f.itemCode, "not_found")
			return
		}
		if row == nil {
			writeFailure(w, http.StatusNotFound, "not_found")
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, row)
		case http.MethodPatch:
			var body map[string]any
			readBody(t, r, &body)
			revision := row["revision"].(int)
			if body["expected_revision"] != float64(revision) || body["description"] == nil || len(body) != 2 {
				t.Errorf("unexpected policy PATCH: %v", body)
			}
			if f.editCode != 0 {
				writeFailure(w, f.editCode, "revision_conflict")
				return
			}
			row["revision"], row["description"] = revision+1, body["description"]
			writeJSON(w, http.StatusOK, row)
		case http.MethodDelete:
			delete(f.rows, project)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	default:
		t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	}
}

func newPolicyRow(body map[string]any, project, policy string) map[string]any {
	row := maps.Clone(body)
	row["project_id"], row["id"], row["revision"] = project, policy, 1
	row["created_by"], row["coverage"], row["chain_authoring"] = marker, map[string]any{}, map[string]any{}
	return row
}

func readBody(t *testing.T, r *http.Request, out any) {
	t.Helper()
	if err := json.NewDecoder(r.Body).Decode(out); err != nil {
		t.Errorf("decode fixture request: %v", err)
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeFailure(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": marker}})
}

func TestTerraformMessagePolicyLifecycle(t *testing.T) {
	f := &policyFixture{rows: map[string]map[string]any{
		projectB: newPolicyRow(map[string]any{"name": "other-project-policy"}, projectB, policyB),
	}, user: userA}
	tf := startTerraform(t, func(w http.ResponseWriter, r *http.Request) { f.serve(t, w, r) })
	config := policyConfig(projectA)
	tf.config(config)
	tf.run("", "apply", "-auto-approve")
	tf.run("", "plan", "-detailed-exitcode")

	f.mu.Lock()
	f.rows[projectA]["description"], f.rows[projectA]["revision"] = "external", 2
	f.mu.Unlock()
	tf.run("", "apply", "-refresh-only", "-auto-approve")
	if out := tf.run("", "state", "show", policyAddress); !strings.Contains(out, "external") {
		t.Fatal("refresh did not observe external changes")
	}
	tf.config(strings.Replace(config, `  on_failed`, "  description = \"desired\"\n  on_failed", 1))
	f.mu.Lock()
	f.editCode = http.StatusConflict
	f.mu.Unlock()
	tf.run("revision_conflict", "apply", "-auto-approve")
	f.mu.Lock()
	f.editCode = 0
	f.mu.Unlock()
	tf.run("", "apply", "-auto-approve")
	tf.run("", "plan", "-detailed-exitcode")

	tf.run("", "state", "rm", policyAddress)
	tf.run("Invalid message policy import ID", "import", policyAddress, policyA)
	tf.run("Cannot import message policy", "import", policyAddress, projectB+"/"+policyA)
	tf.run("", "import", policyAddress, projectA+"/"+policyA)
	tf.run("", "plan", "-detailed-exitcode")

	f.mu.Lock()
	f.user = userB
	f.mu.Unlock()
	tf.run("Message policy scope changed", "apply", "-refresh-only", "-auto-approve")
	tf.run("", "state", "show", policyAddress)
	f.mu.Lock()
	f.user, f.itemCode = userA, http.StatusForbidden
	f.mu.Unlock()
	tf.run("HTTP 403", "apply", "-refresh-only", "-auto-approve")
	tf.run("", "state", "show", policyAddress)
	f.mu.Lock()
	f.itemCode, f.listCode = http.StatusNotFound, http.StatusNotFound
	f.mu.Unlock()
	tf.run("Cannot confirm message policy absence", "apply", "-refresh-only", "-auto-approve")
	tf.run("", "state", "show", policyAddress)
	f.mu.Lock()
	f.listCode = 0
	f.mu.Unlock()
	tf.run("did not confirm item absence", "apply", "-refresh-only", "-auto-approve")
	f.mu.Lock()
	f.itemCode = 0
	f.mu.Unlock()
	tf.run("", "destroy", "-auto-approve")
	if out := tf.run("", "state", "list"); strings.Contains(out, policyAddress) {
		t.Fatal("deleted policy remained in Terraform state")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	route := "projects/" + projectA + "/message-policies"
	wantWrites := []string{"POST " + route, "PATCH " + route + "/" + policyA, "PATCH " + route + "/" + policyA, "DELETE " + route + "/" + policyA}
	if !reflect.DeepEqual(f.writes, wantWrites) || len(f.rows) != 1 || f.rows[projectB]["name"] != "other-project-policy" {
		t.Fatalf("wrong policy mutations or project: %v", f.writes)
	}
}

func TestTerraformPolicyConfirmedAbsent(t *testing.T) {
	f := &policyFixture{rows: map[string]map[string]any{}, user: userA}
	tf := startTerraform(t, func(w http.ResponseWriter, r *http.Request) { f.serve(t, w, r) })
	tf.config(policyConfig(projectA))
	tf.run("", "apply", "-auto-approve")
	f.mu.Lock()
	delete(f.rows, projectA)
	f.mu.Unlock()
	tf.run("", "apply", "-refresh-only", "-auto-approve")
	if out := tf.run("", "state", "list"); strings.Contains(out, policyAddress) {
		t.Fatal("confirmed externally deleted policy remained in state")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.writes) != 1 {
		t.Fatalf("refresh wrote to the Hub: %v", f.writes)
	}
}
