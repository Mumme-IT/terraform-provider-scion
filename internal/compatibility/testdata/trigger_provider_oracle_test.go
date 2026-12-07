package provider_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	scion "github.com/Mumme-IT/scion-terraform-provider/internal/provider"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/trigger"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const (
	projectID = "628217eb-77ca-4563-8576-5e39e8cd399e"
	triggerID = "45ed75ac-4593-4f4b-938b-6307a0e12d3a"
)

// TestU01StateRoundTrip drives the actual Terraform protocol with a synthetic
// pre-G06 schema-v0 fixture. It does not configure a client or refresh a Hub.
func TestU01StateRoundTrip(t *testing.T) {
	server := providerserver.NewProtocol6(scion.New("u01")())()
	schema := triggerSchema(t, server)
	if schema.Version != 0 {
		t.Fatalf("want schema version 0, got %d", schema.Version)
	}
	state := stateObject(t, priorState(t, server), schema.ValueType())
	assertIdentity(t, state)
	actions := as[[]tftypes.Value](t, state["actions"])
	if len(actions) != 2 || field(t, actions[0], "template") != "pr-review" || field(t, actions[1], "template") != "audit" {
		t.Fatal("state did not preserve the action list")
	}
	match := as[map[string]tftypes.Value](t, state["match"])
	rules := as[[]tftypes.Value](t, match["rules"])
	if len(rules) != 2 || field(t, rules[0], "expr") != "event.attributes.label == 'agent:review'" ||
		field(t, rules[1], "expr") != "event.attributes.sender_type != 'Bot'" {
		t.Fatal("state did not preserve the rule list")
	}
	assertForm(t, match["form"])
	if notify, added := state["notify"]; added && !notify.IsNull() {
		t.Fatal("loading the old state created a notification policy")
	}
	if id, added := as[map[string]tftypes.Value](t, actions[0])["resolved_agent_id"]; added && !id.IsNull() {
		t.Fatal("loading the old state invented a resolved agent")
	}
}

func TestU01RefreshRetainsState(t *testing.T) {
	raw, err := os.ReadFile("trigger/testdata/read.json")
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	body["includeAgentMessages"] = true
	server, requests := importFixture(t, body)
	state := priorState(t, server)
	resp, err := server.ReadResource(t.Context(), &tfprotov6.ReadResourceRequest{
		TypeName: "scion_trigger", CurrentState: state,
	})
	if err != nil || !errorDiagnostic(resp.Diagnostics) {
		t.Fatalf("unsupported refreshed definition must fail: %v, %+v", err, resp)
	}
	typ := triggerSchema(t, server).ValueType()
	before, err := state.Unmarshal(typ)
	if err != nil {
		t.Fatal(err)
	}
	after, err := resp.NewState.Unmarshal(typ)
	if err != nil || !before.Equal(after) {
		t.Fatalf("failed refresh must preserve the prior state: %v", err)
	}
	if got := requests(); !slices.Equal(got, []string{"GET /api/v1/projects/" + projectID + "/triggers/" + triggerID}) {
		t.Fatalf("unexpected refresh requests: %v", got)
	}
}

func priorState(t *testing.T, server tfprotov6.ProviderServer) *tfprotov6.DynamicValue {
	t.Helper()
	raw, err := os.ReadFile(os.Getenv("SCION_U01_STATE_FIXTURE"))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.UpgradeResourceState(t.Context(), &tfprotov6.UpgradeResourceStateRequest{
		TypeName: "scion_trigger", Version: 0, RawState: &tfprotov6.RawState{JSON: raw},
	})
	if err != nil || len(resp.Diagnostics) != 0 {
		t.Fatalf("cannot read schema-v0 state: %v, %+v", err, resp)
	}
	return resp.UpgradedState
}

func TestU01ComparisonWriteResponse(t *testing.T) {
	raw, err := os.ReadFile("trigger/testdata/read.json")
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if _, err := trigger.DecodeResponse(raw, `"3"`, projectID, triggerID); err != nil {
		t.Fatal(err)
	}
	body["warnings"] = []map[string]any{{"slot": "match", "element": 1, "code": "dyn_on_declared_object", "message": "fixture warning"}}
	response, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := trigger.DecodeResponse(response, `"3"`, projectID, triggerID); err == nil {
		t.Fatal("baseline decoder falsely confirmed the comparison response")
	}
}

