package trigger

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

const (
	fixtureProject = "628217eb-77ca-4563-8576-5e39e8cd399e"
	fixtureTrigger = "45ed75ac-4593-4f4b-938b-6307a0e12d3a"
)

func TestCreateWire(t *testing.T) {
	body, err := EncodeCreate(Definition{
		Name:   "pr-review",
		Source: Source{Kind: "github"},
		Match: Match{
			Types: []string{"github.pull_request.labeled", "github.issues.labeled"},
			Rules: []Rule{
				{Dialect: "cel", Expr: "event.attributes.label == 'agent:review'"},
				{Dialect: "cel", Expr: "'sender_id' in event.attributes"},
			},
		},
		Actions: []Action{
			{Type: "dispatch_agent", Template: "pr-review", Task: "Review the pull request."},
			{Type: "dispatch_agent", Template: "record-review", Task: "Record the review.", GitHubToken: "user_preferred", AgentRole: "readonly"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, body, readFixture(t, "create.json"))
}

func TestCreateDispatchTemplating(t *testing.T) {
	raw := readFixture(t, "read.json")
	prior, err := DecodeResponse(raw, `"3"`, fixtureProject, fixtureTrigger)
	if err != nil {
		t.Fatal(err)
	}
	def := prior.Definition
	def.Actions[0].Task = "Print the literal $${event.type}."
	body, err := EncodeCreate(def)
	if err != nil || !bytes.Contains(body, []byte(def.Actions[0].Task)) {
		t.Fatalf("escaped literal was not preserved: %s, %v", body, err)
	}
	def.Actions[0].Task = "Print ${event.type}."
	body, err = EncodeCreate(def)
	if err != nil || !bytes.Contains(body, []byte(def.Actions[0].Task)) {
		t.Fatalf("task placeholder was not preserved: %s, %v", body, err)
	}
	def.Actions[0].Template = "${event.type}"
	if body, err := EncodeCreate(def); err == nil || body != nil {
		t.Fatalf("accepted interpolated template: %s", body)
	}
}

func TestReadWire(t *testing.T) {
	raw := readFixture(t, "read.json")
	// Deliberately make the scalar mirrors disagree. The pinned array-backed
	// definition is authoritative; mirrors are not additional definitions.
	raw = []byte(strings.Replace(string(raw), `"dialect": "cel",`+"\n", `"dialect": "future",`+"\n", 1))
	raw = []byte(strings.Replace(string(raw), `"action": {`, `"action": {"unexpectedMirrorField":true,`, 1))
	got, err := DecodeResponse(raw, `"3"`, fixtureProject, fixtureTrigger)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != fixtureTrigger || got.ProjectID != fixtureProject || got.Revision != 3 ||
		got.Status != "paused" || got.StatusReason != "source_deleted" {
		t.Fatalf("unexpected identity or observations: %+v", got)
	}
	def := got.Definition
	if def.Source.ID != "" || def.Subject.Mode != "new" || len(def.Match.Rules) != 1 ||
		len(def.Match.Form) == 0 || len(def.Actions) != 1 || def.Actions[0].AgentRole != "" {
		t.Fatalf("unexpected configuration: %+v", def)
	}
	wantRoles := []ActionRole{{Stored: "baseline", Source: "installation_default", Effective: "readonly"}}
	if !reflect.DeepEqual(got.ActionRoles, wantRoles) {
		t.Fatalf("unexpected role observations: %+v", got.ActionRoles)
	}
}

func TestReadKeepsOrderedActionsAndExplicitRole(t *testing.T) {
	raw := readFixture(t, "read.json")
	raw = bytes.Replace(raw, []byte(`"actions": [{`), []byte(`"actions": [{
		"type":"dispatch_agent","template":"prepare-review","githubToken":"installation",
		"agentRole":"none","agentRoleSource":"explicit","effectiveAgentRole":"none"
	}, {`), 1)
	got, err := DecodeResponse(raw, `"3"`, fixtureProject, fixtureTrigger)
	if err != nil {
		t.Fatal(err)
	}
	actions := got.Definition.Actions
	if len(actions) != 2 || actions[0].Template != "prepare-review" || actions[0].AgentRole != "none" ||
		actions[1].Template != "pr-review" || actions[1].AgentRole != "" {
		t.Fatalf("unexpected action order or configured roles: %+v", actions)
	}
}

func TestReadRejectsUnsupportedDefinition(t *testing.T) {
	raw := string(readFixture(t, "read.json"))
	for _, test := range []struct {
		name        string
		old         string
		replacement string
	}{
		{"wrong project", fixtureProject, "76e9362b-ff0a-445b-bfe6-eb8fb90f080f"},
		{"wrong trigger", fixtureTrigger, "76e9362b-ff0a-445b-bfe6-eb8fb90f080f"},
		{"nonempty definition source ID", `"id": ""`, `"id": "123456"`},
		{"missing definition source ID", `"kind": "github", "id": ""`, `"kind": "github"`},
		{"corrupt rules", `"match": {`, `"match": {"rulesBroken":true,`},
		{"corrupt actions", `"actions":`, `"actionsBroken":true,"actions":`},
		{"unsupported rule dialect", `{"dialect": "cel", "expr":`, `{"dialect": "future", "expr":`},
		{"unsupported action type", `"actions": [{
    "type": "dispatch_agent"`, `"actions": [{"type": "future"`},
		{"unsupported action field", `"actions": [{`, `"actions": [{"futureField":"unrepresented",`},
		{"command is redacted", `"actions": [{`, `"actions": [{"commandRedacted":true,`},
		{"unrecognized role source", `"agentRoleSource": "installation_default", "effectiveAgentRole": "readonly"
  }],`, `"agentRoleSource": "future", "effectiveAgentRole": "readonly"
  }],`},
		{"duplicate role field", `"actions": [{`, `"actions": [{"agentRole":"full",`},
		{"unsupported form version", `"version": 1`, `"version": 2`},
		{"invalid form boolean", `"allow_bots": false`, `"allow_bots": "false"`},
		{"unsupported subject", `"subject": {"dialect": "cel", "mode": "new"}`, `"subject": {"mode": "future"}`},
		{"unsupported status", `"status": "paused"`, `"status": "future"`},
		{"unsupported status reason", `"statusReason": "source_deleted"`, `"statusReason": "future"`},
		{"wrong revision", `"authorizationRevision": 3`, `"authorizationRevision": 4`},
	} {
		t.Run(test.name, func(t *testing.T) {
			changed := strings.Replace(raw, test.old, test.replacement, 1)
			if changed == raw {
				t.Fatal("fixture did not contain replacement target")
			}
			if _, err := DecodeResponse([]byte(changed), `"3"`, fixtureProject, fixtureTrigger); err == nil {
				t.Fatal("unsupported or corrupt trigger was accepted")
			}
		})
	}
}

func TestReadRejectsScalarOnlyResponse(t *testing.T) {
	raw := readFixture(t, "read.json")
	for _, field := range []string{"actions", "match.rules"} {
		t.Run(field, func(t *testing.T) {
			var obj map[string]any
			if err := json.Unmarshal(raw, &obj); err != nil {
				t.Fatal(err)
			}
			if field == "actions" {
				delete(obj, "actions")
			} else {
				delete(obj["match"].(map[string]any), "rules")
			}
			body, err := json.Marshal(obj)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := DecodeResponse(body, `"3"`, fixtureProject, fixtureTrigger); err == nil {
				t.Fatal("accepted scalar mirror instead of the canonical list")
			}
		})
	}
}

func TestPatchWire(t *testing.T) {
	raw := readFixture(t, "read.json")
	prior, err := DecodeResponse(raw, `"3"`, fixtureProject, fixtureTrigger)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("unchanged", func(t *testing.T) {
		body, err := EncodePatch(prior, prior.Definition)
		if err != nil || body != nil {
			t.Fatalf("got %s, %v; want no PATCH", body, err)
		}
	})
	t.Run("type order does not cause a PATCH", func(t *testing.T) {
		before := prior
		before.Definition.Match.Types = []string{"github.pull_request.labeled", "github.issues.labeled"}
		desired := before.Definition
		desired.Match.Types = []string{"github.issues.labeled", "github.pull_request.labeled"}
		body, err := EncodePatch(before, desired)
		if err != nil || body != nil {
			t.Fatalf("got %s, %v; want no PATCH", body, err)
		}
	})
	t.Run("status and effective role are observation only", func(t *testing.T) {
		active := strings.Replace(string(raw), `"status": "paused"`, `"status": "active"`, 1)
		active = strings.Replace(active, `"statusReason": "source_deleted"`, `"statusReason": ""`, 1)
		active = strings.ReplaceAll(active, `"effectiveAgentRole": "readonly"`, `"effectiveAgentRole": "baseline"`)
		previous, err := DecodeResponse([]byte(active), `"3"`, fixtureProject, "")
		if err != nil {
			t.Fatal(err)
		}
		body, err := EncodePatch(prior, previous.Definition)
		if err != nil || body != nil {
			t.Fatalf("got %s, %v; want no PATCH", body, err)
		}
	})
	t.Run("metadata does not echo form or actions", func(t *testing.T) {
		desired := prior.Definition
		desired.Description = ""
		desired.MaxConcurrentDispatches = 0
		body, err := EncodePatch(prior, desired)
		if err != nil {
			t.Fatal(err)
		}
		assertJSON(t, body, readFixture(t, "patch-metadata.json"))
	})
	t.Run("rules replace ordered list and omit stale form", func(t *testing.T) {
		desired := prior.Definition
		desired.Match.Rules = []Rule{
			{Dialect: "cel", Expr: "'sender_id' in event.attributes"},
			{Dialect: "cel", Expr: "event.attributes.label == 'agent:review'"},
		}
		desired.Match.Form = nil
		body, err := EncodePatch(prior, desired)
		if err != nil {
			t.Fatal(err)
		}
		assertJSON(t, body, readFixture(t, "patch-rules.json"))
	})
	t.Run("all rules can be removed explicitly", func(t *testing.T) {
		desired := prior.Definition
		desired.Match.Rules = nil
		desired.Match.Form = nil
		body, err := EncodePatch(prior, desired)
		if err != nil {
			t.Fatal(err)
		}
		assertJSON(t, body, []byte(`{"match":{"rules":[]},"expectedRevision":3}`))
	})
	t.Run("form alone clears with null", func(t *testing.T) {
		desired := prior.Definition
		desired.Match.Form = nil
		body, err := EncodePatch(prior, desired)
		if err != nil {
			t.Fatal(err)
		}
		assertJSON(t, body, []byte(`{"match":{"form":null},"expectedRevision":3}`))
	})
	t.Run("zero revision cannot use If-Match", func(t *testing.T) {
		raw := []byte(strings.Replace(string(raw), `"authorizationRevision": 3`, `"authorizationRevision": 0`, 1))
		legacy, err := DecodeResponse(raw, `"0"`, fixtureProject, fixtureTrigger)
		if err != nil {
			t.Fatal(err)
		}
		desired := legacy.Definition
		desired.Description = "Updated description"
		body, err := EncodePatch(legacy, desired)
		if err != nil {
			t.Fatal(err)
		}
		assertJSON(t, body, []byte(`{"description":"Updated description","expectedRevision":0}`))
	})
	t.Run("action edit echoes stored default only to preserve it", func(t *testing.T) {
		desired := prior.Definition
		desired.Actions = append([]Action(nil), desired.Actions...)
		desired.Actions[0].Task = "Review the updated pull request."
		body, err := EncodePatch(prior, desired)
		if err != nil {
			t.Fatal(err)
		}
		assertJSON(t, body, []byte(`{
		  "actions":[{"type":"dispatch_agent","template":"pr-review","task":"Review the updated pull request.","githubToken":"installation","agentRole":"baseline"}],
		  "expectedRevision":3
		}`))
	})
	t.Run("stored default cannot be set explicitly by echo", func(t *testing.T) {
		desired := prior.Definition
		desired.Actions = append([]Action(nil), desired.Actions...)
		desired.Actions[0].AgentRole = "baseline"
		body, err := EncodePatch(prior, desired)
		if err == nil || body != nil {
			t.Fatalf("got %s, %v; want an unrepresentable transition error", body, err)
		}
	})
	t.Run("changing token re-resolves a paired default", func(t *testing.T) {
		desired := prior.Definition
		desired.Actions = append([]Action(nil), desired.Actions...)
		desired.Actions[0].GitHubToken = "user_preferred"
		body, err := EncodePatch(prior, desired)
		if err != nil {
			t.Fatal(err)
		}
		assertJSON(t, body, []byte(`{
		  "actions":[{"type":"dispatch_agent","template":"pr-review","task":"Review the pull request.","githubToken":"user_preferred","agentRole":"baseline"}],
		  "expectedRevision":3
		}`))
	})
	t.Run("action count change cannot silently resolve a default", func(t *testing.T) {
		desired := prior.Definition
		desired.Actions = append(desired.Actions, Action{
			Type: "dispatch_agent", Template: "record-review", Task: "Record the review.", AgentRole: "readonly",
		})
		body, err := EncodePatch(prior, desired)
		if err == nil || body != nil {
			t.Fatalf("got %s, %v; want an unrepresentable transition error", body, err)
		}
		desired.Actions[0].AgentRole = "baseline"
		body, err = EncodePatch(prior, desired)
		if err != nil {
			t.Fatal(err)
		}
		assertJSON(t, body, []byte(`{
		  "actions":[
		    {"type":"dispatch_agent","template":"pr-review","task":"Review the pull request.","githubToken":"installation","agentRole":"baseline"},
		    {"type":"dispatch_agent","template":"record-review","task":"Record the review.","githubToken":"installation","agentRole":"readonly"}
		  ],
		  "expectedRevision":3
		}`))
	})
}

func TestImportID(t *testing.T) {
	project, id, err := ParseImportID(fixtureProject + "/" + fixtureTrigger)
	if err != nil || project != fixtureProject || id != fixtureTrigger {
		t.Fatalf("got %q/%q, %v", project, id, err)
	}
	for _, invalid := range []string{
		fixtureTrigger, fixtureProject + "__slug/" + fixtureTrigger,
		fixtureProject + "/" + strings.ToUpper(fixtureTrigger),
		fixtureProject + "/" + fixtureTrigger + "/",
	} {
		if _, _, err := ParseImportID(invalid); err == nil {
			t.Fatalf("accepted invalid import ID %q", invalid)
		}
	}
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func assertJSON(t *testing.T, got, want []byte) {
	t.Helper()
	var gotValue, wantValue any
	if err := json.Unmarshal(got, &gotValue); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(want, &wantValue); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotValue, wantValue) {
		t.Fatalf("got %s\nwant %s", got, want)
	}
}
