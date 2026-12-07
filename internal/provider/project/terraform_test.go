package project_test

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
	"strings"
	"sync"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/project"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

const (
	providerAddress = "registry.terraform.io/mumme-it/scion"
	fixtureToken    = "project-fixture-token"
	fixtureID       = "b174ffc0-584f-4d62-a75f-9bea9f66b84a"
	fixtureUserID   = "12c17c97-a28a-4e31-8ea6-3a929ab83636"
)

func TestMain(m *testing.M) {
	if os.Getenv("SCION_PROJECT_TEST_PLUGIN") == "1" {
		err := providerserver.Serve(context.Background(), func() provider.Provider { return fixtureProvider{} },
			providerserver.ServeOpts{Address: providerAddress, ProtocolVersion: 6})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

type fixtureProvider struct{}

func (fixtureProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
}

func (fixtureProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}

func (fixtureProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	client, err := hub.New(os.Getenv("SCION_PROJECT_TEST_HUB"), os.Getenv("SCION_PROJECT_TEST_TOKEN"))
	if err != nil {
		resp.Diagnostics.AddError("Fixture client", err.Error())
		return
	}
	resp.ResourceData = client
	resp.DataSourceData = client
}

func (fixtureProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{project.NewResource}
}

func (fixtureProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		project.NewProjectsDataSource, project.NewExportInventoryDataSource, project.NewImportChecklistDataSource,
	}
}

func terraformFixture(t *testing.T, handler http.HandlerFunc) func(bool, ...string) string {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+fixtureToken {
			t.Error("missing fixture Authorization")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return terraformRunner(t, func() (string, string) { return server.URL, fixtureToken }, server.Certificate())
}

func terraformRunner(t *testing.T, connection func() (string, string), roots ...*x509.Certificate) func(bool, ...string) string {
	t.Helper()
	terraform, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("Terraform CLI is not on PATH")
	}
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.Mkdir(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(binDir, "terraform-provider-scion")); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, dir, "terraform.rc", fmt.Sprintf(`provider_installation {
  dev_overrides { %q = %q }
  direct {}
}
`, providerAddress, binDir))
	var rootPEM []byte
	for _, root := range roots {
		rootPEM = append(rootPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: root.Raw})...)
	}
	writeFixture(t, dir, "root.pem", string(rootPEM))
	env := append(os.Environ(),
		"SCION_PROJECT_TEST_PLUGIN=1",
		"SSL_CERT_FILE="+filepath.Join(dir, "root.pem"),
		"TF_CLI_CONFIG_FILE="+filepath.Join(dir, "terraform.rc"),
		"TF_IN_AUTOMATION=1",
	)
	return func(success bool, args ...string) string {
		t.Helper()
		if args[0] == "configure-fixture" {
			writeFixture(t, dir, "main.tf", `terraform {
  required_providers {
    scion = { source = "mumme-it/scion" }
  }
}
`+args[1])
			return ""
		}
		cmd := exec.CommandContext(t.Context(), terraform, args...)
		endpoint, token := connection()
		cmd.Dir = dir
		cmd.Env = append(append([]string(nil), env...), "SCION_PROJECT_TEST_HUB="+endpoint, "SCION_PROJECT_TEST_TOKEN="+token)
		output, err := cmd.CombinedOutput()
		if (err == nil) != success {
			t.Fatalf("terraform %s: %v\n%s", strings.Join(args, " "), err, output)
		}
		return string(output)
	}
}

