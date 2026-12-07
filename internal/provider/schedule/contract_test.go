package schedule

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
	"strings"
	"sync"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const (
	projectID     = "12345678-1000-4000-8000-000000000001"
	scheduleID    = "12345678-1000-4000-8000-000000000002"
	eventID       = "12345678-1000-4000-8000-000000000003"
	secondEventID = "12345678-1000-4000-8000-000000000004"
	fixtureSecret = "must-not-appear-in-history-or-diagnostics"
	fixtureToken  = "local-schedule-fixture-token"
)

func TestMain(m *testing.M) {
	if os.Getenv("SCION_B03_FIXTURE_PROVIDER") != "1" {
		os.Exit(m.Run())
	}
	if err := providerserver.Serve(context.Background(), func() provider.Provider { return fixtureProvider{} },
		providerserver.ServeOpts{Address: "registry.terraform.io/local/scion"}); err != nil {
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
	if !roots.AppendCertsFromPEM([]byte(os.Getenv("SCION_B03_FIXTURE_CERT"))) {
		resp.Diagnostics.AddError("Fixture configuration failed", "Missing TLS root.")
		return
	}
	client, err := hub.NewWithRootCAs(os.Getenv("SCION_B03_FIXTURE_ENDPOINT"), fixtureToken, roots)
	if err != nil {
		resp.Diagnostics.AddError("Fixture configuration failed", err.Error())
		return
	}
	resp.ResourceData, resp.DataSourceData, resp.ActionData = client, client, client
}

func (fixtureProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{NewResource}
}

func (fixtureProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{NewDataSource, NewListDataSource, NewHistoryDataSource}
}

func (fixtureProvider) Actions(context.Context) []func() action.Action {
	return []func() action.Action{NewRunAction, NewPauseAction, NewResumeAction}
}

type fixture struct {
	mu       sync.Mutex
	t        *testing.T
	item     map[string]any
	fault    string
	writes   []string
	lastBody map[string]any
}

func newFixture(t *testing.T) (*fixture, *httptest.Server, *hub.Client) {
	t.Helper()
	f := &fixture{t: t}
	server := httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL+"/prefix/api/v1", fixtureToken, roots)
	if err != nil {
		t.Fatal(err)
	}
	return f, server, client
}

