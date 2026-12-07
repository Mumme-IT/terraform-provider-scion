package trigger

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestTerraformWebhookTriggerLifecycle(t *testing.T) {
	var contract struct {
		ProjectID     string          `json:"projectId"`
		EndpointID    string          `json:"endpointId"`
		TriggerID     string          `json:"triggerId"`
		Create        map[string]any  `json:"create"`
		Active        json.RawMessage `json:"active"`
		SourceDeleted json.RawMessage `json:"sourceDeleted"`
	}
	if err := json.Unmarshal(readTestFile(t, "../webhook/testdata/8333e761/webhook-trigger.json"), &contract); err != nil {
		t.Fatal(err)
	}
	project := "/api/v1/projects/" + contract.ProjectID
	endpoints, triggers := project+"/webhook-endpoints", project+"/triggers"
	endpointItem, triggerItem := endpoints+"/"+contract.EndpointID, triggers+"/"+contract.TriggerID
	endpoint := fmt.Sprintf(`{
		"id":%q,"projectId":%q,"name":"events","url":%q,"auth":"hub_token","signatureMode":"scion_v1",
		"maxBodyBytes":65536,"replayWindowSeconds":300,"secretVersion":0,"configVersion":1,"status":"active",
		"receiveCount":0,"rejectCount":0,"createdAt":"2026-07-18T12:00:00Z","updatedAt":"2026-07-18T12:00:00Z"
	}`, contract.EndpointID, contract.ProjectID, "https://unreachable.invalid/api/v1/hooks/"+contract.EndpointID)
	createEndpoint := map[string]any{"name": "events", "auth": "hub_token", "signatureMode": "scion_v1",
		"maxBodyBytes": float64(65536), "replayWindowSeconds": float64(300)}

	var mu sync.Mutex
	endpointExists, triggerExists := false, false
	var mutations []string
	fixture, writeConfig := startTerraformFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		reply := func(code int, body string) {
			w.WriteHeader(code)
			if body != "" {
				_, _ = fmt.Fprint(w, body)
			}
		}
		requireBody := func(want map[string]any) {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !reflect.DeepEqual(body, want) {
				t.Errorf("Unexpected %s body: %v, %v; want %v", r.URL.Path, body, err, want)
			}
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/auth/me":
			reply(http.StatusOK, fmt.Sprintf(`{"id":"05a443f3-4753-464c-934f-9f7d71248332","principalKind":"user","credentialKind":"uat","credentialScope":"project:%s"}`, contract.ProjectID))
		case r.Method == http.MethodGet && r.URL.Path == project:
			reply(http.StatusOK, fmt.Sprintf(`{"id":%q}`, contract.ProjectID))
		case r.Method == http.MethodPost && r.URL.Path == endpoints && !endpointExists:
			requireBody(createEndpoint)
			endpointExists = true
			mutations = append(mutations, "create endpoint")
			reply(http.StatusCreated, endpoint)
		case r.Method == http.MethodGet && r.URL.Path == endpointItem:
			if endpointExists {
				reply(http.StatusOK, endpoint)
			} else {
				reply(http.StatusNotFound, `{"error":{"code":"not_found","message":"webhook endpoint not found"}}`)
			}
		case r.Method == http.MethodGet && r.URL.Path == endpoints && !endpointExists:
			reply(http.StatusOK, `{"endpoints":[],"totalCount":0}`)
		case r.Method == http.MethodDelete && r.URL.Path == endpointItem && endpointExists && triggerExists:
			endpointExists = false
			mutations = append(mutations, "delete endpoint")
			reply(http.StatusNoContent, "")
		case r.Method == http.MethodPost && r.URL.Path == triggers && endpointExists && !triggerExists:
			requireBody(contract.Create)
			triggerExists = true
			mutations = append(mutations, "create trigger")
			w.Header().Set("ETag", `"1"`)
			reply(http.StatusCreated, string(contract.Active))
		case r.Method == http.MethodGet && r.URL.Path == triggerItem && triggerExists:
			w.Header().Set("ETag", `"1"`)
			if endpointExists {
				reply(http.StatusOK, string(contract.Active))
			} else {
				reply(http.StatusOK, string(contract.SourceDeleted))
			}
		case r.Method == http.MethodDelete && r.URL.Path == triggerItem && triggerExists:
			triggerExists = false
			mutations = append(mutations, "delete trigger")
			reply(http.StatusNoContent, "")
		default:
			t.Errorf("Unexpected webhook fixture request: %s %s", r.Method, r.URL.Path)
			reply(http.StatusBadRequest, "")
		}
	}))
	writeConfig(fmt.Sprintf(`
terraform {
  required_providers {
    scion = { source = "local/scion" }
  }
}
resource "scion_webhook_endpoint" "events" {
  project_id = %[1]q
  name = "events"
}
resource "scion_trigger" "events" {
  project_id = %[1]q
  name = "webhook-dispatch"
  source = { kind = "webhook", id = scion_webhook_endpoint.events.id }
  match = { types = ["event.received"], rules = [] }
  actions = [{
    type = "dispatch_agent"
    template = "test-agent"
    task = "Inspect the event"
    agent_role = "readonly"
  }]
}
`, contract.ProjectID))
	fixture.ok("apply", "-auto-approve")
	fixture.ok("plan", "-detailed-exitcode")

	// Delete the endpoint outside the trigger lifecycle so refresh must observe
	// the Hub's cascade without destroying or resuming the still-owned trigger.
	request, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, fixture.server.URL+endpointItem, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer fixture-token")
	response, err := fixture.server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("Endpoint DELETE status = %d", response.StatusCode)
	}
	fixture.ok("apply", "-refresh-only", "-auto-approve")
	got := fixture.ok("show", "-json")
	if strings.Contains(got, `"address":"scion_webhook_endpoint.events"`) {
		t.Error("Refresh retained the deleted endpoint")
	}
	for _, field := range []string{
		`"address":"scion_trigger.events"`, `"status":"paused"`, `"status_reason":"source_deleted"`,
		`"id":"` + contract.EndpointID + `"`, `"authorization_revision":1`, `"github_token":"user_preferred"`,
	} {
		if !strings.Contains(got, field) {
			t.Errorf("Missing %s in refreshed values", field)
		}
	}
	fixture.ok("destroy", "-auto-approve")
	mu.Lock()
	defer mu.Unlock()
	if got, want := strings.Join(mutations, ", "), "create endpoint, create trigger, delete endpoint, delete trigger"; got != want {
		t.Fatalf("Mutations = %q; want %q", got, want)
	}
}
