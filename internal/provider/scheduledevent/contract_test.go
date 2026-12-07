package scheduledevent

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

const (
	projectID     = "12345678-1000-4000-8000-000000000001"
	eventID       = "12345678-1000-4000-8000-000000000002"
	secondID      = "12345678-1000-4000-8000-000000000003"
	scheduleID    = "12345678-1000-4000-8000-000000000004"
	fixtureSecret = "synthetic-b04-secret-do-not-persist"
	fixtureToken  = "synthetic-b04-hub-token"
	baseRoute     = "/prefix/api/v1/projects/" + projectID + "/scheduled-events"
)

func TestMain(m *testing.M) {
	if os.Getenv("SCION_B04_FIXTURE_PROVIDER") != "1" {
		os.Exit(m.Run())
	}
	err := providerserver.Serve(context.Background(), func() provider.Provider { return fixtureProvider{} },
		providerserver.ServeOpts{Address: "registry.terraform.io/local/scion"})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type fixtureProvider struct{}

func (fixtureProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
}

func (fixtureProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}

func (fixtureProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(os.Getenv("SCION_B04_FIXTURE_CERT"))) {
		resp.Diagnostics.AddError("Fixture configuration failed", "Missing TLS root.")
		return
	}
	client, err := hub.NewWithRootCAs(os.Getenv("SCION_B04_FIXTURE_ENDPOINT"), fixtureToken, roots)
	if err != nil {
		resp.Diagnostics.AddError("Fixture configuration failed", err.Error())
		return
	}
	resp.DataSourceData, resp.ActionData = client, client
}

func (fixtureProvider) Resources(context.Context) []func() resource.Resource { return nil }
func (fixtureProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{NewDataSource, NewListDataSource}
}
func (fixtureProvider) Actions(context.Context) []func() action.Action {
	return []func() action.Action{NewCreateAction, NewCancelAction}
}

func fixtureEvent(id, eventType, status string) map[string]any {
	return map[string]any{
		"id": id, "projectId": projectID, "eventType": eventType, "status": status,
		"createdAt": "2026-01-03T19:00:00Z", "fireAt": "2026-01-03T20:00:00Z",
		"payload": `{"command":["` + fixtureSecret + `"]}`, "error": fixtureSecret,
		"authorityCeiling": map[string]string{"credential": fixtureSecret},
	}
}