func (f *fixture) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+fixtureToken {
		f.t.Error("fixture request did not carry the configured authorization")
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Request-ID", "schedule-test")
	write := func(status int, v any) {
		w.WriteHeader(status)
		if v != nil {
			_ = json.NewEncoder(w).Encode(v)
		}
	}
	hubError := func(status int, code, message string) {
		write(status, map[string]any{"error": map[string]string{"code": code, "message": message}})
	}
	const project = "/prefix/api/v1/projects/" + projectID
	const collection = project + "/schedules"
	const item = collection + "/" + scheduleID
	switch r.Method + " " + r.URL.Path {
	case "GET /prefix/api/v1/auth/me":
		caller := "fixture-user"
		if f.fault == "principal" {
			caller = "different-user"
		}
		write(200, map[string]string{"id": caller, "principalKind": "user"})
	case "GET " + project:
		write(200, map[string]string{"id": projectID})
	case "GET " + collection:
		items := make([]map[string]any, 0)
		if name := r.URL.Query().Get("name"); f.item != nil && (name == "" || name == f.item["name"]) {
			items = append(items, f.item)
		}
		body := map[string]any{"schedules": items}
		if len(items) > 0 {
			body["totalCount"] = len(items)
		}
		if f.fault == "masked" {
			body["scope"] = "caller"
		}
		write(200, body)
	case "GET " + item:
		switch {
		case f.fault == "route":
			hubError(404, "not_found", "route not found")
		case f.fault == "create-read" && f.item != nil:
			hubError(500, "internal_error", fixtureSecret)
		case f.item == nil || f.fault == "contradiction":
			hubError(404, "not_found", "Schedule not found")
		case f.fault == "wrong-project":
			response := map[string]any{}
			for key, value := range f.item {
				response[key] = value
			}
			response["projectId"] = "12345678-1000-4000-8000-000000000005"
			write(200, response)
		default:
			write(200, f.item)
		}
	case "GET " + item + "/history":
		event := fixtureEvent(eventID)
		body := map[string]any{"totalCount": 2, "nextCursor": "page+/="}
		switch r.URL.Query().Get("cursor") {
		case "":
		case "page+/=":
			event = fixtureEvent(secondEventID)
			delete(body, "nextCursor")
		default:
			f.t.Error("history cursor changed in transit")
		}
		body["events"] = []map[string]any{event}
		write(200, body)
	case "POST " + collection, "PATCH " + item:
		f.writes = append(f.writes, r.Method)
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			f.t.Error(err)
		}
		for _, field := range []string{"status", "statusReason", "expectedRevision"} {
			if _, present := body[field]; present {
				f.t.Errorf("write asserted %s", field)
			}
		}
		f.lastBody = body
		status := 200
		if r.Method == http.MethodPost {
			if f.item != nil {
				f.t.Error("provider replayed POST against an existing item")
			}
			f.item = map[string]any{"id": scheduleID, "projectId": projectID, "status": "active"}
			status = 201
		}
		for key, value := range body {
			if key == "timeZone" && value == "UTC" {
				value = ""
			}
			f.item[key] = value
		}
		if f.fault == "lost-create" || f.fault == "lost-patch" {
			hubError(500, "internal_error", fixtureSecret)
			return
		}
		write(status, f.item)
	case "DELETE " + item:
		f.writes = append(f.writes, r.Method)
		switch f.fault {
		case "lost-delete-retained":
			hubError(503, "unavailable", fixtureSecret)
		case "lost-delete-committed":
			f.item = nil
			hubError(503, "unavailable", fixtureSecret)
		default:
			f.item = nil
			write(204, nil)
		}
	case "POST " + item + "/pause":
		f.writes = append(f.writes, "pause")
		f.item["status"] = "paused"
		write(200, f.item)
	case "POST " + item + "/resume":
		f.writes = append(f.writes, "resume")
		f.item["status"] = "active"
		write(200, f.item)
	case "POST " + item + "/run":
		f.writes = append(f.writes, "run")
		event := fixtureEvent(eventID)
		switch f.fault {
		case "lost-run":
			hubError(503, "unavailable", fixtureSecret)
		case "failed-run":
			event["status"] = "failed"
			write(200, event)
		default:
			event["status"] = "firing"
			write(202, event)
		}
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		hubError(404, "not_found", "route not found")
	}
}

func fixtureEvent(id string) map[string]any {
	return map[string]any{
		"id": id, "projectId": projectID, "scheduleId": scheduleID, "eventType": "message",
		"status": "fired", "fireAt": "2026-07-14T03:01:00Z", "createdAt": "2026-07-14T03:01:00Z", "manual": true,
		"payload": fixtureSecret, "error": fixtureSecret, "output": fixtureSecret,
	}
}

func (f *fixture) change(update func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	update()
}

func (f *fixture) assertWrites(t *testing.T, want string) {
	t.Helper()
	f.change(func() {
		if got := strings.Join(f.writes, ","); got != want {
			t.Fatalf("writes = %q, want %q", got, want)
		}
	})
}

