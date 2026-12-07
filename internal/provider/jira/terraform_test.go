package jira

import (
	"archive/zip"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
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
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

const (
	testProvider = "registry.terraform.io/local/scion"
	testUser     = "00000000-0000-4000-8000-000000000001"
	testProject  = "00000000-0000-4000-8000-000000000002"
	testASA      = "00000000-0000-4000-8000-000000000003"
	testCloud    = "00000000-0000-4000-8000-000000000004"
	testSite     = "https://fixture.atlassian.net"
	testSecret   = "jira-write-only-canary-93df"
	testPrefix   = "/api/v1"
	testJira     = testPrefix + "/jira"
	testAccounts = testJira + "/service-accounts"
	testLink     = testPrefix + "/projects/" + testProject + "/jira"
)

func TestMain(m *testing.M) {
	if os.Getenv("SCION_O03_FIXTURE_PROVIDER") != "1" {
		os.Exit(m.Run())
	}
	if err := providerserver.Serve(context.Background(), func() provider.Provider { return fixtureProvider{} },
		providerserver.ServeOpts{Address: testProvider, ProtocolVersion: 6}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type fixtureProvider struct{}

func (fixtureProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
}
func (fixtureProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{}
}
func (fixtureProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	client, err := hub.New(os.Getenv("SCION_O03_FIXTURE_ENDPOINT"), "fixture-token")
	if err != nil {
		resp.Diagnostics.AddError("Fixture client", err.Error())
		return
	}
	resp.ResourceData, resp.DataSourceData, resp.ActionData = client, client, client
}
func (fixtureProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{NewConfigResource, NewServiceAccountResource, NewProjectLinkResource, NewProjectBindingResource}
}
func (fixtureProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{NewConfigDataSource, NewServiceAccountsDataSource, NewLinksDataSource, NewProjectDataSource}
}
func (fixtureProvider) Actions(context.Context) []func() action.Action {
	return []func() action.Action{NewServiceAccountVerifyAction, NewProjectVerifyAction}
}

type record = map[string]any

type jiraFixture struct {
	mu                       sync.Mutex
	uat, gateOff, authFailed bool
	cloudFailed, conflict    bool
	user                     string
	account, site            record
	access, linkUpdated      string
	bindings                 []record
	requests                 []string
	revision                 int
}

func (f *jiraFixture) updated() string {
	f.revision++
	return fmt.Sprintf("2026-01-01T00:00:00.%06dZ", f.revision+100000)
}

func (f *jiraFixture) model() record {
	linked := f.access != ""
	ready := f.site["configured"] == true
	result := record{"site_configured": ready, "cloud_id_resolved": f.site["cloud_id"] == testCloud,
		"cloud_id": f.site["cloud_id"], "linked": linked, "effective_ready": ready && linked, "mcp_available": false,
		"can_bind": !f.uat, "can_assign": !f.uat, "bindings": f.bindings}
	if linked {
		result["access_level"], result["updated"] = f.access, f.linkUpdated
		result["service_account"], result["status"] = record{"id": testASA}, record{"state": "ok"}
	}
	return result
}

func (f *jiraFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	route := r.Method + " " + r.URL.Path
	f.requests = append(f.requests, route)
	write := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if v != nil {
			_ = json.NewEncoder(w).Encode(v)
		}
	}
	fail := func(status int, code string) {
		write(status, record{"error": record{"code": code, "message": testSecret}})
	}
	if r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer fixture-token" {
		fail(500, "fixture_bad_request")
		return
	}
	if route == "GET "+testPrefix+"/auth/me" {
		kind := "interactive"
		if f.uat {
			kind = "uat"
		}
		write(200, record{"id": f.user, "principalKind": "user", "credentialKind": kind, "credentialScope": "hub"})
		return
	}
	if f.gateOff {
		fail(404, "not_found")
		return
	}
	if f.uat && r.Method != http.MethodGet {
		fail(403, "forbidden")
		return
	}
	var body record
	if r.Method == http.MethodPut || r.Method == http.MethodPost && !strings.HasSuffix(route, "/verify") {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			fail(400, "invalid_request")
			return
		}
	}
	switch route {
	case "GET " + testJira:
		write(200, f.site)
	case "PUT " + testJira:
		for _, field := range []string{"site_url", "cloud_id", "webhooks_enabled", "mcp_enabled"} {
			if value, ok := body[field]; ok {
				f.site[field] = value
			}
		}
		f.site["configured"], f.site["cloud_id"] = true, testCloud
		if f.cloudFailed {
			f.site["cloud_id"] = ""
			write(200, record{"site_url": testSite, "configured": true, "webhooks_enabled": false, "mcp_enabled": false,
				"webhook_secret_set": true, "cloud_id_error": testSecret})
			return
		}
		write(200, f.site)
	case "DELETE " + testJira:
		if f.access != "" {
			fail(409, "jira_site_has_links")
			return
		}
		f.site["site_url"], f.site["cloud_id"], f.site["configured"] = "", "", false
		f.site["webhooks_enabled"], f.site["mcp_enabled"] = false, false
		write(204, nil)
	case "GET " + testJira + "/links":
		rows := []record{}
		if f.access != "" {
			rows = append(rows, record{"project_id": testProject, "service_account_id": testASA, "access_level": f.access,
				"updated": f.linkUpdated, "bindings": f.bindings, "status": record{"state": "ok"}})
		}
		write(200, record{"links": rows, "total": len(rows)})
	case "GET " + testAccounts:
		rows := []record{}
		if f.account != nil {
			rows = append(rows, f.account)
		}
		write(200, record{"service_accounts": rows, "total": len(rows)})
	case "POST " + testAccounts:
		if body["client_secret"] != testSecret || body["mcp_api_key"] != testSecret || body["mcp_read_api_key"] != testSecret {
			fail(400, "invalid_request")
			return
		}
		f.account = record{"id": testASA, "name": body["name"], "client_id": body["client_id"], "account_id": "atlassian-account",
			"updated": f.updated(), "status": record{"state": "ok"}, "mcp_key_present": true, "mcp_read_key_present": true}
		write(201, f.account)
	case "PUT " + testAccounts + "/" + testASA:
		if body["updated"] != f.account["updated"] {
			fail(409, "version_conflict")
			return
		}
		if f.conflict {
			w.Header().Set("X-Request-ID", testSecret)
			fail(400, testSecret)
			return
		}
		if body["clear_mcp_api_key"] != true || body["client_secret"] != nil || body["mcp_read_api_key"] != nil {
			fail(400, "invalid_request")
			return
		}
		f.account["name"], f.account["updated"], f.account["mcp_key_present"] = body["name"], f.updated(), false
		write(200, f.account)
	case "DELETE " + testAccounts + "/" + testASA:
		f.account = nil
		write(204, nil)
	case "POST " + testAccounts + "/" + testASA + "/verify":
		if f.authFailed {
			f.account["status"] = record{"state": "auth_failed"}
		}
		write(200, f.account)
	case "GET " + testLink:
		write(200, f.model())
	case "PUT " + testLink:
		if f.access == "" && body["updated"] != "0001-01-01T00:00:01Z" ||
			f.access != "" && body["updated"] != f.linkUpdated || body["service_account_id"] != testASA {
			fail(409, "version_conflict")
			return
		}
		f.access, _ = body["access_level"].(string)
		f.linkUpdated = f.updated()
		write(200, f.model())
	case "DELETE " + testLink:
		f.access = ""
		f.bindings = []record{} // The Hub cascades; the provider must preflight.
		write(204, nil)
	case "POST " + testLink + "/bindings":
		key := body["jira_project_key"]
		for _, row := range f.bindings {
			if row["jira_project_key"] == key {
				write(200, record{"binding": row, "created": false, "updated": false})
				return
			}
		}
		number := 1
		if key == "SECOND" {
			number = 2
		}
		row := record{"id": fmt.Sprintf("00000000-0000-4000-8000-%012d", 100+number), "cloud_id": testCloud,
			"jira_project_id": fmt.Sprintf("%d", 10000+number), "jira_project_key": key, "state": "ok"}
		f.bindings = append(f.bindings, row)
		write(201, record{"binding": row, "created": true, "updated": false})
	case "DELETE " + testLink + "/bindings/10001", "DELETE " + testLink + "/bindings/10002":
		id := strings.TrimPrefix(r.URL.Path, testLink+"/bindings/")
		for i, row := range f.bindings {
			if row["jira_project_id"] == id {
				f.bindings = append(f.bindings[:i], f.bindings[i+1:]...)
				break
			}
		}
		write(204, nil)
	case "POST " + testLink + "/verify":
		write(200, f.model())
	default:
		fail(500, "fixture_unexpected_request")
	}
}