func writeJSON(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

func tlsFixture(t *testing.T, handler http.HandlerFunc) (*httptest.Server, *hub.Client) {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+fixtureToken {
			t.Error("The fixture request did not carry the configured authorization.")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL+"/prefix/api/v1", fixtureToken, roots)
	if err != nil {
		t.Fatal(err)
	}
	return server, client
}

func TestListVisibilityTLS(t *testing.T) {
	first := fixtureEvent(eventID, "dispatch_agent", "pending")
	second := fixtureEvent(secondID, "exec", "fired")
	foreign := fixtureEvent(secondID, "exec", "fired")
	foreign["projectId"] = secondID
	const opaqueCursor = "opaque+/=%"

	type page = map[string]any
	rows := func(events ...map[string]any) []map[string]any { return events }
	empty := []map[string]any{}
	tests := []struct {
		name        string
		pages       []page
		scope, fail string
		ids         []string
	}{
		{"project", []page{
			{"events": rows(first), "totalCount": 2, "nextCursor": opaqueCursor},
			{"events": rows(second), "totalCount": 2},
		}, "project", "", []string{eventID, secondID}},
		{"empty project", []page{{"events": empty}}, "project", "", []string{}},
		{"caller filtered first page", []page{
			{"scope": "caller", "events": empty, "nextCursor": opaqueCursor},
			{"scope": "caller", "events": rows(second), "totalCount": 2},
		}, "caller", "", []string{secondID}},
		{"caller filtered last page", []page{
			{"scope": "caller", "events": rows(first), "totalCount": 2, "nextCursor": opaqueCursor},
			{"scope": "caller", "events": empty},
		}, "caller", "", []string{eventID}},
		{"partial project", []page{{"events": rows(first), "totalCount": 2}}, "", "incomplete", nil},
		{"partial caller without filtering", []page{{"scope": "caller", "events": rows(first), "totalCount": 2}}, "", "incomplete", nil},
		{"missing array", []page{{"scope": "caller"}}, "", "incomplete", nil},
		{"missing count", []page{{"events": rows(first)}}, "", "omitted", nil},
		{"changed count", []page{
			{"events": rows(first), "totalCount": 2, "nextCursor": opaqueCursor},
			{"events": rows(second), "totalCount": 3},
		}, "", "inconsistent", nil},
		{"repeated cursor", []page{
			{"scope": "caller", "events": empty, "nextCursor": opaqueCursor},
			{"scope": "caller", "events": empty, "nextCursor": opaqueCursor},
		}, "", "repeated", nil},
		{"duplicate row", []page{
			{"events": rows(first), "totalCount": 2, "nextCursor": opaqueCursor},
			{"events": rows(first), "totalCount": 2},
		}, "", "duplicate", nil},
		{"changed scope", []page{
			{"events": rows(first), "totalCount": 2, "nextCursor": opaqueCursor},
			{"scope": "caller", "events": rows(second), "totalCount": 2},
		}, "", "inconsistent", nil},
		{"foreign row", []page{{"events": rows(foreign), "totalCount": 1}}, "", "outside the requested scope", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			index := 0
			_, client := tlsFixture(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				wantCursor := ""
				if index != 0 {
					wantCursor = opaqueCursor
				}
				if r.Method != http.MethodGet || r.URL.Path != baseRoute ||
					r.URL.Query().Get("limit") != "200" || r.URL.Query().Get("cursor") != wantCursor || index >= len(tt.pages) {
					t.Error("Unexpected request method, scoped path, cursor, or pagination count.")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				body := tt.pages[index]
				index++
				writeJSON(w, http.StatusOK, body)
			})
			api := clientConfig{client}
			events, scope, err := api.listEvents(t.Context(), address{project: projectID})
			mu.Lock()
			defer mu.Unlock()
			if index != len(tt.pages) {
				t.Fatalf("Requested %d pages; want %d.", index, len(tt.pages))
			}
			if tt.fail != "" {
				if err == nil || !strings.Contains(err.Error(), tt.fail) || events != nil || scope != "" {
					t.Fatalf("Expected a complete list failure: %v, %q, %v.", events, scope, err)
				}
				return
			}
			if err != nil || scope != tt.scope {
				t.Fatalf("Unexpected result scope %q or error: %v.", scope, err)
			}
			ids := make([]string, 0, len(events))
			for _, event := range events {
				ids = append(ids, event.ID.ValueString())
			}
			if !slices.Equal(ids, tt.ids) {
				t.Fatalf("Returned IDs %v; want %v.", ids, tt.ids)
			}
		})
	}
}