func TestU01ImportBoundary(t *testing.T) {
	raw, err := os.ReadFile("trigger/testdata/read.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		edit  func(map[string]any)
		kinds []string
	}{
		{name: "canonical paused definition in both pins", kinds: []string{"dispatch_agent"}},
		{name: "baseline G06 ordered actions", kinds: []string{"dispatch_agent", "message", "github.comment", "exec"}, edit: func(row map[string]any) {
			actions := row["actions"].([]any)
			row["actions"] = append(actions,
				map[string]any{"type": "message", "agentName": "fixture-agent", "message": "Fixture message", "offline": "queue", "queueTtlSeconds": 86400},
				map[string]any{"type": "github.comment", "body": "Fixture comment", "target": "event"},
				map[string]any{"type": "exec", "agentName": "fixture-agent", "command": []string{"true"}})
			delete(row, "action")
			row["notify"] = map[string]any{"userNotice": true}
		}},
		{name: "scalar mirrors only", edit: func(row map[string]any) {
			delete(row, "actions")
			delete(row["match"].(map[string]any), "rules")
		}},
		{name: "comparison includeAgentMessages", edit: func(row map[string]any) {
			row["includeAgentMessages"] = true
		}},
		{name: "comparison message start", edit: func(row map[string]any) {
			row["actions"] = []map[string]any{{
				"type": "message", "agentName": "fixture-agent", "message": "Fixture message",
				"offline": "start", "template": "fixture-template",
			}}
		}},
		{name: "comparison Jira source", edit: func(row map[string]any) {
			row["source"] = map[string]any{"kind": "jira", "id": ""}
			row["match"] = map[string]any{"types": []string{"jira.issue.updated"}, "rules": []any{}}
		}},
		{name: "comparison Chat source", edit: func(row map[string]any) {
			row["source"] = map[string]any{"kind": "chat", "id": "c94dff91-9c31-400e-9222-f9aa92265261"}
			row["match"] = map[string]any{"types": []string{"chat.message.text"}, "rules": []any{}}
		}},
		{name: "redacted exec", edit: func(row map[string]any) {
			row["actions"] = []map[string]any{{
				"type": "exec", "agentName": "fixture-agent", "commandRedacted": true, "argc": 1,
			}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body map[string]any
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatal(err)
			}
			if tc.edit != nil {
				tc.edit(body)
			}
			server, requests := importFixture(t, body)
			schema := triggerSchema(t, server)
			resp, err := server.ImportResourceState(t.Context(), &tfprotov6.ImportResourceStateRequest{
				TypeName: "scion_trigger", ID: projectID + "/" + triggerID,
			})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"GET /api/v1/projects/" + projectID + "/triggers/" + triggerID}
			if tc.kinds != nil {
				want = append(want, "GET /api/v1/auth/me")
			}
			if got := requests(); !slices.Equal(got, want) {
				t.Fatalf("unexpected import requests: %v, want %v", got, want)
			}
			if tc.kinds == nil {
				if !errorDiagnostic(resp.Diagnostics) || len(resp.ImportedResources) != 0 {
					t.Fatal("an unsupported definition must not produce imported state")
				}
				return
			}
			if errorDiagnostic(resp.Diagnostics) || len(resp.ImportedResources) != 1 {
				t.Fatalf("import did not return one state: %+v", resp.Diagnostics)
			}
			imported := resp.ImportedResources[0]
			state := stateObject(t, imported.State, schema.ValueType())
			assertIdentity(t, state)
			assertForm(t, as[map[string]tftypes.Value](t, state["match"])["form"])
			actions := as[[]tftypes.Value](t, state["actions"])
			var kinds []string
			for _, action := range actions {
				kinds = append(kinds, field(t, action, "type"))
			}
			if len(tc.kinds) > 1 {
				notify := as[map[string]tftypes.Value](t, state["notify"])
				if !notify["user_notice"].Equal(tftypes.NewValue(tftypes.Bool, true)) {
					t.Fatal("import lost the notification policy")
				}
			}
			if !slices.Equal(kinds, tc.kinds) || !as[map[string]tftypes.Value](t, actions[0])["agent_role"].IsNull() {
				t.Fatal("import promoted a mirror or an observed role into configuration")
			}
			if len(imported.Private) == 0 {
				t.Fatal("import did not bind the private state to the fixture scope")
			}
			if tc.edit == nil {
				assertImportNoopPlan(t, server, schema, imported)
				if extra := requests(); len(extra) != 0 {
					t.Fatalf("planning made Hub requests: %v", extra)
				}
			}
		})
	}
}

