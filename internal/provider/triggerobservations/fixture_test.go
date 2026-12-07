package triggerobservations

import (
	"context"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const (
	projectID    = "a0000000-0000-4000-8000-000000000001"
	otherProject = "a0000000-0000-4000-8000-000000000002"
	triggerID    = "b0000000-0000-4000-8000-000000000001"
	eventID      = "c0000000-0000-4000-8000-000000000001"
	eventID2     = "c0000000-0000-4000-8000-000000000002"
	fireID       = "d0000000-0000-4000-8000-000000000001"
	agentID      = "e0000000-0000-4000-8000-000000000001"
	endpointID   = "f0000000-0000-4000-8000-000000000001"
	timestamp    = "2026-03-19T14:00:00Z"
	projectPath  = "/api/v1/projects/" + projectID
	privateText  = "fixture-private-value"
)

const triggerJSON = `{"id":"` + triggerID + `","projectId":"` + projectID + `","name":"review",
	"source":{"kind":"github"},"status":"active","authorizationRevision":1,"fireCount":0,"errorCount":0,
	"createdAt":"` + timestamp + `","updatedAt":"` + timestamp + `",
	"actions":[{"type":"exec","payload":{"command":"` + privateText + `"}}],"lastFireError":"` + privateText + `"}`

func eventJSON(id string) string {
	return `{"id":"` + id + `","projectId":"` + projectID + `","source":{"kind":"webhook","id":"` + endpointID + `"},
	"type":"webhook.deployment","status":"processed","occurredAt":"` + timestamp + `","receivedAt":"` + timestamp + `",
	"createdAt":"` + timestamp + `","payloadBytes":250,"matchCount":1,"fireCount":1,"payloadRef":"` + privateText + `",
	"subject":"` + privateText + `","dedupKey":"` + privateText + `","attributes":{"data":"` + privateText + `"},
	"lists":{"data":["` + privateText + `"]},"error":"` + privateText + `"}`
}

const fireJSON = `{"id":"` + fireID + `","projectId":"` + projectID + `","triggerId":"` + triggerID + `",
	"eventId":"` + eventID + `","actionIndex":0,"actionType":"dispatch_agent","status":"fired",
	"resultRef":"` + agentID + `","targetAgentId":"` + agentID + `","startedAt":"` + timestamp + `",
	"matchedThrough":"1/1","decidedDialect":"cel","error":"` + privateText + `","subject":"` + privateText + `",
	"execSummary":{"stdout":"` + privateText + `"},"ruleTrace":{"elements":[{"reason":"` + privateText + `"}]}}`

type fixtureProvider struct{ client *hub.Client }

func (fixtureProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
}
func (fixtureProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}
func (p fixtureProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	resp.DataSourceData, resp.ActionData = p.client, p.client
}
func (fixtureProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		NewTriggerDataSource, NewTriggersDataSource, NewTriggerPresetsDataSource, NewTriggerDialectsDataSource,
		NewTriggerEventDataSource, NewTriggerEventsDataSource, NewTriggerHistoryDataSource, NewTriggerFiresDataSource,
	}
}
func (fixtureProvider) Resources(context.Context) []func() resource.Resource { return nil }
func (fixtureProvider) Actions(context.Context) []func() action.Action {
	return []func() action.Action{NewTriggerRenderAction, NewTriggerSimulateAction}
}

func fixture(t *testing.T, handler http.HandlerFunc) (tfprotov6.ProviderServer, *tfprotov6.GetProviderSchemaResponse) {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL, "fixture-only", pool)
	if err != nil {
		t.Fatal(err)
	}
	rpc := providerserver.NewProtocol6(fixtureProvider{client: client})()
	schemas, err := rpc.GetProviderSchema(t.Context(), &tfprotov6.GetProviderSchemaRequest{})
	if err != nil || len(schemas.Diagnostics) != 0 {
		t.Fatalf("get provider schema: %v, %#v", err, schemas)
	}
	configured, err := rpc.ConfigureProvider(t.Context(), &tfprotov6.ConfigureProviderRequest{Config: jsonValue(`{}`)})
	if err != nil || len(configured.Diagnostics) != 0 {
		t.Fatalf("configure provider: %v, %#v", err, configured)
	}
	return rpc, schemas
}

func jsonValue(json string) *tfprotov6.DynamicValue {
	return &tfprotov6.DynamicValue{JSON: []byte(json)}
}

