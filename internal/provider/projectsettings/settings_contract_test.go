package projectsettings

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestTerraformProjectSettings(t *testing.T) {
	var mu sync.Mutex
	settingsRevision, policyRevision := 0, 0
	inbound := "members"
	writes := []string{}
	deny := false
	tf := startTerraform(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		root := "/api/v1/projects/" + projectA
		policy := func() {
			fmt.Fprintf(w, `{"crossProjectInbound":%q,"effectiveCrossProjectInbound":"none","hubCrossProjectEnabled":false,"revision":%d,"capabilities":{"crossProjectConversationKinds":["direct"]},"unrelated":%q}`, inbound, policyRevision, marker)
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == root+"/settings/resolved":
			telemetry := `{"projectSet":false,"projectValue":null,"hubDefault":"present","hubValue":true}`
			turns := `{"projectSet":false,"projectValue":null,"hubDefault":"unknown","ceiling":90}`
			if settingsRevision > 0 {
				telemetry = `{"projectSet":true,"projectValue":"false","hubDefault":"present","hubValue":true,"lockedBy":"hub","effective":true,"storedValue":false}`
				turns = `{"projectSet":true,"projectValue":"0","hubDefault":"unknown"}`
			}
			fmt.Fprintf(w, `{"revision":%d,"project":{"ignored":%q},"settings":{
				"scion.io/telemetry-enabled":%s,"scion.io/default-max-turns":%s,
				"scion.io/default-thinking-level":{"projectSet":false,"projectValue":null,"hubDefault":"present","hubValue":12},
				"scion.io/default-max-model-calls":{"projectSet":false,"projectValue":null,"hubDefault":"unknown"},
				"scion.io/auto-expose-ports-enabled":{"projectSet":true,"projectValue":"true","hubDefault":"absent"},
				"scion.io/unrelated":{"projectSet":true,"projectValue":%q,"hubDefault":"unknown"}
			}}`, settingsRevision, marker, telemetry, turns, marker)
		case r.Method == http.MethodGet && r.URL.Path == root+"/messaging-policy":
			policy()
		case r.Method == http.MethodPut && r.URL.Path == root+"/settings":
			writes = append(writes, "settings")
			var body map[string]any
			readBody(t, r, &body)
			if want := (map[string]any{"expected_revision": float64(settingsRevision), "telemetryEnabled": false, "defaultMaxTurns": float64(0)}); !reflect.DeepEqual(body, want) {
				t.Errorf("unexpected settings PUT: %v", body)
			}
			settingsRevision++
			fmt.Fprintf(w, `{"revision":%d,"telemetryEnabled":false,"defaultMaxTurns":0,"warnings":[%q]}`, settingsRevision, marker)
		case r.Method == http.MethodPut && r.URL.Path == root+"/messaging-policy":
			writes = append(writes, "messaging-policy")
			var body map[string]any
			readBody(t, r, &body)
			if want := (map[string]any{"expectedRevision": float64(policyRevision), "crossProjectInbound": "any"}); !reflect.DeepEqual(body, want) {
				t.Errorf("unexpected messaging policy PUT: %v", body)
			}
			if deny {
				writeFailure(w, http.StatusForbidden, "forbidden")
				return
			}
			policyRevision++
			inbound = "any"
			policy()
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	base := fmt.Sprintf(`
data "scion_project_settings" "this" { project_id = %q }
data "scion_project_messaging_policy" "this" { project_id = %q }
output "settings" { value = data.scion_project_settings.this.settings }
output "inbound" { value = data.scion_project_messaging_policy.this.cross_project_inbound }
output "effective_inbound" { value = data.scion_project_messaging_policy.this.effective_cross_project_inbound }
`, projectA, projectA)
	tf.config(base)
	tf.run("", "apply", "-auto-approve")
	outputs := readSettingsOutputs(t, tf)
	telemetry := outputs["settings"].(map[string]any)["telemetry_enabled"].(map[string]any)
	turns := outputs["settings"].(map[string]any)["default_max_turns"].(map[string]any)
	if telemetry["hub_default"] != "present" || telemetry["hub_value"] != "true" ||
		telemetry["project_set"] != false || telemetry["project_value"] != nil || telemetry["effective"] != nil ||
		turns["ceiling"] != "90" || outputs["effective_inbound"] != "none" || outputs["inbound"] != "members" {
		t.Fatal("data sources did not distinguish Hub hints, project overrides and effective policy")
	}
	if !tf.supportsActions() {
		t.Log("Settings and policy reads verified; action invocation requires Terraform 1.14.")
		return
	}
	actions := fmt.Sprintf(`
action "scion_project_settings_set" "change" {
  config {
    project_id        = %q
    expected_revision = 0
    default_max_turns = 0
    telemetry_enabled = false
  }
}
action "scion_project_messaging_policy_set" "change" {
  config {
    project_id            = %q
    expected_revision     = 0
    cross_project_inbound = "any"
    owns_policy           = true
  }
}
`, projectA, projectA)
	tf.config(base + actions)
	tf.run("", "plan", "-detailed-exitcode")
	tf.run("", "plan", "-invoke=action.scion_project_settings_set.change")
	mu.Lock()
	writesBeforeInvoke := len(writes)
	mu.Unlock()
	if writesBeforeInvoke != 0 {
		t.Fatal("data source or plan triggered a write")
	}
	tf.run("", "apply", "-auto-approve", "-invoke=action.scion_project_settings_set.change")
	tf.run("Project settings revision changed", "apply", "-auto-approve", "-invoke=action.scion_project_settings_set.change")
	tf.config(base + strings.Replace(actions, "= true", "= false", 1))
	tf.run("Invalid messaging policy update", "apply", "-auto-approve", "-invoke=action.scion_project_messaging_policy_set.change")
	tf.config(base + actions)
	mu.Lock()
	deny = true
	mu.Unlock()
	tf.run("HTTP 403", "apply", "-auto-approve", "-invoke=action.scion_project_messaging_policy_set.change")
	mu.Lock()
	deny = false
	mu.Unlock()
	tf.run("", "apply", "-auto-approve", "-invoke=action.scion_project_messaging_policy_set.change")
	tf.run("", "apply", "-refresh-only", "-auto-approve")
	outputs = readSettingsOutputs(t, tf)
	telemetry = outputs["settings"].(map[string]any)["telemetry_enabled"].(map[string]any)
	turns = outputs["settings"].(map[string]any)["default_max_turns"].(map[string]any)
	if telemetry["stored_value"] != "false" || telemetry["effective"] != "true" || turns["project_value"] != "0" ||
		outputs["effective_inbound"] != "none" || outputs["inbound"] != "any" {
		t.Fatal("refresh did not observe the selected singleton changes")
	}
	tf.run("", "destroy", "-auto-approve")
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(writes, []string{"settings", "messaging-policy", "messaging-policy"}) {
		t.Fatalf("unexpected writes: %v", writes)
	}
}

func readSettingsOutputs(t *testing.T, tf terraformFixture) map[string]any {
	t.Helper()
	var raw map[string]struct {
		Value any `json:"value"`
	}
	if err := json.Unmarshal([]byte(tf.run("", "output", "-json")), &raw); err != nil {
		t.Fatal(err)
	}
	outputs := make(map[string]any, len(raw))
	for key, output := range raw {
		outputs[key] = output.Value
	}
	return outputs
}