func TestTerraformScheduleContract(t *testing.T) {
	terraform, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("terraform is not installed")
	}
	f, server, _ := newFixture(t)
	dir := t.TempDir()
	put := func(t *testing.T, name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	providerBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(providerBinary, filepath.Join(dir, "terraform-provider-scion")); err != nil {
		t.Fatal(err)
	}
	put(t, "terraform.rc", fmt.Sprintf(`provider_installation {
  dev_overrides { "local/scion" = %q }
}`, dir))
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	endpoint := server.URL + "/prefix/api/v1"
	run := func(t *testing.T, expectError string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), terraform, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"TF_CLI_CONFIG_FILE="+filepath.Join(dir, "terraform.rc"), "TF_DATA_DIR="+filepath.Join(dir, ".terraform"),
			"TF_IN_AUTOMATION=1", "SCION_B03_FIXTURE_PROVIDER=1", "SCION_B03_FIXTURE_CERT="+string(cert),
			"SCION_B03_FIXTURE_ENDPOINT="+endpoint,
		)
		output, err := cmd.CombinedOutput()
		text := string(output)
		if expectError == "" && err != nil ||
			expectError != "" && (err == nil || !strings.Contains(strings.Join(strings.Fields(text), " "), expectError)) {
			t.Fatalf("terraform %v: %v\n%s", args, err, text)
		}
		if strings.Contains(text, fixtureSecret) {
			t.Fatal("Terraform revealed a sensitive history field or Hub error")
		}
		return text
	}
	const header = `
terraform {
  required_providers {
    scion = { source = "local/scion" }
  }
}
`
	configure := func(cron, zone, data string) {
		put(t, "main.tf", header+fmt.Sprintf(`
resource "scion_schedule" "job" {
  project_id = %q
  name = "fixture"
  cron_expr = %q
  %s
  event_type = "message"
  payload_json = jsonencode({ agentName = "fixture-agent", message = "hello" })
}
`, projectID, cron, zone)+data)
	}
	configure("19 * * * *", `time_zone = "Europe/Berlin"`, "")
	run(t, "", "validate", "-no-color")
	run(t, "", "plan", "-no-color")
	f.assertWrites(t, "")

	f.change(func() { f.fault = "lost-create" })
	if out := run(t, "Candidate import ID(s)", "apply", "-no-color", "-auto-approve"); !strings.Contains(out, projectID+"/"+scheduleID) {
		t.Fatal("uncertain POST did not report the candidate import ID")
	}
	f.assertWrites(t, "POST")
	run(t, "Invalid schedule import ID", "import", "-no-color", "scion_schedule.job", scheduleID)
	f.change(func() { f.fault = "wrong-project" })
	run(t, "did not identify a schedule in the requested scope", "import", "-no-color", "scion_schedule.job", projectID+"/"+scheduleID)
	f.change(func() { f.fault = "" })
	run(t, "", "import", "-no-color", "scion_schedule.job", projectID+"/"+scheduleID)
	f.assertWrites(t, "POST")

	configure("27 * * * *", "", "")
	run(t, "", "plan", "-no-color", "-out=update.tfplan")
	f.change(func() { f.item["name"] = "externally renamed" })
	run(t, "Schedule definition changed outside Terraform", "apply", "-no-color", "update.tfplan")
	f.assertWrites(t, "POST")
	f.change(func() {
		f.item["name"] = "fixture"
		f.item["status"], f.item["statusReason"] = "paused", "target_deleted"
		f.fault = "lost-patch"
	})
	run(t, "", "apply", "-no-color", "-auto-approve")
	f.change(func() {
		if len(f.lastBody) != 2 || f.lastBody["cronExpr"] != "27 * * * *" || f.lastBody["timeZone"] != "UTC" ||
			f.item["status"] != "paused" || f.item["statusReason"] != "target_deleted" {
			t.Fatal("PATCH did not preserve the external pause and reset the configured time zone")
		}
		f.fault = ""
	})
	f.assertWrites(t, "POST,PATCH")
	configure("27 * * * *", "", fmt.Sprintf(`
data "scion_schedule" "one" {
  project_id = %q
  id = %q
}
data "scion_schedules" "all" {
  project_id = %q
}
data "scion_schedule_history" "history" {
  project_id = %q
  schedule_id = %q
}
`, projectID, scheduleID, projectID, projectID, scheduleID))
	run(t, "", "apply", "-no-color", "-auto-approve")
	state := run(t, "", "show", "-json")
	if !strings.Contains(state, secondEventID) || !strings.Contains(state, `"status_reason":"target_deleted"`) {
		t.Fatal("Terraform did not capture paged history and observed pause reason")
	}
	run(t, "", "plan", "-no-color", "-detailed-exitcode")

	configure("27 * * * *", "", "")
	endpoint = server.URL + "/other-prefix/api/v1"
	run(t, "Hub API base differs", "plan", "-no-color", "-refresh-only")
	endpoint = server.URL + "/prefix/api/v1"
	for _, tc := range []struct{ fault, want string }{
		{"route", "retaining state"}, {"contradiction", "still visible"}, {"principal", "principal differs"},
	} {
		f.change(func() { f.fault = tc.fault })
		run(t, tc.want, "plan", "-no-color", "-refresh-only")
		run(t, "", "state", "show", "-no-color", "scion_schedule.job")
	}
	f.change(func() { f.fault = "lost-delete-retained" })
	run(t, "retaining state", "destroy", "-no-color", "-auto-approve")
	run(t, "", "state", "show", "-no-color", "scion_schedule.job")
	f.assertWrites(t, "POST,PATCH,DELETE")
	f.change(func() { f.fault = "lost-delete-committed" })
	run(t, "", "destroy", "-no-color", "-auto-approve")
	f.assertWrites(t, "POST,PATCH,DELETE,DELETE")

	f.change(func() { f.fault = "create-read" })
	run(t, "", "apply", "-no-color", "-auto-approve")
	run(t, "", "state", "show", "-no-color", "scion_schedule.job")
	f.assertWrites(t, "POST,PATCH,DELETE,DELETE,POST")
	f.change(func() { f.item, f.fault = nil, "masked" })
	run(t, "does not have project-wide visibility", "plan", "-no-color", "-refresh-only")
	f.change(func() { f.fault = "" })
	run(t, "", "apply", "-no-color", "-refresh-only", "-auto-approve")
	if state := run(t, "", "state", "list"); strings.Contains(state, "scion_schedule.job") {
		t.Fatal("confirmed absence did not remove the schedule from state")
	}
	f.assertWrites(t, "POST,PATCH,DELETE,DELETE,POST")

	t.Run("invoke", func(t *testing.T) {
		var version struct {
			Terraform string `json:"terraform_version"`
		}
		if err := json.Unmarshal([]byte(run(t, "", "version", "-json")), &version); err != nil {
			t.Fatal(err)
		}
		var major, minor int
		if _, err := fmt.Sscanf(version.Terraform, "%d.%d", &major, &minor); err != nil {
			t.Fatal(err)
		}
		if major == 1 && minor < 14 {
			t.Skip("Terraform Actions require 1.14 or later")
		}

		f.change(func() {
			f.item = map[string]any{
				"id": scheduleID, "projectId": projectID, "name": "external",
				"cronExpr": "19 * * * *", "status": "paused", "eventType": "message",
			}
		})
		put(t, "main.tf", header+fmt.Sprintf(`
action "scion_schedule_run" "manual" {
  config {
    project_id = %q
    schedule_id = %q
  }
}
`, projectID, scheduleID))
		run(t, "", "plan", "-no-color", "-invoke=action.scion_schedule_run.manual")
		f.assertWrites(t, "POST,PATCH,DELETE,DELETE,POST")
		run(t, "", "apply", "-no-color", "-auto-approve", "-invoke=action.scion_schedule_run.manual")
		f.assertWrites(t, "POST,PATCH,DELETE,DELETE,POST,run")
	})
}

