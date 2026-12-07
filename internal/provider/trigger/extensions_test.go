package trigger

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/triggerextensions"
)

func TestExtendedTriggerWire(t *testing.T) {
	raw := readFixture(t, "read.json")
	var row map[string]json.RawMessage
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatal(err)
	}
	row["actions"] = json.RawMessage(`[
		{"type":"message","agentId":"c94dff91-9c31-400e-9222-f9aa92265261","agentName":"existing-agent","message":"Review requested","offline":"queue","queueTtlSeconds":86400},
		{"type":"github.comment","body":"Review requested","target":"event"},
		{"type":"dispatch_agent","template":"pr-review","branch":"main","labels":{"review":"requested"},"ackComment":{"body":"Review queued"},"githubToken":"installation","agentRole":"baseline","agentRoleSource":"installation_default"},
		{"type":"exec","agentId":"c94dff91-9c31-400e-9222-f9aa92265261","command":["true"]}]`)
	row["subject"] = json.RawMessage(`{"mode":"skip","dialect":"cel","expr":"'review'","coalesce_window":"2m0s"}`)
	row["notify"] = json.RawMessage(`{"onOutcomes":["failed","refused","expired"],"userNotice":true}`)
	decode := func() (Snapshot, error) {
		data, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		return DecodeResponse(data, `"3"`, fixtureProject, fixtureTrigger)
	}
	prior, err := decode()
	if err != nil {
		t.Fatal(err)
	}
	desired := prior.Definition
	desired.Description = "Review notices"
	body, err := EncodePatch(prior, desired)
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, body, []byte(`{"description":"Review notices","expectedRevision":3}`))

	desired.Subject = Subject{Mode: "new"}
	disabled := false
	desired.Notify = &triggerextensions.Notify{UserNotice: &disabled}
	body, err = EncodePatch(prior, desired)
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, body, []byte(`{"description":"Review notices","subject":{"mode":"new","expr":"","coalesce_window":""},"notify":{"userNotice":false},"expectedRevision":3}`))

	desired = prior.Definition
	prior.ObservedUntrustedVars[0] = []string{"event.payload.note"}
	desired.Actions = append([]Action(nil), desired.Actions...)
	desired.Actions[0], desired.Actions[1] = desired.Actions[1], desired.Actions[0]
	body, err = EncodePatch(prior, desired)
	if err != nil {
		t.Fatal(err)
	}
	var reordered struct {
		Actions []Action `json:"actions"`
	}
	if err := json.Unmarshal(body, &reordered); err != nil {
		t.Fatal(err)
	}
	if reorder := reordered.Actions; len(reorder) != 4 ||
		reorder[0].Type != "github.comment" || reorder[1].Type != "message" ||
		reorder[1].UntrustedVars == nil || fmt.Sprint(*reorder[1].UntrustedVars) != "[event.payload.note]" ||
		reorder[2].AgentRole != "baseline" || reorder[3].Type != "exec" {
		t.Fatal("patch lost action order or failed to preserve the stored dispatch role")
	}

	row["actions"] = json.RawMessage(`[{"type":"exec","agentName":"existing-agent","commandRedacted":true,"argc":1}]`)
	if _, err := decode(); !errors.Is(err, triggerextensions.ErrRedactedAction) {
		t.Fatalf("want redacted action error, got %v", err)
	}
}