func assertImportNoopPlan(t *testing.T, server tfprotov6.ProviderServer, schema *tfprotov6.Schema, imported *tfprotov6.ImportedResource) {
	t.Helper()
	config := &tfprotov6.DynamicValue{JSON: []byte(`{
		"project_id":"` + projectID + `", "name":"pr-review", "description":"Review requests",
		"source":{"kind":"github"}, "max_concurrent_dispatches":2,
		"match":{"types":["github.pull_request.labeled"],"rules":[{
			"dialect":"cel",
			"expr":"event.attributes.label == 'agent:review' && event.attributes.is_pull_request == 'true' && event.attributes.is_fork == 'false' && event.attributes.sender_type != 'Bot'"
		}]},
		"actions":[{"type":"dispatch_agent","template":"pr-review","task":"Review the pull request."}]
	}`)}
	plan, err := server.PlanResourceChange(t.Context(), &tfprotov6.PlanResourceChangeRequest{
		TypeName: "scion_trigger", Config: config,
		PriorState: imported.State, ProposedNewState: imported.State, PriorPrivate: imported.Private,
	})
	if err != nil || errorDiagnostic(plan.Diagnostics) {
		t.Fatalf("planning imported state: %v, %+v", err, plan)
	}
	typ := schema.ValueType()
	before, err := imported.State.Unmarshal(typ)
	if err != nil {
		t.Fatal(err)
	}
	after, err := plan.PlannedState.Unmarshal(typ)
	if err != nil || !before.Equal(after) || len(plan.RequiresReplace) != 0 {
		t.Fatalf("matching config changed the import plan: %v", err)
	}
}

func TestU01PresetCompile(t *testing.T) {
	golden, err := os.ReadFile("preset/testdata/label_added__on_pr.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"common GitHub form v1", string(golden), http.StatusOK},
		{"all applicable preset gates closed", `{"error":{"code":"not_found","message":"route not found"}}`, http.StatusNotFound},
		{"comparison GitHub disabled while Jira is enabled", `{"error":{"code":"validation_error","message":"preset validation failed","details":{"fields":[{"field":"preset","code":"unknown_preset","message":"unknown trigger preset"}]}}}`, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, requests := configureFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Preset string            `json:"preset"`
					Fields map[string]string `json:"fields"`
				}
				decoder := json.NewDecoder(r.Body)
				decoder.DisallowUnknownFields()
				if err := decoder.Decode(&body); err != nil || body.Preset != "github.label_added" ||
					len(body.Fields) != 2 || body.Fields["label"] != "agent:review" || body.Fields["on"] != "pull_request" {
					t.Error("compile did not send the requested preset and fields")
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			const name = "scion_trigger_preset"
			reg, err := server.GetProviderSchema(t.Context(), &tfprotov6.GetProviderSchemaRequest{})
			if err != nil {
				t.Fatal(err)
			}
			schema := reg.DataSourceSchemas[name]
			if schema == nil {
				t.Fatal("scion_trigger_preset is not registered")
			}
			for _, attr := range schema.Block.Attributes {
				if attr.Name == "project_id" || strings.HasPrefix(attr.Name, "suggested_action") {
					t.Fatalf("unexpected attribute in baseline preset schema: %s", attr.Name)
				}
			}
			config := &tfprotov6.DynamicValue{JSON: []byte(`{"preset":"github.label_added","fields":{
				"type":["object",{"label":"string","on":"string"}],"value":{"label":"agent:review","on":"pull_request"}
			}}`)}
			resp, err := server.ReadDataSource(t.Context(), &tfprotov6.ReadDataSourceRequest{TypeName: name, Config: config})
			if err != nil {
				t.Fatal(err)
			}
			if got := requests(); !slices.Equal(got, []string{"POST /api/v1/trigger-presets/compile"}) {
				t.Fatalf("unexpected compile requests: %v", got)
			}
			if tc.status != http.StatusOK {
				if !errorDiagnostic(resp.Diagnostics) {
					t.Fatal("compiler refusal must produce a diagnostic")
				}
				return
			}
			if errorDiagnostic(resp.Diagnostics) {
				t.Fatalf("cannot read compiled preset: %+v", resp.Diagnostics)
			}
			state := stateObject(t, resp.State, schema.ValueType())
			assertForm(t, state["form"])
			if rules := as[[]tftypes.Value](t, state["rules"]); len(rules) != 1 || field(t, rules[0], "dialect") != "cel" {
				t.Fatal("compile did not return the ordered CEL rule")
			}
		})
	}
}