func writeFixture(t *testing.T, dir, name, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

type projectFixture struct {
	mu             sync.Mutex
	record         map[string]any
	calls          []string
	bodies         []map[string]any
	markCode       int
	deleteCode     int
	stillPresent   bool
	allowedActions []string
}

func (f *projectFixture) handler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/api/v1/auth/me" {
		fmt.Fprintf(w, `{"id":%q,"principalKind":"user","credentialKind":"interactive","credentialScope":"hub"}`, fixtureUserID)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	route := strings.TrimPrefix(r.URL.Path, "/api/v1/")
	item := "projects/" + fmt.Sprint(f.record["id"])
	call := r.Method + " "
	switch {
	case route == "projects" && r.Method == http.MethodPost:
		call += "collection"
	case route == item:
		call += "item"
	case route == item+"/set-template" && r.Method == http.MethodPost:
		call += "marker"
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	f.calls = append(f.calls, call)
	body := make(map[string]any)
	if r.Method == http.MethodPatch || r.Method == http.MethodPost {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.bodies = append(f.bodies, body)
	}
	switch call {
	case "POST collection":
		f.record = map[string]any{
			"id": body["id"], "name": body["name"], "slug": "fixture",
			"labels": map[string]any{"scion.dev/project-origin": "hub"},
		}
		if labels, ok := body["labels"].(map[string]any); ok {
			for key, value := range labels {
				f.record["labels"].(map[string]any)[key] = value
			}
		}
		w.WriteHeader(http.StatusCreated)
	case "GET item":
		if f.record["deleted"] == true {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"code":"not_found","message":"Resource not found"}}`)
			return
		}
		if f.allowedActions != nil {
			f.record["_capabilities"] = map[string][]string{"actions": f.allowedActions}
		}
	case "PATCH item":
		for key, value := range body {
			f.record[key] = value
		}
	case "POST marker":
		if f.markCode != 0 {
			w.WriteHeader(f.markCode)
			fmt.Fprint(w, `{"error":{"code":"conflict","message":"cannot mark project as template while agents exist"}}`)
			return
		}
		labels := f.record["labels"].(map[string]any)
		if body["isTemplate"] == true {
			labels["scion.io/template"] = "true"
		} else {
			delete(labels, "scion.io/template")
		}
	case "DELETE item":
		if r.URL.RawQuery != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.record["deleted"] = !f.stillPresent
		w.WriteHeader(f.deleteCode)
		if f.deleteCode == http.StatusOK {
			fmt.Fprint(w, `{"storageKept":[{"code":"shared-project-storage","message":"storage-path-must-not-leak"}]}`)
		}
		return
	}
	_ = json.NewEncoder(w).Encode(f.record)
}

func (f *projectFixture) mutations() ([]string, []map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var calls []string
	for _, call := range f.calls {
		if !strings.HasPrefix(call, "GET ") {
			calls = append(calls, call)
		}
	}
	return calls, append([]map[string]any{}, f.bodies...)
}

func TestTerraformProjectLifecycle(t *testing.T) {
	for _, deleteCode := range []int{204, 200} {
		t.Run(fmt.Sprint(deleteCode), func(t *testing.T) {
			fixture := &projectFixture{deleteCode: deleteCode}
			run := terraformFixture(t, fixture.handler)
			run(true, "configure-fixture", `resource "scion_project" "example" {
  name = "Fixture"
  labels = { team = "one" }
  is_template = true
}
output "id" { value = scion_project.example.id }
`)
			run(true, "apply", "-auto-approve", "-no-color")
			id := strings.Trim(strings.TrimSpace(run(true, "output", "-no-color", "id")), `"`)
			run(true, "plan", "-detailed-exitcode", "-no-color")
			run(true, "configure-fixture", `resource "scion_project" "example" {
  name = "Renamed"
  labels = { team = "two" }
}`)
			run(true, "apply", "-auto-approve", "-no-color")
			run(true, "state", "rm", "scion_project.example")
			run(true, "import", "-no-color", "scion_project.example", id)
			run(true, "plan", "-detailed-exitcode", "-no-color")
			out := run(true, "destroy", "-auto-approve", "-no-color")
			if strings.Contains(out, "storage-path-must-not-leak") ||
				strings.Contains(out, "shared-project-storage") != (deleteCode == 200) {
				t.Fatalf("wrong storage report:\n%s", out)
			}
			if state := run(true, "state", "list"); strings.TrimSpace(state) != "" {
				t.Fatalf("project still in state: %s", state)
			}
			calls, bodies := fixture.mutations()
			if !reflect.DeepEqual(calls, []string{"POST collection", "POST marker", "PATCH item", "DELETE item"}) {
				t.Fatalf("wrong mutations: %v", calls)
			}
			wantCreate := map[string]any{"id": id, "name": "Fixture", "labels": map[string]any{"team": "one"}}
			wantPatch := map[string]any{"name": "Renamed", "labels": map[string]any{
				"team": "two", "scion.io/template": "true", "scion.dev/project-origin": "hub",
			}}
			if !reflect.DeepEqual(bodies, []map[string]any{wantCreate, {"isTemplate": true}, wantPatch}) {
				t.Fatalf("wrong write bodies: %#v", bodies)
			}
		})
	}
}