func readFixture(t *testing.T, rpc tfprotov6.ProviderServer, schemas *tfprotov6.GetProviderSchemaResponse,
	name, config string,
) (map[string]tftypes.Value, []*tfprotov6.Diagnostic) {
	t.Helper()
	resp, err := rpc.ReadDataSource(t.Context(), &tfprotov6.ReadDataSourceRequest{TypeName: name, Config: jsonValue(config)})
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]tftypes.Value
	if resp.State != nil {
		value, err := resp.State.Unmarshal(schemas.DataSourceSchemas[name].ValueType())
		if err != nil {
			t.Fatal(err)
		}
		if err := value.As(&state); err != nil {
			t.Fatal(err)
		}
	}
	return state, resp.Diagnostics
}

func TestDataSourceRoutesAndProjection(t *testing.T) {
	const id = `"project_id":"` + projectID + `"`
	twoEvents := fmt.Sprintf(`{"scope":"caller","events":[%s],"totalCount":2,"nextCursor":"page+/="}`, eventJSON(eventID))
	for _, tt := range []struct {
		name, path, config, query, result, want string
	}{
		{"trigger", projectPath + "/triggers/" + triggerID, `{` + id + `,"trigger_id":"` + triggerID + `"}`,
			"", triggerJSON, "review"},
		{"triggers", projectPath + "/triggers", `{` + id + `,"name":"review","source":"github","status":"active"}`,
			"name=review&source=github&status=active", `{"triggers":[` + triggerJSON + `],"totalCount":1}`, "review"},
		{"trigger_presets", "/api/v1/trigger-presets", `{"source":"github"}`, "source=github",
			`[{"id":"github.label_added","source":"github","version":1,"title":"Label added","description":"Preset",
				"fields":[{"name":"allow_bots","type":"bool","default":false,"required":false}],
				"action_kinds":["dispatch_agent"]}]`, `tftypes.String<"false">`},
		{"trigger_dialects", projectPath + "/triggers/dialects", `{` + id + `}`, "",
			`[{"dialect":"cel","admitted":true},{"dialect":"system_one","admitted":false,"reason":"experiment_off"}]`, "experiment_off"},
		{"trigger_event", projectPath + "/trigger-events/" + eventID, `{` + id + `,"event_id":"` + eventID + `"}`, "",
			strings.TrimSuffix(eventJSON(eventID), "}") + `,"headers":{"x-key":"` + privateText + `"},"payload":{"token":"` + privateText + `"}}`,
			"webhook.deployment"},
		{"trigger_events", projectPath + "/trigger-events",
			`{` + id + `,"source":"webhook","source_id":"deploy","status":"processed","since":"` + timestamp + `","page_size":1}`,
			"limit=1&since=2026-03-19T14%3A00%3A00Z&source=webhook&sourceId=deploy&status=processed", twoEvents, eventID2},
		{"trigger_history", projectPath + "/triggers/" + triggerID + "/history", `{` + id + `,"trigger_id":"` + triggerID + `","page_size":7}`,
			"limit=7", `{"fires":[` + fireJSON + `],"totalCount":1}`, agentID},
		{"trigger_fires", projectPath + "/trigger-fires",
			`{` + id + `,"trigger_id":"review","event_id":"` + eventID + `","status":"fired"}`,
			"eventId=" + eventID + "&status=fired&triggerId=review", `{"scope":"caller","fires":[` + fireJSON + `],"totalCount":1}`, "1/1"},
		{"trigger_fires", projectPath + "/trigger-fires", `{` + id + `}`, "",
			`{"fires":[],"totalCount":0}`, `total_count:tftypes.Number<"0">`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls, mutations atomic.Int32
			rpc, schemas := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					mutations.Add(1)
				}
				call := calls.Add(1)
				wantQuery, result := tt.query, tt.result
				if call == 2 && tt.name == "trigger_events" {
					wantQuery = "cursor=" + url.QueryEscape("page+/=") + "&" + wantQuery
					result = `{"scope":"caller","events":[` + eventJSON(eventID2) + `],"totalCount":2}`
				}
				if r.URL.Path != tt.path || r.URL.RawQuery != wantQuery || r.ContentLength != 0 {
					t.Errorf("unexpected request %s %s with length %d", r.Method, r.URL, r.ContentLength)
				}
				fmt.Fprint(w, result)
			})
			state, diagnostics := readFixture(t, rpc, schemas, "scion_"+tt.name, tt.config)
			if len(diagnostics) != 0 {
				t.Fatalf("read returned diagnostics: %v", *diagnostics[0])
			}
			output := fmt.Sprint(state)
			if !strings.Contains(output, tt.want) || strings.Contains(output, privateText) {
				t.Fatalf("unexpected projected state: %s", output)
			}
			expectedCalls := int32(1)
			if tt.name == "trigger_events" {
				expectedCalls = 2
				if !strings.Contains(output, eventID) || !strings.Contains(state["scope"].String(), "caller") {
					t.Fatalf("missing first event or caller scope: %s", output)
				}
			}
			if (tt.name == "trigger_history" || tt.name == "triggers") && !state["scope"].IsNull() {
				t.Fatalf("omitted visibility marker became %v", state["scope"])
			}
			if calls.Load() != expectedCalls || mutations.Load() != 0 {
				t.Fatalf("requests=%d, mutations=%d", calls.Load(), mutations.Load())
			}
		})
	}
}

