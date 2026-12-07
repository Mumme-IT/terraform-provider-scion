package triggerrule_test

import (
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"testing"

	"github.com/GoogleCloudPlatform/scion/pkg/celengine"
	"github.com/GoogleCloudPlatform/scion/pkg/hub/hubfire"
	"github.com/GoogleCloudPlatform/scion/pkg/triggerrule"
)

// TestU01CELGoldens is loaded by a Go overlay in each pinned Scion tree.
func TestU01CELGoldens(t *testing.T) {
	version := triggerrule.Env().Version
	if strconv.Itoa(version) != os.Getenv("SCION_U01_EXPECTED_ENV") {
		t.Fatalf("unexpected Scion CEL environment: %d", version)
	}
	rules, err := triggerrule.NewDefault()
	if err != nil {
		t.Fatal(err)
	}

	// The first expression comes from the pinned github.label_added golden
	// with a synthetic label. The second is the provider's sender rule.
	prRules := []string{
		"event.attributes.label == 'agent:review' && event.attributes.is_pull_request == 'true' && event.attributes.is_fork == 'false' && event.attributes.sender_type != 'Bot'",
		"('sender_id' in event.attributes) && event.attributes.sender_id == '12345'",
	}
	for _, tc := range []struct {
		name        string
		expressions []string
		event       func(*hubfire.FireEvent)
		v2, v3      string
	}{
		{name: "PR matches", expressions: prRules, v2: "matched", v3: "matched"},
		{name: "PR different sender", expressions: prRules, event: func(ev *hubfire.FireEvent) {
			ev.Attributes["sender_id"] = "12346"
		}, v2: "false", v3: "false"},
		{name: "PR missing sender ID", expressions: prRules, event: func(ev *hubfire.FireEvent) {
			delete(ev.Attributes, "sender_id")
		}, v2: "false", v3: "false"},
		{name: "PR different delta with target still in labels", expressions: prRules, event: func(ev *hubfire.FireEvent) {
			ev.Attributes["label"] = "agent:build"
		}, v2: "false", v3: "false"},
		{name: "open nested maps", expressions: []string{
			`event.attributes["label"] == "agent:review" && "agent:review" in event.lists.labels && has(event.payload.repo)`,
		}, v2: "matched", v3: "matched"},
		{name: "root indexing", expressions: []string{`event["type"] == "github.pull_request.labeled"`}, v2: "matched", v3: "compile_error"},
		{name: "root presence", expressions: []string{`"type" in event`}, v2: "matched", v3: "compile_error"},
		{name: "root size", expressions: []string{`size(event) > 0`}, v2: "matched", v3: "compile_error"},
		{name: "root comprehension", expressions: []string{`event.exists(k, k == "type")`}, v2: "matched", v3: "compile_error"},
		{name: "unknown top-level field", expressions: []string{`event.recipient.kind == "agent"`}, v2: "failed", v3: "compile_error"},
		{name: "absent attribute without guard", expressions: []string{`event.attributes.missing == "example"`}, v2: "failed", v3: "failed"},
		{name: "non-object payload presence", expressions: []string{`has(event.payload)`}, event: func(ev *hubfire.FireEvent) {
			ev.Payload = []byte(`["example"]`)
		}, v2: "matched", v3: "false"},
		{name: "invalid payload presence", expressions: []string{`has(event.payload)`}, event: func(ev *hubfire.FireEvent) {
			ev.Payload = []byte(`{`)
		}, v2: "false", v3: "false"},
		{name: "source endpoint name", expressions: []string{`has(event.source.name)`}, event: func(ev *hubfire.FireEvent) {
			ev.SourceKind, ev.SourceID, ev.Type = "webhook", "fixture-endpoint", "webhook.test"
			ev.Attributes["endpoint_name"] = "fixture"
		}, v2: "false", v3: "matched"},
		{name: "unknown chat field", expressions: []string{`has(event.message) && event.message.bogus == "x"`}, v2: "false", v3: "compile_error"},
		{name: "typed Chat facts", expressions: []string{`has(event.message) && event.message.kind == "text"`}, event: func(ev *hubfire.FireEvent) {
			ev.SourceKind, ev.SourceID, ev.Type = "chat", "fixture-conversation", "chat.message.text"
		}, v2: "false", v3: "matched"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := hubfire.FireEvent{
				ID:         "fixture-event",
				ProjectID:  "fixture-project",
				SourceKind: "github",
				SourceID:   "42",
				Type:       "github.pull_request.labeled",
				Attributes: map[string]string{
					"label": "agent:review", "is_pull_request": "true", "is_fork": "false",
					"sender_type": "User", "sender": "fixture-user", "sender_id": "12345",
				},
				Lists:   map[string][]string{"labels": {"agent:review", "agent:build"}},
				Payload: []byte(`{"repo":"example/repo"}`),
			}
			if tc.event != nil {
				tc.event(&event)
			}
			if event.SourceKind == "chat" {
				// FactsJSON first exists in v3. JSON sets the field there and
				// leaves the v2 event untouched without a second test source.
				facts := struct{ FactsJSON []byte }{[]byte(`{"message":{"kind":"text"}}`)}
				raw, err := json.Marshal(facts)
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(raw, &event); err != nil {
					t.Fatal(err)
				}
			}
			act, err := triggerrule.NewEventActivation(event)
			if err != nil {
				t.Fatal(err)
			}
			want := tc.v2
			if version == 3 {
				want = tc.v3
			}
			assertCELGolden(t, rules, act, tc.expressions, want)
		})
	}
}

func assertCELGolden(t *testing.T, engine *triggerrule.Rules, act triggerrule.Activation, expressions []string, want string) {
	t.Helper()
	rules := make([]triggerrule.Rule, 0, len(expressions))
	for _, expr := range expressions {
		rule := triggerrule.Rule{Dialect: "cel", Expr: expr}
		if err := engine.CompileMatch(t.Context(), rule); err != nil {
			var compileErr *celengine.CompileError
			if want != "compile_error" || !errors.As(err, &compileErr) {
				t.Fatalf("unexpected compile error for %q: %v", expr, err)
			}
			return
		}
		rules = append(rules, rule)
	}
	if want == "compile_error" {
		t.Fatalf("expected a compile error for %q", expressions)
	}
	got, err := engine.MatchAll(t.Context(), celengine.CacheScope{ID: t.Name(), Revision: 1}, rules, act)
	if got.Class != want || got.Matched != (want == "matched") || (err != nil) != (want == "failed") {
		t.Fatalf("got %+v (%v); want %s", got, err, want)
	}
}