func TestTerraformJiraOnTLS(t *testing.T) {
	terraform, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("Terraform is required for the Jira CLI contract")
	}
	dir := t.TempDir()
	f := &jiraFixture{user: testUser, bindings: []record{}, site: record{
		"site_url": "", "cloud_id": "", "configured": false, "webhooks_enabled": false, "mcp_enabled": false, "webhook_secret_set": true}}
	server := httptest.NewTLSServer(f)
	defer server.Close()
	put := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("ca.pem", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})))
	put("terraform.rc", fmt.Sprintf(`provider_installation {
  dev_overrides { "local/scion" = %q }
  direct { exclude = ["*/*"] }
}
`, dir))
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(dir, "terraform-provider-scion")); err != nil {
		t.Fatal(err)
	}
	env := []string{}
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "TF_") && !strings.HasPrefix(entry, "SSL_CERT_FILE=") &&
			!strings.HasPrefix(entry, "CHECKPOINT_DISABLE=") && !strings.HasPrefix(entry, "GOMAXPROCS=") {
			env = append(env, entry)
		}
	}
	env = append(env, "SCION_O03_FIXTURE_PROVIDER=1", "SCION_O03_FIXTURE_ENDPOINT="+server.URL,
		"TF_CLI_CONFIG_FILE="+filepath.Join(dir, "terraform.rc"), "SSL_CERT_FILE="+filepath.Join(dir, "ca.pem"),
		"CHECKPOINT_DISABLE=1", "GOMAXPROCS=2", "TF_VAR_secret="+testSecret, "TF_LOG=TRACE", "TF_LOG_PATH="+filepath.Join(dir, "trace.log"))
	run := func(expected string, args ...string) []byte {
		t.Helper()
		optionIndex := 1
		if args[0] == "state" {
			optionIndex = 2
		}
		command := append([]string{}, args[:optionIndex]...)
		command = append(command, "-no-color")
		command = append(command, args[optionIndex:]...)
		cmd := exec.Command(terraform, command...)
		cmd.Dir, cmd.Env = dir, env
		out, err := cmd.CombinedOutput()
		ok := err == nil
		var exit *exec.ExitError
		if expected == "no changes" {
			ok = err == nil && (strings.Contains(string(out), "No changes.") || strings.Contains(string(out), "Infrastructure is up-to-date."))
		} else if expected != "" {
			ok = errors.As(err, &exit) && strings.Contains(strings.Join(strings.Fields(string(out)), " "), expected)
		}
		assertNoSecret(t, "Terraform output", out)
		for _, name := range []string{"trace.log", "terraform.tfstate", "terraform.tfstate.backup"} {
			contents, readErr := os.ReadFile(filepath.Join(dir, name))
			if readErr == nil {
				assertNoSecret(t, name, contents)
			} else if !os.IsNotExist(readErr) {
				t.Fatal(readErr)
			}
		}
		if !ok {
			t.Fatalf("terraform %v: expected %q, got %v\n%s", args, expected, err, out)
		}
		return out
	}

	var version struct {
		Terraform string `json:"terraform_version"`
	}
	if err := json.Unmarshal(run("", "version", "-json"), &version); err != nil {
		t.Fatal(err)
	}
	var major, minor int
	if _, err := fmt.Sscanf(version.Terraform, "%d.%d", &major, &minor); err != nil {
		t.Fatalf("Invalid Terraform version %q: %v", version.Terraform, err)
	}
	supportsActions := major > 1 || (major == 1 && minor >= 14)
	t.Logf("Terraform %s (action contract: %t)", version.Terraform, supportsActions)
	if supportsActions {
		put("verify.tf", fmt.Sprintf(`
action "scion_project_jira_verify" "link" {
  config { project_id = %q }
}
action "scion_jira_service_account_verify" "account" {
  config { id = %q }
}
`, testProject, testASA))
	}

	config := func(name, access string, version int, includeBindings bool) {
		t.Helper()
		hcl := fmt.Sprintf(`
terraform {
  required_providers { scion = { source = "local/scion" } }
}
variable "secret" {
  type = string
  ephemeral = true
  sensitive = true
}
resource "scion_jira_config" "site" {
  site_url = %q
}
resource "scion_jira_service_account" "account" {
  name = %q
  client_id = "fixture-client"
  client_secret_wo = var.secret
  client_secret_wo_version = 1
  mcp_api_key_wo = var.secret
  mcp_api_key_wo_version = %d
  mcp_read_api_key_wo = var.secret
  mcp_read_api_key_wo_version = 1
}
resource "scion_project_jira_link" "link" {
  project_id = %q
  service_account_id = scion_jira_service_account.account.id
  access_level = %q
  depends_on = [scion_jira_config.site]
}
data "scion_jira_config" "site" {}
data "scion_jira_service_accounts" "all" {}
data "scion_jira_links" "all" {}
data "scion_project_jira" "link" {
  project_id = %q
}
`, testSite, name, version, testProject, access, testProject)
		if includeBindings {
			hcl += `
resource "scion_project_jira_binding" "first" {
  project_id = scion_project_jira_link.link.project_id
  jira_project_key = "FIRST"
}
resource "scion_project_jira_binding" "second" {
  project_id = scion_project_jira_link.link.project_id
  jira_project_key = "SECOND"
}
`
		}
		put("main.tf", hcl)
	}
	assertRequests := func(check func() bool, detail string) {
		t.Helper()
		f.mu.Lock()
		defer f.mu.Unlock()
		if !check() {
			t.Fatalf("%s; requests: %v", detail, f.requests)
		}
	}
	mutate := func(change func()) { f.mu.Lock(); defer f.mu.Unlock(); change() }

	config("account", "read", 1, true)
	mutate(func() { f.cloudFailed = true })
	run("did not confirm Jira configuration or Cloud ID resolution", "apply", "-auto-approve", "-target=scion_jira_config.site")
	// Reset the local fixture after an intentionally partial write.
	mutate(func() {
		f.cloudFailed = false
		f.site["site_url"], f.site["configured"] = "", false
	})
	run("", "plan", "-out=plan.tfplan")
	assertPlanNoSecret(t, filepath.Join(dir, "plan.tfplan"))
	run("", "apply", "plan.tfplan")
	assertRequests(func() bool { return f.account != nil && f.access == "read" && len(f.bindings) == 2 }, "Initial apply must create the account, link and both bindings")
	run("no changes", "plan")

	config("account-renamed", "read_write", 0, true)
	mutate(func() { f.uat = true; f.requests = nil })
	run("requires a previously supplied Scion interactive session", "apply", "-auto-approve")
	if supportsActions {
		run("requires a previously supplied Scion interactive session", "apply", "-auto-approve", "-invoke=action.scion_project_jira_verify.link")
		run("requires a previously supplied Scion interactive session", "apply", "-auto-approve", "-invoke=action.scion_jira_service_account_verify.account")
	}
	assertRequests(func() bool {
		read := false
		for _, req := range f.requests {
			if !strings.HasPrefix(req, "GET ") {
				return false
			}
			read = read || req == "GET "+testAccounts
		}
		return read
	}, "A UAT must read metadata without making any writes or verify requests")

	mutate(func() { f.uat = false; f.conflict = true })
	run("Cannot update Jira service account", "apply", "-auto-approve")
	mutate(func() { f.conflict = false })
	run("", "plan", "-out=stale.tfplan")
	assertPlanNoSecret(t, filepath.Join(dir, "stale.tfplan"))
	mutate(func() { f.linkUpdated = f.updated(); f.requests = nil })
	run("The Jira object changed since refresh", "apply", "stale.tfplan")
	assertRequests(func() bool {
		for _, req := range f.requests {
			if req == "PUT "+testLink {
				return false
			}
		}
		return f.access == "read"
	}, "An out-of-date plan must not update the link")
	run("", "apply", "-auto-approve")
	assertRequests(func() bool {
		return f.account["name"] == "account-renamed" && f.account["mcp_key_present"] == false && f.access == "read_write" && len(f.bindings) == 2
	}, "CAS updates must preserve neighboring bindings and the read key")

	if supportsActions {
		run("", "apply", "-auto-approve", "-invoke=action.scion_project_jira_verify.link")
		run("", "apply", "-auto-approve", "-invoke=action.scion_jira_service_account_verify.account")
		mutate(func() { f.authFailed = true })
		run("did not report successful Jira service account verification", "apply", "-auto-approve", "-invoke=action.scion_jira_service_account_verify.account")
	}

	mutate(func() { f.user = testCloud })
	run("Jira caller changed", "plan")
	mutate(func() { f.user = testUser })

	mutate(func() { f.gateOff = true; f.requests = nil })
	run("a 404 does not establish absence", "plan")
	assertRequests(func() bool {
		for _, req := range f.requests {
			if !strings.HasPrefix(req, "GET ") {
				return false
			}
		}
		return true
	}, "An ambiguous 404 must not trigger mutation")
	mutate(func() { f.gateOff = false; f.requests = nil })
	run("", "state", "rm", "scion_project_jira_binding.first")
	run("", "import", "scion_project_jira_binding.first", testProject+"/10001")
	// Unmanaged bindings still block the link's cascading delete.
	run("", "state", "rm", "scion_project_jira_binding.first", "scion_project_jira_binding.second")
	run("Jira project link still has bindings", "destroy", "-auto-approve", "-target=scion_project_jira_link.link")
	// Simulate a project link managed outside this Terraform state.
	run("", "state", "rm", "scion_project_jira_link.link")
	run("jira_site_has_links", "destroy", "-auto-approve", "-target=scion_jira_config.site")
	run("", "import", "scion_project_jira_link.link", testProject)
	run("", "import", "scion_project_jira_binding.first", testProject+"/10001")
	run("", "import", "scion_project_jira_binding.second", testProject+"/10002")
	assertRequests(func() bool { return len(f.bindings) == 2 }, "Refusing an unsafe delete must preserve both bindings")
	run("", "destroy", "-auto-approve", "-target=scion_project_jira_binding.first")
	assertRequests(func() bool {
		return len(f.bindings) == 1 && f.bindings[0]["jira_project_id"] == "10002"
	}, "Deleting by numeric Jira project ID must preserve the neighbor")

	for _, entry := range []struct{ address, id string }{
		{"scion_jira_config.site", "hub"},
		{"scion_jira_service_account.account", testASA},
		{"scion_project_jira_link.link", testProject},
	} {
		run("", "state", "rm", entry.address)
		mutate(func() { f.requests = nil })
		run("", "import", entry.address, entry.id)
		assertRequests(func() bool {
			for _, req := range f.requests {
				if !strings.HasPrefix(req, "GET ") {
					return false
				}
			}
			return true
		}, "Import must not mutate remote objects")
	}
	run("", "destroy", "-auto-approve")
	assertRequests(func() bool {
		return f.account == nil && f.access == "" && len(f.bindings) == 0 &&
			f.site["configured"] == false && f.site["webhook_secret_set"] == true
	}, "Destroy must confirm removal and keep the webhook secret setting")
}

func assertNoSecret(t *testing.T, name string, contents []byte) {
	t.Helper()
	if strings.Contains(string(contents), testSecret) {
		t.Fatalf("write-only credential persisted in %s", name)
	}
}

func assertPlanNoSecret(t *testing.T, filename string) {
	t.Helper()
	reader, err := zip.OpenReader(filename)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	for _, file := range reader.File {
		r, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		contents, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		assertNoSecret(t, "saved plan entry "+file.Name, contents)
	}
}