func TestReadRejectsPartialResults(t *testing.T) {
	const first = `{"scope":"caller","events":[%s],"nextCursor":"opaque","totalCount":2}`
	const last = `{"scope":"caller","events":[%s],"totalCount":2}`
	for _, tt := range []struct {
		name, page, want string
		status           int
	}{
		{"scope changed", strings.Replace(fmt.Sprintf(last, eventJSON(eventID2)), `"scope":"caller",`, "", 1), "visibility", 200},
		{"count changed", strings.Replace(fmt.Sprintf(last, eventJSON(eventID2)), `"totalCount":2`, `"totalCount":3`, 1), "result count", 200},
		{"project changed", fmt.Sprintf(last, strings.Replace(eventJSON(eventID2), projectID, otherProject, 1)), "requested scope", 200},
		{"source changed", fmt.Sprintf(last, strings.Replace(eventJSON(eventID2), endpointID, agentID, 1)), "requested scope", 200},
		{"duplicate row", fmt.Sprintf(last, eventJSON(eventID)), "duplicate row", 200},
		{"repeated cursor", strings.Replace(fmt.Sprintf(first, eventJSON(eventID2)), `"totalCount":2`, `"totalCount":3`, 1), "cursor", 200},
		{"partial page", fmt.Sprintf(last, ""), "incomplete result set", 200},
		{"forbidden", `{"error":{"code":"forbidden","message":"` + privateText + `"}}`, "HTTP 403", 403},
		{"not found", `{"error":{"code":"not_found","message":"` + privateText + `"}}`, "HTTP 404", 404},
		{"unexpected success", `{}`, "HTTP 202", 202},
		{"invalid JSON", `{"events":` + privateText, "invalid or unexpected JSON", 200},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls, mutations atomic.Int32
			rpc, schemas := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					mutations.Add(1)
				}
				if calls.Add(1) == 1 {
					page := fmt.Sprintf(first, eventJSON(eventID))
					if tt.name == "repeated cursor" {
						page = strings.Replace(page, `"totalCount":2`, `"totalCount":3`, 1)
					}
					fmt.Fprint(w, page)
					return
				}
				w.Header().Set("X-Request-ID", "fixture-read")
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.page)
			})
			state, diagnostics := readFixture(t, rpc, schemas, "scion_trigger_events", `{"project_id":"`+projectID+`","source_id":"`+endpointID+`"}`)
			checkDiagnostic(t, diagnostics, tt.want)
			if (tt.status != http.StatusOK || tt.name == "invalid JSON") &&
				!strings.Contains(diagnostics[0].Detail, "GET "+projectPath+"/trigger-events") {
				t.Fatalf("request diagnostic omits operation and scope: %s", diagnostics[0].Detail)
			}
			if len(state) != 0 && !state["events"].IsNull() {
				t.Fatalf("read published partial state: %v", state)
			}
			if calls.Load() != 2 || mutations.Load() != 0 {
				t.Fatalf("requests=%d, mutations=%d", calls.Load(), mutations.Load())
			}
		})
	}
}

func checkDiagnostic(t *testing.T, diagnostics []*tfprotov6.Diagnostic, want string) {
	t.Helper()
	if len(diagnostics) != 1 || diagnostics[0].Severity != tfprotov6.DiagnosticSeverityError ||
		!strings.Contains(diagnostics[0].Detail, want) || strings.Contains(diagnostics[0].Detail, privateText) {
		t.Fatalf("expected a safe error containing %q, got %v", want, diagnosticText(diagnostics))
	}
}

func diagnosticText(diagnostics []*tfprotov6.Diagnostic) string {
	var text strings.Builder
	for _, diagnostic := range diagnostics {
		fmt.Fprintln(&text, diagnostic.Summary, diagnostic.Detail)
	}
	return text.String()
}

