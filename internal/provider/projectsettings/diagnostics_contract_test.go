package projectsettings

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestTerraformMessagePolicyDiagnostics(t *testing.T) {
	var mu sync.Mutex
	var testPosts, decisionGets int
	invalidChain, invalidDecision := false, false
	root := "/api/v1/projects/" + projectA + "/message-policies"
	tf := startTerraform(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == root+"/decisions":
			decisionGets++
			query := r.URL.Query()
			if query.Get("policy_id") != policyA {
				t.Errorf("incorrect policy filter: %s", r.URL)
			}
			item := func(i int) map[string]any {
				project := projectA
				if invalidDecision {
					project = projectB
				}
				return map[string]any{
					"project_id": project, "id": fmt.Sprintf("646654d1-1b4f-4fa9-aa03-%012d", i), "policy_id": policyA,
					"policy_revision": 5, "mode": "shadow", "surface": "agent_to_user", "class": "violation",
					"action": "shadow", "created_at": "2026-03-01T10:11:12Z", "message_id": marker, "chain": marker,
					"reason": marker, "evaluation": marker,
				}
			}
			switch query.Get("cursor") {
			case "":
				if query.Get("limit") != "50" {
					t.Errorf("incorrect first page size: %s", r.URL)
				}
				rows := make([]map[string]any, 0, 50)
				for i := 0; i < 50; i++ {
					rows = append(rows, item(i))
				}
				writeJSON(w, http.StatusOK, map[string]any{"decisions": rows, "total_count": 52, "next_cursor": "opaque+cursor=="})
			case "opaque+cursor==":
				if query.Get("limit") != "1" {
					t.Errorf("incorrect final page size: %s", r.URL)
				}
				writeJSON(w, http.StatusOK, map[string]any{"decisions": []map[string]any{item(50)}, "total_count": 52, "next_cursor": "another-cursor"})
			default:
				t.Errorf("unexpected cursor: %s", r.URL)
				w.WriteHeader(http.StatusBadRequest)
			}
		case r.Method == http.MethodGet && r.URL.Path == root+"/"+policyA:
			step := map[string]any{"id": "guard", "role": "guard", "dialect": "cel", "expr": "true"}
			if invalidChain {
				step = map[string]any{"id": "guard", "role": "judgment", "dialect": "system_one", "system_one": marker}
			}
			row := newPolicyRow(map[string]any{
				"name": "fixture-policy", "enabled": true, "scope": map[string]any{"surfaces": []string{"agent_to_user"}},
				"mode": "shadow", "on_failed": "admit", "steps": []map[string]any{step}, "description": marker,
			}, projectA, policyA)
			writeJSON(w, http.StatusOK, row)
		case r.Method == http.MethodPost && r.URL.Path == root+"/test":
			testPosts++
			var body struct {
				Policy map[string]any `json:"policy"`
				Sample map[string]any `json:"sample"`
			}
			readBody(t, r, &body)
			want := map[string]any{"body": "", "surface": "agent_to_user", "has_choices": false, "urgent": true}
			steps := []any{map[string]any{"id": "guard", "role": "guard", "dialect": "cel", "expr": "true"}}
			if !reflect.DeepEqual(body.Sample, want) || !reflect.DeepEqual(body.Policy["steps"], steps) ||
				body.Policy["description"] != nil || body.Policy["policy_id"] != nil {
				t.Errorf("invalid synthetic request: %#v", body)
			}
			fmt.Fprintf(w, `{"mode":"shadow","surface":"agent_to_user","scope_matched":true,"class":"pass","outcome":"admit","action":"shadow","reason":%q,"evaluation":%q}`, marker, marker)
		default:
			t.Errorf("unexpected diagnostic request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	config := fmt.Sprintf(`
data "scion_message_policy_decisions" "recent" {
  project_id = %q
  policy_id = %q
  limit = 51
}
output "count" { value = length(data.scion_message_policy_decisions.recent.decisions) }
output "total" { value = data.scion_message_policy_decisions.recent.total_count }
output "truncated" { value = data.scion_message_policy_decisions.recent.truncated }
`, projectA, policyA)
	tf.config(config)
	tf.run("", "apply", "-auto-approve")
	state := tf.run("", "show")
	for _, value := range []string{"count = 51", "total = 52", "truncated = true"} {
		if !strings.Contains(state, value) {
			t.Errorf("decision state did not include %q", value)
		}
	}
	tf.run("", "state", "pull")
	mu.Lock()
	initialGets := decisionGets
	invalidDecision = true
	mu.Unlock()
	tf.run("out-of-scope decision metadata", "apply", "-refresh-only", "-auto-approve")
	mu.Lock()
	invalidDecision = false
	mu.Unlock()
	if initialGets != 2 {
		t.Fatalf("expected two decision GET requests; got %d", initialGets)
	}
	if !tf.supportsActions() {
		t.Log("Decision data source verified; synthetic test invocation requires Terraform 1.14.")
		return
	}
	tf.config(config + fmt.Sprintf(`
action "scion_project_message_policy_test" "synthetic" {
  config {
    project_id = %q
    policy_id  = %q
    surface    = "agent_to_user"
    urgent     = true
  }
}
`, projectA, policyA))
	tf.run("", "plan", "-invoke=action.scion_project_message_policy_test.synthetic")
	mu.Lock()
	postsBeforeInvoke := testPosts
	mu.Unlock()
	if postsBeforeInvoke != 0 {
		t.Fatal("plan invoked policy diagnostics")
	}
	out := tf.run("", "apply", "-auto-approve", "-invoke=action.scion_project_message_policy_test.synthetic")
	if !strings.Contains(out, "class=pass") {
		t.Fatalf("expected a safe synthetic result:\n%s", out)
	}
	mu.Lock()
	invalidChain = true
	mu.Unlock()
	tf.run("unsupported message policy definition", "apply", "-auto-approve", "-invoke=action.scion_project_message_policy_test.synthetic")
	mu.Lock()
	defer mu.Unlock()
	if testPosts != 1 {
		t.Fatalf("expected one CEL-only synthetic POST, got %d", testPosts)
	}
}