func TestTerraformProjectRetainsPartialCreation(t *testing.T) {
	fixture := &projectFixture{markCode: http.StatusConflict, deleteCode: http.StatusNoContent}
	run := terraformFixture(t, fixture.handler)
	run(true, "configure-fixture", `resource "scion_project" "example" {
  name = "Fixture"
  is_template = true
}
`)
	out := run(false, "apply", "-auto-approve", "-no-color")
	if !strings.Contains(out, "Scion project exists but creation is incomplete") || !strings.Contains(out, "HTTP 409") {
		t.Fatal(out)
	}
	fixture.mu.Lock()
	id := fixture.record["id"].(string)
	fixture.mu.Unlock()
	if !strings.Contains(run(true, "state", "pull"), id) {
		t.Fatal("Terraform did not retain the created project UUID")
	}
	out = run(false, "apply", "-auto-approve", "-no-color")
	if !strings.Contains(out, "project deletion blocked") {
		t.Fatal(out)
	}
	if calls, _ := fixture.mutations(); !reflect.DeepEqual(calls, []string{"POST collection", "POST marker"}) {
		t.Fatalf("partial creation triggered extra mutations: %v", calls)
	}
}

func TestTerraformProjectDoesNotRepeatUnconfirmedCascade(t *testing.T) {
	for _, present := range []bool{false, true} {
		t.Run(fmt.Sprint(present), func(t *testing.T) {
			fixture := &projectFixture{
				record:     map[string]any{"id": fixtureID, "name": "Fixture", "slug": "fixture"},
				deleteCode: http.StatusInternalServerError, stillPresent: present,
			}
			run := terraformFixture(t, fixture.handler)
			run(true, "configure-fixture", `resource "scion_project" "example" { name = "Fixture" }`)
			run(true, "import", "-no-color", "scion_project.example", fixtureID)
			out := run(false, "destroy", "-auto-approve", "-no-color")
			if !strings.Contains(out, "project deletion outcome unconfirmed") || strings.Contains(out, "HTTP 404") == present {
				t.Fatal(out)
			}
			state := run(true, "state", "pull")
			if !strings.Contains(state, fixtureID) || !strings.Contains(state, "deletion_unconfirmed") {
				t.Fatal("Terraform did not retain the unconfirmed project and its recovery status")
			}
			run(false, "destroy", "-auto-approve", "-no-color", "-refresh=false")
			if calls, _ := fixture.mutations(); !reflect.DeepEqual(calls, []string{"DELETE item"}) {
				t.Fatalf("unconfirmed deletion triggered extra mutations: %v", calls)
			}
		})
	}
}

func TestTerraformProjectTemplateUpdate(t *testing.T) {
	for _, cloneAllowed := range []bool{false, true} {
		t.Run(fmt.Sprint(cloneAllowed), func(t *testing.T) {
			fixture := &projectFixture{
				record:         map[string]any{"id": fixtureID, "name": "Fixture", "slug": "fixture", "labels": map[string]any{"scion.io/template": "true", "team": "other"}},
				allowedActions: []string{"read", "update"},
			}
			if cloneAllowed {
				fixture.allowedActions = append(fixture.allowedActions, "clone")
			}
			run := terraformFixture(t, fixture.handler)
			run(true, "configure-fixture", `resource "scion_project" "example" {
  name = "Renamed"
  is_template = false
}
`)
			run(true, "import", "-no-color", "scion_project.example", fixtureID)
			out := run(cloneAllowed, "apply", "-auto-approve", "-no-color")
			calls, bodies := fixture.mutations()
			if cloneAllowed {
				if !reflect.DeepEqual(calls, []string{"PATCH item", "POST marker"}) ||
					!reflect.DeepEqual(bodies, []map[string]any{{"name": "Renamed"}, {"isTemplate": false}}) {
					t.Fatalf("wrong partial PATCH or marker write: %v %#v", calls, bodies)
				}
				if !strings.Contains(run(true, "state", "pull"), `"team": "other"`) {
					t.Fatal("metadata PATCH or marker write removed an unrelated custom label")
				}
				run(true, "plan", "-detailed-exitcode", "-no-color")
			} else if len(calls) != 0 || !strings.Contains(out, "project.update and project.clone") {
				t.Fatalf("missing rights should block both mutations: %v\n%s", calls, out)
			}
		})
	}
}