func TestTerraformScheduledEventContract(t *testing.T) {
	terraform, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("Terraform CLI is not on PATH")
	}
	event := fixtureEvent(eventID, "dispatch_agent", "pending")
	historical := fixtureEvent(secondID, "exec", "fired")
	historical["scheduleId"] = scheduleID
	historical["execSummary"] = map[string]any{"outcome": "ok", "output": fixtureSecret}
	var mu sync.Mutex
	var mode string
	var requests []string
	server, _ := tlsFixture(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == baseRoute && r.Method == http.MethodPost:
			requests = append(requests, "POST")
			var body map[string]any
			relative := map[string]any{"eventType": "dispatch_agent", "agentName": "fixture-agent", "template": "fixture-template", "fireIn": "30m"}
			absolute := map[string]any{"eventType": "dispatch_agent", "agentName": "fixture-agent", "template": "fixture-template", "fireAt": "2099-01-03T20:00:00Z"}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !reflect.DeepEqual(body, relative) && !reflect.DeepEqual(body, absolute) {
				t.Error("POST body did not match the typed one-shot dispatch contract.")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			event["status"], event["fireAt"] = "pending", "2026-01-03T20:00:00Z"
			if body["fireAt"] != nil {
				event["fireAt"] = body["fireAt"]
			}
			switch mode {
			case "lost create":
				writeJSON(w, http.StatusBadGateway, map[string]string{"message": fixtureSecret})
			case "disconnected create":
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Errorf("Cannot disconnect the fixture response: %v.", err)
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				_ = conn.Close()
			case "bad receipt":
				writeJSON(w, http.StatusCreated, map[string]string{"id": fixtureSecret})
			case "fallback receipt":
				receipt := fixtureEvent(eventID, "dispatch_agent", "pending")
				receipt["fireAt"], receipt["createdAt"] = event["fireAt"], "0001-01-01T00:00:00Z"
				writeJSON(w, http.StatusCreated, receipt)
			default:
				writeJSON(w, http.StatusCreated, event)
			}
		case r.URL.Path == baseRoute+"/"+eventID && r.Method == http.MethodGet:
			requests = append(requests, "GET")
			switch mode {
			case "unreadable":
				writeJSON(w, http.StatusForbidden, map[string]string{"message": fixtureSecret})
			case "wrong item":
				writeJSON(w, http.StatusOK, historical)
			default:
				writeJSON(w, http.StatusOK, event)
			}
		case r.URL.Path == baseRoute+"/"+secondID && r.Method == http.MethodGet:
			requests = append(requests, "GET recurring")
			writeJSON(w, http.StatusOK, historical)
		case r.URL.Path == baseRoute+"/"+eventID && r.Method == http.MethodDelete:
			requests = append(requests, "DELETE")
			switch mode {
			case "fire race":
				event["status"] = "fired"
				writeJSON(w, http.StatusNotFound, map[string]string{"message": fixtureSecret})
			case "lost cancel":
				event["status"] = "cancelled"
				writeJSON(w, http.StatusBadGateway, map[string]string{"message": fixtureSecret})
			case "false cancel":
				w.WriteHeader(http.StatusNoContent)
			default:
				event["status"] = "cancelled"
				w.WriteHeader(http.StatusNoContent)
			}
		case r.URL.Path == baseRoute && r.Method == http.MethodGet:
			requests = append(requests, "LIST")
			writeJSON(w, http.StatusOK, map[string]any{"events": []any{event, historical}, "totalCount": 2})
		default:
			t.Errorf("Unexpected Hub route: %s %s.", r.Method, r.URL.Path)
			writeJSON(w, http.StatusNotFound, map[string]string{"message": fixtureSecret, "output": fixtureSecret})
		}
	})
	checkRequests := func(want string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if got := strings.Join(requests, ","); got != want {
			t.Fatalf("Requests %q; want %q.", got, want)
		}
		requests = nil
	}
	setEvent := func(fault, status string) {
		mu.Lock()
		defer mu.Unlock()
		mode, event["status"] = fault, status
	}
	dir := t.TempDir()
	put := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(binary, filepath.Join(dir, "terraform-provider-scion")); err != nil {
		t.Fatal(err)
	}
	put("terraform.rc", fmt.Sprintf(`provider_installation {
  dev_overrides { "local/scion" = %q }
}`, dir))
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	logFile := filepath.Join(dir, "terraform.log")
	run := func(expectError string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), terraform, args...)
		cmd.Dir = dir
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "CHECKPOINT_DISABLE=1",
			"TF_CLI_CONFIG_FILE=" + filepath.Join(dir, "terraform.rc"), "TF_DATA_DIR=" + filepath.Join(dir, ".terraform"),
			"TF_IN_AUTOMATION=1", "TF_LOG=TRACE", "TF_LOG_PATH=" + logFile,
			"SCION_B04_FIXTURE_PROVIDER=1", "SCION_B04_FIXTURE_CERT=" + string(cert),
			"SCION_B04_FIXTURE_ENDPOINT=" + server.URL + "/prefix/api/v1",
		}
		output, err := cmd.CombinedOutput()
		text := string(output)
		log, logErr := os.ReadFile(logFile)
		if logErr != nil {
			t.Fatal(logErr)
		}
		for _, secret := range []string{fixtureSecret, fixtureToken} {
			if strings.Contains(text, secret) || strings.Contains(string(log), secret) {
				t.Fatal("Terraform revealed a raw event field, output, or credential.")
			}
		}
		if expectError == "" && err != nil ||
			expectError != "" && (err == nil || !strings.Contains(strings.Join(strings.Fields(text), " "), expectError)) {
			t.Fatalf("terraform %v: %v\n%s", args, err, text)
		}
		return text
	}
	var version struct {
		Terraform string `json:"terraform_version"`
	}
	if err := json.Unmarshal([]byte(run("", "version", "-json")), &version); err != nil {
		t.Fatal(err)
	}
	var major, minor int
	if _, err := fmt.Sscanf(version.Terraform, "%d.%d", &major, &minor); err != nil {
		t.Fatal(err)
	}
	if major < 1 || (major == 1 && minor < 14) {
		t.Skipf("Terraform %s does not support actions", version.Terraform)
	}
	t.Logf("Terraform %s", version.Terraform)
	const header = `
terraform {
  required_providers {
    scion = { source = "local/scion" }
  }
}
`
	configure := func(time, cancelID, data string) {
		put("main.tf", header+fmt.Sprintf(`
action "scion_scheduled_event_create" "fixture" {
  config {
    project_id = %q
    agent_name = "fixture-agent"
    template = "fixture-template"
    %s
  }
}
action "scion_scheduled_event_cancel" "fixture" {
  config {
    project_id = %q
    id = %q
  }
}
`, projectID, time, projectID, cancelID)+data)
	}
	const relative = `fire_in = "30m"`
	const absolute = `fire_at = "2099-01-03T20:00:00Z"`
	configure(relative, eventID, "")
	create := []string{"apply", "-no-color", "-auto-approve", "-invoke=action.scion_scheduled_event_create.fixture"}
	cancel := []string{"apply", "-no-color", "-auto-approve", "-invoke=action.scion_scheduled_event_cancel.fixture"}
	run("", "plan", "-no-color", "-invoke=action.scion_scheduled_event_create.fixture")
	run("", "apply", "-no-color", "-auto-approve")
	checkRequests("")

	if got := run("", create...); !strings.Contains(got, projectID+"/"+eventID+": status pending") {
		t.Fatal("The create action did not report the correlated event ID and pending status.")
	}
	checkRequests("POST,GET")
	data := fmt.Sprintf(`
data "scion_scheduled_event" "one" {
  project_id = %q
  id = %q
}
data "scion_scheduled_events" "all" {
  project_id = %q
}
`, projectID, eventID, projectID)
	configure(relative, eventID, data)
	run("", "apply", "-no-color", "-auto-approve")
	state := run("", "show", "-json")
	for _, want := range []string{`"status":"pending"`, `"scope":"project"`, `"exec_outcome":"ok"`, secondID, scheduleID} {
		if !strings.Contains(state, want) {
			t.Fatalf("Terraform state did not include %q.", want)
		}
	}
	setEvent("", "fired")
	run("", "apply", "-no-color", "-auto-approve", "-refresh-only")
	if item := run("", "state", "show", "-no-color", "data.scion_scheduled_event.one"); !strings.Contains(item, `"fired"`) || !strings.Contains(item, eventID) {
		t.Fatal("The same event ID did not report its terminal status.")
	}
	// Data sources can run concurrently; verify reads without depending on order.
	mu.Lock()
	reads := strings.Join(requests, ",")
	requests = nil
	mu.Unlock()
	if strings.Count(reads, "GET") != 2 || strings.Count(reads, "LIST") != 2 {
		t.Fatalf("Expected only the item and list reads from both applies, got %q.", reads)
	}
	configure(relative, eventID, "")
	run("Scheduled event is not pending", cancel...)
	checkRequests("GET")

	for _, tc := range []struct{ mode, error, calls string }{
		{"lost create", "POST was not retried", "POST"},
		{"disconnected create", "POST was not retried", "POST"},
		{"bad receipt", "did not identify a one-shot dispatch", "POST"},
		{"unreadable", "status could not be verified", "POST,GET"},
		{"wrong item", "different scheduled event ID", "POST,GET"},
	} {
		setEvent(tc.mode, "pending")
		run(tc.error, create...)
		checkRequests(tc.calls)
	}
	configure(absolute, eventID, "")
	setEvent("fallback receipt", "pending")
	run("", create...)
	checkRequests("POST,GET")

	for _, tc := range []struct{ mode, error string }{
		{"fire race", "Item GET observed status fired"},
		{"lost cancel", "Item GET observed status cancelled"},
		{"false cancel", "Item GET observed status pending"},
		{"", ""},
	} {
		setEvent(tc.mode, "pending")
		run(tc.error, cancel...)
		checkRequests("GET,DELETE,GET")
	}
	configure(relative, secondID, "")
	run("belongs to a recurring schedule", cancel...)
	checkRequests("GET recurring")

	for _, invalid := range []struct{ time, error string }{
		{"", "Set exactly one of fire_at or fire_in"},
		{relative + "\n    " + absolute, "Set exactly one of fire_at or fire_in"},
		{`fire_in = "-1m"`, "Use a positive Go duration"},
		{relative + "\n    " + `command = ["not-an-action-attribute"]`, "Unsupported argument"},
	} {
		configure(invalid.time, eventID, "")
		run(invalid.error, create...)
		checkRequests("")
	}
}