func TestDiagnosticsOnlyPostOnInvoke(t *testing.T) {
	const base = `"project_id":"` + projectID + `","event_id":"` + eventID + `"`
	const renderJSON = `{"slots":{"task":{"rendered":"` + privateText + `","used":[{"path":"` + privateText + `"}]},
		"labels":{"` + privateText + `":{"rendered":"` + privateText + `"}}},
		"errors":[{"path":"` + privateText + `","kind":"untrusted_var_not_allowed","message":"` + privateText + `"},
		{"kind":"` + privateText + `"}],"notes":["` + privateText + `"],"effectiveAgentRole":"baseline",
		"storedAgentRole":"` + privateText + `","agentRoleSource":"ladder"}`
	const simulationJSON = `{"event":{"id":"` + eventID + `","subject":"` + privateText + `"},
		"candidates":[{"trigger":{"id":"` + triggerID + `","name":"` + privateText + `"},"outcome":"matched",
		"reason":"` + privateText + `","actions":[{"rendered":"` + privateText + `"}]}],"notes":["` + privateText + `"]}`

	for _, tt := range []struct {
		name, route, query, config, body, result, want, failure string
		status                                                  int
	}{
		{"render", "/triggers/" + triggerID + "/render", "actionIndex=0&eventId=" + eventID,
			`{` + base + `,"trigger_id":"` + triggerID + `","action_index":0}`, "", renderJSON,
			"slots=task; label count=1; errors=2. untrusted_var_not_allowed=1. Other errors=1. Effective agent role=baseline. Agent role source=ladder.",
			"", 200},
		{"simulate", "/triggers/simulate", "", `{` + base + `,"trigger_ids":["` + triggerID + `"]}`,
			`{"eventId":"` + eventID + `","triggerIds":["` + triggerID + `"],"includeValues":false}`, simulationJSON, triggerID + ": matched", "", 200},
		{"simulate", "/triggers/simulate", "", `{` + base + `}`,
			`{"eventId":"` + eventID + `","includeValues":false}`,
			`{"error":{"code":"rate_limited","message":"` + privateText + `"}}`, "", "HTTP 429 (rate_limited); retry after 1s; request ID fixture-diagnostic", 429},
		{"simulate", "/triggers/simulate", "", `{` + base + `}`,
			`{"eventId":"` + eventID + `","includeValues":false}`,
			strings.Replace(simulationJSON, eventID, eventID2, 1), "", "different event", 200},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var posts atomic.Int32
			rpc, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || r.Method != http.MethodPost || r.URL.Path != projectPath+tt.route ||
					r.URL.RawQuery != tt.query || string(body) != tt.body {
					t.Errorf("unexpected diagnostic request: %s %s, body %q, error %v", r.Method, r.URL, body, err)
				}
				posts.Add(1)
				w.Header().Set("X-Request-ID", "fixture-diagnostic")
				if tt.status == http.StatusTooManyRequests {
					w.Header().Set("Retry-After", "1")
				}
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.result)
			})
			name, config := "scion_trigger_"+tt.name, jsonValue(tt.config)
			actions, ok := rpc.(tfprotov6.ActionServer)
			if !ok {
				t.Fatal("provider protocol does not support actions")
			}
			validated, err := actions.ValidateActionConfig(t.Context(), &tfprotov6.ValidateActionConfigRequest{ActionType: name, Config: config})
			if err != nil || len(validated.Diagnostics) != 0 {
				t.Fatalf("validate: %v, %v", err, validated)
			}
			plan, err := actions.PlanAction(t.Context(), &tfprotov6.PlanActionRequest{ActionType: name, Config: config})
			if err != nil || len(plan.Diagnostics) != 0 || posts.Load() != 0 {
				t.Fatalf("plan: %v, %v, POST count=%d", err, plan, posts.Load())
			}
			stream, err := actions.InvokeAction(t.Context(), &tfprotov6.InvokeActionRequest{ActionType: name, Config: config})
			if err != nil {
				t.Fatal(err)
			}
			var progress []string
			var completed []*tfprotov6.Diagnostic
			var exits int
			for event := range stream.Events {
				switch event := event.Type.(type) {
				case tfprotov6.ProgressInvokeActionEventType:
					progress = append(progress, event.Message)
				case tfprotov6.CompletedInvokeActionEventType:
					completed = event.Diagnostics
					exits++
				}
			}
			if posts.Load() != 1 || exits != 1 {
				t.Fatalf("POST count=%d, completed=%d", posts.Load(), exits)
			}
			if tt.failure != "" {
				checkDiagnostic(t, completed, tt.failure)
				if len(progress) != 0 {
					t.Fatalf("failed diagnostic returned progress: %v", progress)
				}
			} else if len(completed) != 0 || len(progress) != 1 || !strings.Contains(progress[0], tt.want) ||
				strings.Contains(progress[0], privateText) {
				t.Fatalf("unexpected progress or diagnostics: %v, %s", progress, diagnosticText(completed))
			}
		})
	}
}