func TestTerraformExtendedTriggerContract(t *testing.T) {
	fixture := &fixtureHub{}
	const agentID = "c94dff91-9c31-400e-9222-f9aa92265261"
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost && r.Method != http.MethodPatch {
			fixture.ServeHTTP(w, r)
			return
		}
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		var submitted map[string]any
		if err := json.NewDecoder(r.Body).Decode(&submitted); err != nil {
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		fixture.writes = append(fixture.writes, r.Method)
		fixture.bodies = append(fixture.bodies, submitted)
		code := http.StatusOK
		if r.Method == http.MethodPost {
			code = http.StatusCreated
			fixture.row = copyMap(submitted)
			fixture.row["id"], fixture.row["projectId"], fixture.row["status"] = triggerID, projectID, "active"
			fixture.row["authorizationRevision"] = float64(0)
			for _, entry := range fixture.row["actions"].([]any) {
				action := entry.(map[string]any)
				switch action["type"] {
				case "message", "exec":
					action["agentId"], action["agentName"] = agentID, "existing-agent"
				case "dispatch_agent":
					action["agentRole"], action["agentRoleSource"], action["effectiveAgentRole"] = "baseline", "installation_default", "readonly"
				}
				if list, ok := action["untrustedVars"].([]any); ok && len(list) == 0 {
					delete(action, "untrustedVars")
				}
			}
			subject := fixture.row["subject"].(map[string]any)
			subject["coalesce_window"] = "2m0s"
			notify := fixture.row["notify"].(map[string]any)
			notify["agentId"], notify["agentName"] = agentID, "existing-agent"
		} else {
			if submitted["expectedRevision"] != fixture.row["authorizationRevision"] {
				http.Error(w, "bad fixture revision", http.StatusConflict)
				return
			}
			if len(submitted) != 2 || submitted["description"] == nil {
				http.Error(w, "expected metadata-only update", http.StatusBadRequest)
				return
			}
			fixture.row["description"] = submitted["description"]
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"0"`)
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(fixture.row)
	})
	command, writeConfig := startTerraformFixture(t, handler)
	config := `
terraform {
  required_providers {
    scion = { source = "local/scion" }
  }
}
resource "scion_trigger" "review" {
  project_id = "` + projectID + `"
  name       = "pr-review"
  source     = { kind = "github" }
  match = {
    types = ["github.pull_request.opened"]
    rules = [{ dialect = "cel", expr = "event.attributes.is_fork == 'false'" }]
    form = { preset = "github.pr_opened", version = 1, fields = {
      base_branches = ["main"], allowed_associations = ["OWNER", "MEMBER", "COLLABORATOR"],
      include_drafts = false, include_forks = false, allow_bots = false, subject_mode = "skip"
    } }
  }
  subject = { mode = "skip", coalesce_window = "2m", expr = "'review'" }
  notify  = { agent_name = "existing-agent", on_outcomes = [] }
  actions = [
    { type = "message", agent_name = "existing-agent", message = "Review requested", offline = "queue", untrusted_vars = [], plain = false },
    { type = "github.comment", body = "Review requested" },
    { type = "dispatch_agent", template = "pr-review", branch = "main", labels = { review = "requested" }, ack_comment = { body = "Review queued" } },
    { type = "exec", agent_id = "` + agentID + `", command = ["true"], context_attributes = ["review"] },
  ]
}
`
	writeConfig(config)
	command.ok("validate")
	command.ok("apply", "-auto-approve")
	command.ok("plan", "-detailed-exitcode")

	config = strings.Replace(config, `name       = "pr-review"`, "name = \"pr-review\"\n  description = \"Only metadata\"", 1)
	writeConfig(config)
	command.ok("apply", "-auto-approve")
	command.ok("plan", "-detailed-exitcode")

	fixture.mu.Lock()
	if fmt.Sprint(fixture.writes) != "[POST PATCH]" {
		t.Errorf("unexpected definition mutations: %v", fixture.writes)
	}
	post := fixture.bodies[0]
	actions := post["actions"].([]any)
	var order []string
	for _, action := range actions {
		order = append(order, action.(map[string]any)["type"].(string))
	}
	if fmt.Sprint(order) != "[message github.comment dispatch_agent exec]" {
		t.Errorf("unexpected action order: %v", order)
	}
	if action := actions[0].(map[string]any); action["queueTtlSeconds"] != float64(86400) || action["untrustedVars"] == nil {
		t.Errorf("queue default or explicit opt-in omission was lost")
	}
	if action := actions[2].(map[string]any); action["githubToken"] != "installation" || action["agentRole"] != nil {
		t.Errorf("credential default or author role was changed")
	}
	if notify := post["notify"].(map[string]any); notify["userNotice"] != true ||
		fmt.Sprint(notify["onOutcomes"]) != "[failed refused expired]" {
		t.Errorf("notification defaults were lost")
	}
	exec := fixture.row["actions"].([]any)[3].(map[string]any)
	delete(exec, "command")
	exec["commandRedacted"], exec["argc"] = true, 1
	fixture.mu.Unlock()

	writeConfig(strings.Replace(config, "Only metadata", "Must not write", 1))
	for _, args := range [][]string{{"apply", "-auto-approve"}, {"apply", "-auto-approve", "-refresh=false"}} {
		out, err := command.run(args...)
		if err == nil || !strings.Contains(out, "Hub did not disclose the complete trigger action") {
			t.Fatalf("redacted action did not block Terraform %v: %v\n%s", args, err, out)
		}
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fmt.Sprint(fixture.writes) != "[POST PATCH]" {
		t.Fatalf("attempted mutation after redaction: %v", fixture.writes)
	}
}