func TestTerraformProjectKeepsMetadataWhenTemplateUpdateFails(t *testing.T) {
	fixture := &projectFixture{
		record:         map[string]any{"id": fixtureID, "name": "Fixture", "slug": "fixture", "labels": map[string]any{}},
		allowedActions: []string{"read", "update", "clone"},
		markCode:       http.StatusConflict,
	}
	run := terraformFixture(t, fixture.handler)
	run(true, "configure-fixture", `resource "scion_project" "example" {
  name = "Renamed"
  is_template = true
}
`)
	run(true, "import", "-no-color", "scion_project.example", fixtureID)
	out := run(false, "apply", "-auto-approve", "-no-color")
	if !strings.Contains(out, "Scion project update incomplete") || !strings.Contains(out, "HTTP 409") {
		t.Fatal(out)
	}
	state := run(true, "state", "pull")
	if !strings.Contains(state, `"name": "Renamed"`) || !strings.Contains(state, `"is_template": false`) {
		t.Fatal("Terraform did not retain the applied metadata and previous template marker")
	}
	fixture.mu.Lock()
	fixture.markCode = 0
	fixture.mu.Unlock()
	run(true, "apply", "-auto-approve", "-no-color")
	if calls, _ := fixture.mutations(); !reflect.DeepEqual(calls, []string{"PATCH item", "POST marker", "POST marker"}) {
		t.Fatalf("new apply should update only the template marker: %v", calls)
	}
}

func TestTerraformProjectViewsReadOnly(t *testing.T) {
	const cursor = "a+/=opaque"
	run := terraformFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("data source issued a mutation: %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		query := r.URL.Query()
		switch r.URL.Path {
		case "/api/v1/projects":
			if query.Get("isTemplate") != "false" {
				t.Error("default filter did not select non-template projects")
			}
			switch query.Get("cursor") {
			case "":
				fmt.Fprintf(w, `{"projects":[{"id":%q,"name":"Fixture","slug":"fixture"}],"nextCursor":%q,"totalCount":2}`, fixtureID, cursor)
			case cursor:
				fmt.Fprint(w, `{"projects":[{"id":"d402f43b-396d-49d5-bd48-f27259c52b22","name":"Other","slug":"other"}],"totalCount":2}`)
			default:
				t.Error("cursor changed")
				w.WriteHeader(http.StatusBadRequest)
			}
		case "/api/v1/projects/" + fixtureID + "/export-inventory":
			if query.Get("include") != "template:review" {
				t.Error("expected selected item")
			}
			fmt.Fprint(w, `{"items":[{"id":"template:review","kind":"template","slug":"review","mode":"full","defaultSelected":false,"selected":true,"fileCount":7,"content":"state-must-not-store-this"}],"metadataDefaults":{"name":"fixture"},"requirements":{"integrations":["github"]},"warnings":["state-must-not-store-this"]}`)
		case "/api/v1/projects/" + fixtureID + "/import-checklist":
			fmt.Fprint(w, `{"checklist":[{"kind":"secret","key":"CREDENTIAL","secretType":"environment","value":"state-must-not-store-this"}]}`)
		default:
			t.Errorf("unexpected route: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	config := fmt.Sprintf(`
data "scion_projects" "list" {}
data "scion_project_export_inventory" "inventory" {
  project_id = %q
  include = ["template:review"]
}
data "scion_project_import_checklist" "checklist" {
  project_id = %q
}
output "project_count" { value = length(data.scion_projects.list.projects) }
output "file_count" { value = data.scion_project_export_inventory.inventory.items[0].file_count }
output "warning_count" { value = data.scion_project_export_inventory.inventory.warning_count }
output "checklist_key" { value = data.scion_project_import_checklist.checklist.checklist[0].key }
`, fixtureID, fixtureID)
	run(true, "configure-fixture", config)
	run(true, "apply", "-auto-approve", "-no-color")
	for key, want := range map[string]string{"project_count": "2", "file_count": "7", "warning_count": "1", "checklist_key": `"CREDENTIAL"`} {
		if got := strings.TrimSpace(run(true, "output", "-no-color", key)); got != want {
			t.Errorf("output %s = %q, want %q", key, got, want)
		}
	}
	if strings.Contains(run(true, "state", "pull"), "state-must-not-store-this") {
		t.Fatal("data source retained unmodeled content or raw warning text")
	}
}