func TestExplicitActionsTLS(t *testing.T) {
	f, _, client := newFixture(t)
	f.item = map[string]any{
		"id": scheduleID, "projectId": projectID, "name": "fixture",
		"cronExpr": "19 * * * *", "status": "active", "eventType": "message",
	}
	invoke := func(newAction func() action.Action, hasError bool, want string) {
		t.Helper()
		a := newAction().(*scheduleAction)
		a.client = client
		var sch action.SchemaResponse
		a.Schema(t.Context(), action.SchemaRequest{}, &sch)
		raw := tftypes.NewValue(sch.Schema.Type().TerraformType(t.Context()), map[string]tftypes.Value{
			"project_id": tftypes.NewValue(tftypes.String, projectID), "schedule_id": tftypes.NewValue(tftypes.String, scheduleID),
		})
		var messages []string
		reply := action.InvokeResponse{SendProgress: func(event action.InvokeProgressEvent) { messages = append(messages, event.Message) }}
		a.Invoke(t.Context(), action.InvokeRequest{Config: tfsdk.Config{Raw: raw, Schema: sch.Schema}}, &reply)
		for _, diagnostic := range reply.Diagnostics {
			messages = append(messages, diagnostic.Summary(), diagnostic.Detail())
		}
		result := strings.Join(messages, " ")
		if reply.Diagnostics.HasError() != hasError || !strings.Contains(result, want) || strings.Contains(result, fixtureSecret) {
			t.Fatalf("unexpected action result: %s", result)
		}
	}
	invoke(NewPauseAction, false, "active to paused")
	invoke(NewPauseAction, true, "no action was sent")
	invoke(NewRunAction, false, "accepted asynchronously")
	f.change(func() { f.fault = "failed-run" })
	invoke(NewRunAction, true, "status failed")
	f.change(func() { f.fault = "lost-run" })
	invoke(NewRunAction, true, "outcome is unknown")
	invoke(NewResumeAction, false, "paused to active")
	f.assertWrites(t, "pause,run,run,run,resume")
}
