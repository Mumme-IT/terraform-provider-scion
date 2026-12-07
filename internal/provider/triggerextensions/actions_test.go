package triggerextensions_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/triggerextensions"
)

func TestCanonicalActionsAndRedactedExec(t *testing.T) {
	raw := json.RawMessage(`{"action":{"type":"message","message":"legacy mirror"},"actions":[{"type":"message","agentId":"agent-1","message":"first"},{"type":"exec","agentId":"agent-1","command":["true"]},{"type":"message","agentId":"agent-1","message":"last"}]}`)
	actions, err := triggerextensions.DecodeActions(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(actions) != 3 || actions[0].Request.Message != "first" ||
		actions[1].Request.Type != "exec" || actions[2].Request.Message != "last" {
		t.Fatalf("Unexpected actions: %#v", actions)
	}

	raw = fixture(t, "actions_redacted_exec.json")
	actions, err = triggerextensions.DecodeActions(raw)
	if !errors.Is(err, triggerextensions.ErrRedactedAction) || actions != nil {
		t.Fatalf("Redacted list must not yield writable actions: %#v, %v", actions, err)
	}
	if strings.Contains(err.Error(), "8894cdad26ef") {
		t.Fatal("Diagnostic exposed a redacted command digest")
	}
}

func TestDeclarativeMessageAndExecRoundTrip(t *testing.T) {
	raw := fixture(t, "actions_messages_and_exec.json")
	actions, err := triggerextensions.DecodeActions(raw)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := triggerextensions.EncodeActions([]triggerextensions.Action{actions[1].Request, actions[0].Request})
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, encoded, `[
		{"type":"exec","agentId":"agent-1","agentName":"lead","command":["true"],"timeoutSeconds":15,"contextAttributes":["action"]},
		{"type":"message","agentId":"agent-1","agentName":"lead","message":"notify"}
	]`)
}

func TestLegacyGitHubCommentUsesCanonicalArrayOnWrite(t *testing.T) {
	actions, err := triggerextensions.DecodeActions(fixture(t, "legacy_github_comment.json"))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := triggerextensions.EncodeActions([]triggerextensions.Action{actions[0].Request})
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, encoded, `[{"type":"github.comment","body":"Thanks for opening this issue!","target":"event"}]`)
}

func TestDispatchReadbackDoesNotWriteAuthorityObservations(t *testing.T) {
	actions, err := triggerextensions.DecodeActions(fixture(t, "actions_dispatch_authority.json"))
	if err != nil {
		t.Fatal(err)
	}
	defaulted := actions[0]
	if defaulted.StoredAgentRole != "baseline" || defaulted.AgentRoleSource != "installation_default" ||
		defaulted.EffectiveAgentRole != "readonly" || defaulted.Request.AgentRole != "" {
		t.Fatal("Stored, effective, and explicit role values were not kept separate")
	}
	encoded, err := triggerextensions.EncodeActions([]triggerextensions.Action{defaulted.Request, actions[1].Request})
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, encoded, `[
		{"type":"dispatch_agent","agentName":"pr-review","template":"code-reviewer","task":"Review opened PR","branch":"main",
		 "labels":{"category":"review"},"nameConflict":"skip","githubToken":"installation","reuseMessage":"Review updated PR",
		 "ackComment":{"body":"Started **${result.agent_name}**."},"untrustedVars":["event.attributes.title"]},
		{"type":"dispatch_agent","template":"default","task":"Open a draft review","githubToken":"user_preferred","agentRole":"none","noAuth":true}
	]`)
}

func TestActionCountAndUnknownFields(t *testing.T) {
	message := triggerextensions.Action{Type: "message", AgentID: "agent-1", Message: "notify"}
	encoded, err := triggerextensions.EncodeActions(slices.Repeat([]triggerextensions.Action{message}, 8))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := triggerextensions.DecodeActions(json.RawMessage(`{"actions":` + string(encoded) + `}`)); err != nil || len(got) != 8 {
		t.Fatalf("Eight actions must round trip: %d, %v", len(got), err)
	}
	if _, err := triggerextensions.EncodeActions(slices.Repeat([]triggerextensions.Action{message}, 9)); err == nil {
		t.Fatal("Accepted nine actions")
	}
	for _, invalid := range []string{
		`{"actions":[],"action":{"type":"message","agentId":"agent-1","message":"legacy"}}`,
		`{"actions":null,"action":{"type":"message","agentId":"agent-1","message":"legacy"}}`,
		`{"actionsBroken":true,"actions":[{"type":"message","agentId":"agent-1","message":"notify"}]}`,
		`{"actions":[{"type":"message","agentId":"agent-1","message":"notify","futureField":true}]}`,
		`{"actions":[{"type":"future_action","task":"notify"}]}`,
		`{"actions":[{"type":"exec","agentId":"agent-1","argc":1}]}`,
		`{"actions":[{"type":"exec","agentId":"agent-1"}]}`,
		`{"actions":[{"type":"dispatch_agent","agentRoleSource":"future_authority"}]}`,
	} {
		if got, err := triggerextensions.DecodeActions(json.RawMessage(invalid)); err == nil || got != nil {
			t.Errorf("Accepted incomplete or unsupported response %s", invalid)
		}
	}
}

func TestActionRestrictionsAndExplicitEmptyOptIn(t *testing.T) {
	message := triggerextensions.Action{
		Type: "message", AgentName: "lead", Message: "Handle /review", Wake: true,
		Offline: "queue", QueueTTLSeconds: 86400, UntrustedVars: &[]string{},
	}
	encoded, err := triggerextensions.EncodeActions([]triggerextensions.Action{message})
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, encoded, `[{"type":"message","agentName":"lead","message":"Handle /review","wake":true,"offline":"queue","queueTtlSeconds":86400,"untrustedVars":[]}]`)
	exec := triggerextensions.Action{Type: "exec", AgentID: "agent-1", Command: []string{"true"}, Wake: true}
	if _, err = triggerextensions.EncodeActions([]triggerextensions.Action{exec}); err == nil {
		t.Fatal("Accepted wake on exec")
	}
	if err = triggerextensions.ValidateActionContext([]triggerextensions.Action{exec}, "webhook", nil, "reuse"); err == nil {
		t.Fatal("Accepted subject reuse on exec")
	}
	comment := triggerextensions.Action{Type: "github.comment", Body: "Thanks!", ReplyInThread: true}
	types := []string{"github.pull_request_review_comment.created"}
	if err = triggerextensions.ValidateActionContext([]triggerextensions.Action{comment}, "github", types, "new"); err != nil {
		t.Fatal(err)
	}
	if err = triggerextensions.ValidateActionContext([]triggerextensions.Action{comment}, "webhook", types, "new"); err == nil {
		t.Fatal("Accepted comment on non-GitHub source")
	}
	types = append(types, "github.issues.opened")
	if err = triggerextensions.ValidateActionContext([]triggerextensions.Action{comment}, "github", types, "new"); err == nil {
		t.Fatal("Accepted replyInThread with a non-review event type")
	}
}

func fixture(t *testing.T, name string) json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func assertJSON(t *testing.T, got []byte, want string) {
	t.Helper()
	canonical := func(raw []byte) []byte {
		t.Helper()
		var decoded any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(decoded)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	if !bytes.Equal(canonical(got), canonical([]byte(want))) {
		t.Errorf("Unexpected JSON:\n%s\nExpected:\n%s", got, want)
	}
}