type fixtureProvider struct {
	provider.Provider
	client *hub.Client
}

func (p fixtureProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	resp.ResourceData, resp.DataSourceData = p.client, p.client
}

func importFixture(t *testing.T, body map[string]any) (tfprotov6.ProviderServer, func() []string) {
	t.Helper()
	return configureFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "unexpected import method", http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/api/v1/projects/" + projectID + "/triggers/" + triggerID:
			w.Header().Set("ETag", `"3"`)
			_ = json.NewEncoder(w).Encode(body)
		case "/api/v1/auth/me":
			_, _ = io.WriteString(w, `{"id":"00495dc6-7dc1-4b35-a1d9-4ebe53c06abb","principalKind":"user","credentialKind":"interactive","credentialScope":"hub"}`)
		default:
			http.NotFound(w, r)
		}
	}))
}

func configureFixture(t *testing.T, handler http.Handler) (tfprotov6.ProviderServer, func() []string) {
	t.Helper()
	requests := make(chan string, 8)
	fixture := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case requests <- r.Method + " " + r.URL.Path:
		default:
			t.Error("too many fixture requests")
		}
		if r.Header.Get("Authorization") != "Bearer fixture-token" {
			http.Error(w, "unexpected fixture request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(fixture.Close)
	roots := x509.NewCertPool()
	roots.AddCert(fixture.Certificate())
	client, err := hub.NewWithRootCAs(fixture.URL, "fixture-token", roots)
	if err != nil {
		t.Fatal(err)
	}
	server := providerserver.NewProtocol6(fixtureProvider{Provider: scion.New("u01")(), client: client})()
	config := tfprotov6.DynamicValue{JSON: []byte(`{}`)}
	reply, err := server.ConfigureProvider(t.Context(), &tfprotov6.ConfigureProviderRequest{Config: &config})
	if err != nil || len(reply.Diagnostics) != 0 {
		t.Fatalf("configure fixture: %v, %+v", err, reply)
	}
	return server, func() []string {
		var got []string
		for len(requests) > 0 {
			got = append(got, <-requests)
		}
		return got
	}
}

func errorDiagnostic(diagnostics []*tfprotov6.Diagnostic) bool {
	return slices.ContainsFunc(diagnostics, func(d *tfprotov6.Diagnostic) bool {
		return d.Severity == tfprotov6.DiagnosticSeverityError
	})
}

func triggerSchema(t *testing.T, server tfprotov6.ProviderServer) *tfprotov6.Schema {
	t.Helper()
	reply, err := server.GetProviderSchema(t.Context(), &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	schema := reply.ResourceSchemas["scion_trigger"]
	if schema == nil {
		t.Fatal("scion_trigger is not registered")
	}
	return schema
}

func stateObject(t *testing.T, state *tfprotov6.DynamicValue, typ tftypes.Type) map[string]tftypes.Value {
	t.Helper()
	raw, err := state.Unmarshal(typ)
	if err != nil {
		t.Fatal(err)
	}
	return as[map[string]tftypes.Value](t, raw)
}

func assertIdentity(t *testing.T, state map[string]tftypes.Value) {
	t.Helper()
	if as[string](t, state["project_id"]) != projectID || as[string](t, state["id"]) != triggerID ||
		as[string](t, state["status"]) != "paused" || as[string](t, state["status_reason"]) != "source_deleted" ||
		!state["authorization_revision"].Equal(tftypes.NewValue(tftypes.Number, 3)) {
		t.Fatal("state did not preserve identity, pause, or revision")
	}
}

func assertForm(t *testing.T, form tftypes.Value) {
	t.Helper()
	attrs := as[map[string]tftypes.Value](t, form)
	fields := as[map[string]tftypes.Value](t, attrs["fields"])
	if as[string](t, attrs["preset"]) != "github.label_added" ||
		!attrs["version"].Equal(tftypes.NewValue(tftypes.Number, 1)) ||
		as[string](t, fields["label"]) != "agent:review" || !fields["allow_bots"].Equal(tftypes.NewValue(tftypes.Bool, false)) {
		t.Fatal("state did not preserve the typed preset form")
	}
}

func field(t *testing.T, object tftypes.Value, name string) string {
	t.Helper()
	return as[string](t, as[map[string]tftypes.Value](t, object)[name])
}

func as[T any](t *testing.T, raw tftypes.Value) T {
	t.Helper()
	var value T
	if err := raw.As(&value); err != nil {
		t.Fatal(err)
	}
	return value
}
