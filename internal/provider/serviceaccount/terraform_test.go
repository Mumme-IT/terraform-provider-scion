package serviceaccount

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
	"slices"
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
	fixtureProvider     = "registry.terraform.io/mumme-it/scion"
	fixtureUser         = "00000000-0000-0000-0000-000000000001"
	fixtureProject      = "00000000-0000-0000-0000-000000000002"
	fixtureUserSA       = "00000000-0000-0000-0000-000000000003"
	fixtureEmail        = "worker@gcp-project.iam.gserviceaccount.com"
	fixtureFlat         = "/api/v1/gcp-service-accounts"
	fixtureNested       = "/api/v1/projects/" + fixtureProject + "/gcp-service-accounts"
	fixtureToken        = "fixture-token"
	fixtureRotatedToken = "fixture-rotated-token"
	cloudScope          = "https://www.googleapis.com/auth/cloud-platform"
)

// TestMain lets the Terraform CLI launch this binary as an isolated fixture
// provider. The fixture registers only this package and uses the real Hub client.
func TestMain(m *testing.M) {
	if os.Getenv("SCION_K03_FIXTURE_PROVIDER") != "1" {
		os.Exit(m.Run())
	}
	if err := providerserver.Serve(context.Background(), func() provider.Provider { return fixtureScion{} },
		providerserver.ServeOpts{Address: fixtureProvider, ProtocolVersion: 6}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type fixtureScion struct{}

func (fixtureScion) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
}

func (fixtureScion) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{}
}

func (fixtureScion) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	client, err := hub.New(os.Getenv("SCION_K03_FIXTURE_ENDPOINT"), os.Getenv("SCION_K03_FIXTURE_TOKEN"))
	if err != nil {
		resp.Diagnostics.AddError("Fixture client", err.Error())
		return
	}
	resp.ResourceData = client
	resp.DataSourceData = client
	resp.ActionData = client
}

func (fixtureScion) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{NewResource}
}

func (fixtureScion) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{NewDataSource}
}

func (fixtureScion) Actions(context.Context) []func() action.Action {
	return []func() action.Action{NewVerifyAction}
}

// The TLS fixture follows Scion 8333e761, including project reachability of
// hub registrations and the absence of user-scoped collection operations.
type fixtureHub struct {
	t                 *testing.T
	server            *httptest.Server
	mu                sync.Mutex
	accounts          map[string]registration
	requests          []string
	nextID            int
	override          func(http.ResponseWriter, *http.Request) bool
	autoVerifyFailure bool
}

func setupFixtureHub(t *testing.T) *fixtureHub {
	t.Helper()
	f := &fixtureHub{t: t, accounts: make(map[string]registration), nextID: 10}
	f.accounts[fixtureUserSA] = fixtureRegistration(locator{scope: userScope, scopeID: fixtureUser, id: fixtureUserSA})
	f.server = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

func fixtureRegistration(target locator) registration {
	return registration{
		registrationSpec: registrationSpec{Email: fixtureEmail, ProjectID: "gcp-project", Scopes: []string{cloudScope}},
		ID:               target.id, Scope: target.scope, ScopeID: target.scopeID, CreatedBy: fixtureUser,
		Managed: new(bool), Verified: new(bool),
	}
}

func (f *fixtureHub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI())
	if token := r.Header.Get("Authorization"); token != "Bearer "+fixtureToken && token != "Bearer "+fixtureRotatedToken {
		f.t.Error("missing the fixture Bearer token")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if f.override != nil && f.override(w, r) {
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/api/v1/auth/me" {
		writeFixtureJSON(w, http.StatusOK, map[string]string{"id": fixtureUser, "principalKind": "user"})
		return
	}
	flat := strings.HasPrefix(r.URL.Path, fixtureFlat)
	nested := strings.HasPrefix(r.URL.Path, fixtureNested)
	if !flat && !nested {
		f.t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotFound)
		return
	}
	scope, scopeID, route := hubScope, "hub-instance-provenance", fixtureFlat
	if nested {
		scope, scopeID, route = projectScope, fixtureProject, fixtureNested
	}
	if r.URL.Path == route {
		wantQuery := ""
		if flat {
			wantQuery = "scope=hub"
		}
		if r.URL.RawQuery != wantQuery {
			f.t.Errorf("scope widened or changed: %s", r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.Method {
		case http.MethodGet:
			items := make([]registration, 0)
			for _, row := range f.accounts {
				if row.Scope == scope {
					items = append(items, row)
				}
			}
			writeFixtureJSON(w, http.StatusOK, map[string]any{"items": items})
			return
		case http.MethodPost:
			var body registrationSpec
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Email == "" {
				f.t.Errorf("invalid create DTO: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			id := fmt.Sprintf("00000000-0000-0000-0000-%012d", f.nextID)
			f.nextID++
			row := fixtureRegistration(locator{scope: scope, scopeID: scopeID, id: id})
			row.Email = body.Email
			row.DisplayName = body.DisplayName
			if body.ProjectID != "" {
				row.ProjectID = body.ProjectID
			}
			if len(body.Scopes) != 0 {
				row.Scopes = body.Scopes
			}
			if f.autoVerifyFailure {
				row.VerificationStatus = "failed"
			}
			f.accounts[id] = row
			writeFixtureJSON(w, http.StatusCreated, struct {
				registration
				VerificationFailed bool `json:"verificationFailed,omitempty"`
			}{row, f.autoVerifyFailure})
			return
		}
	}
	id, operation, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, route+"/"), "/")
	if !canonicalUUID.MatchString(id) || r.URL.RawQuery != "" {
		f.t.Errorf("unexpected item, operation, or query: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if operation != "" && operation != "verify" {
		f.t.Errorf("unsupported operation: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	row, found := f.accounts[id]
	if !found || (flat && row.Scope == projectScope) || (nested && row.Scope == userScope) {
		writeFixtureError(w, http.StatusNotFound, "not_found", "GCP Service Account not found")
		return
	}
	switch {
	case r.Method == http.MethodGet && operation == "":
		writeFixtureJSON(w, http.StatusOK, row)
	case r.Method == http.MethodDelete && operation == "":
		delete(f.accounts, id)
		writeFixtureJSON(w, http.StatusOK, map[string]any{
			"deleted": true,
			"impact":  map[string]string{"serviceAccountId": id},
		})
	case r.Method == http.MethodPost && operation == "verify":
		verified := true
		row.Verified, row.VerificationStatus = &verified, "verified"
		f.accounts[id] = row
		writeFixtureJSON(w, http.StatusOK, row)
	default:
		f.t.Errorf("unexpected method: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *fixtureHub) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

func (f *fixtureHub) writes() []string {
	var writes []string
	for _, line := range f.calls() {
		if !strings.HasPrefix(line, "GET ") {
			writes = append(writes, line)
		}
	}
	slices.Sort(writes)
	return writes
}

func writeFixtureJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}

func writeFixtureError(w http.ResponseWriter, status int, code, message string) {
	writeFixtureJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func (f *fixtureHub) id(scope string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, row := range f.accounts {
		if row.Scope == scope {
			return id
		}
	}
	f.t.Fatalf("no fixture registration in %s scope", scope)
	return ""
}

func (f *fixtureHub) client() *hub.Client {
	f.t.Helper()
	certs := x509.NewCertPool()
	certs.AddCert(f.server.Certificate())
	client, err := hub.NewWithRootCAs(f.server.URL, fixtureToken, certs)
	if err != nil {
		f.t.Fatal(err)
	}
	return client
}

type terraformFixture struct {
	t        *testing.T
	exe, dir string
	env      []string
}

func terraformCLI(t *testing.T, f *fixtureHub) terraformFixture {
	t.Helper()
	terraform, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("Terraform CLI not on PATH")
	}
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "terraform-provider-scion_v0.1.0"),
		"#!/bin/sh\nexec \"$SCION_K03_FIXTURE_TEST_BINARY\" \"$@\"\n", 0700)
	cliConfig := filepath.Join(dir, "terraform.rc")
	writeTestFile(t, cliConfig, fmt.Sprintf("provider_installation {\n dev_overrides { %q = %q }\n direct {}\n}\n", fixtureProvider, dir), 0600)
	tf := terraformFixture{t: t, exe: terraform, dir: dir, env: append(os.Environ(),
		"TF_CLI_CONFIG_FILE="+cliConfig, "CHECKPOINT_DISABLE=1", "SCION_K03_FIXTURE_PROVIDER=1",
		"SCION_K03_FIXTURE_TEST_BINARY="+testBinary, "SCION_K03_FIXTURE_TOKEN="+fixtureToken)}
	return tf.withHub(f)
}

func (tf terraformFixture) withHub(f *fixtureHub) terraformFixture {
	tf.t.Helper()
	certPath := filepath.Join(tf.t.TempDir(), "root.pem")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.server.Certificate().Raw})
	writeTestFile(tf.t, certPath, string(cert), 0600)
	tf.env = append(slices.Clone(tf.env), "SSL_CERT_FILE="+certPath, "SCION_K03_FIXTURE_ENDPOINT="+f.server.URL)
	return tf
}

func (tf terraformFixture) config(body string) {
	tf.t.Helper()
	writeTestFile(tf.t, filepath.Join(tf.dir, "main.tf"), `terraform {
  required_providers {
    scion = { source = "mumme-it/scion" }
  }
}
`+body, 0600)
}

func (tf terraformFixture) run(wantCode int, args ...string) string {
	tf.t.Helper()
	cmd := exec.Command(tf.exe, args...)
	cmd.Dir, cmd.Env = tf.dir, tf.env
	out, err := cmd.CombinedOutput()
	gotCode := 0
	if exit, ok := err.(*exec.ExitError); ok {
		gotCode = exit.ExitCode()
	} else if err != nil {
		tf.t.Fatal(err)
	}
	if gotCode != wantCode {
		tf.t.Fatalf("terraform %s: exit %d, want %d\n%s", strings.Join(args, " "), gotCode, wantCode, out)
	}
	return string(out)
}

func writeTestFile(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func contains(t *testing.T, output, text string) {
	t.Helper()
	if !strings.Contains(output, text) {
		t.Fatalf("output must contain %q:\n%s", text, output)
	}
}

func TestTerraformRegistrationLifecycle(t *testing.T) {
	f := setupFixtureHub(t)
	f.mu.Lock()
	f.autoVerifyFailure = true
	f.mu.Unlock()
	tf := terraformCLI(t, f)
	config := fmt.Sprintf(`
resource "scion_gcp_service_account" "hub" {
  scope = "hub"
  email = %q
}
resource "scion_gcp_service_account" "project" {
  scope = "project"
  scope_id = %q
  email = %q
  display_name = "initial"
  gcp_project_id = "gcp-project"
  default_scopes = ["scope-one", "scope-two"]
}
data "scion_gcp_service_account" "look_up" {
  scope = "project"
  scope_id = scion_gcp_service_account.project.scope_id
  id = scion_gcp_service_account.project.id
}
output "label" {
  value = data.scion_gcp_service_account.look_up.display_name
}
`, fixtureEmail, fixtureProject, fixtureEmail)
	tf.config(config)
	contains(t, tf.run(0, "apply", "-no-color", "-auto-approve"), "Registration created but the Hub could not verify impersonation")
	tf.run(0, "plan", "-no-color", "-detailed-exitcode")
	hubID, projectID := f.id(hubScope), f.id(projectScope)
	firstWrites := []string{"POST " + fixtureFlat + "?scope=hub", "POST " + fixtureNested}
	if got := f.writes(); !slices.Equal(got, firstWrites) {
		t.Fatalf("create/refresh writes = %v, want %v", got, firstWrites)
	}

	importer := terraformCLI(t, f)
	importer.config(config)
	contains(t, importer.run(1, "import", "-no-color", "scion_gcp_service_account.project", "hub/"+projectID), "HTTP 404")
	contains(t, importer.run(1, "import", "-no-color", "scion_gcp_service_account.project", "project/"+fixtureProject+"/"+hubID), "different or invalid ID")
	importer.run(0, "import", "-no-color", "scion_gcp_service_account.hub", "hub/"+hubID)
	importer.run(0, "import", "-no-color", "scion_gcp_service_account.project", "project/"+fixtureProject+"/"+projectID)
	importer.run(0, "plan", "-no-color", "-detailed-exitcode")
	tf.run(0, "plan", "-no-color", "-detailed-exitcode")
	if got := f.writes(); !slices.Equal(got, firstWrites) {
		t.Fatalf("import/lookup wrote to the Hub: %v", got)
	}

	f.mu.Lock()
	row := f.accounts[projectID]
	row.DisplayName = "external-drift"
	f.accounts[projectID] = row
	f.mu.Unlock()
	plan := tf.run(2, "plan", "-no-color", "-detailed-exitcode")
	contains(t, plan, "must be replaced")
	contains(t, plan, "external-drift")
	tf.run(0, "apply", "-no-color", "-auto-approve")
	replacementID := f.id(projectScope)
	if replacementID == projectID {
		t.Fatal("replacement reused the old registration")
	}
	tf.run(0, "plan", "-no-color", "-detailed-exitcode")
	tf.run(0, "destroy", "-no-color", "-auto-approve")
	wantWrites := append(firstWrites,
		"POST "+fixtureNested,
		"DELETE "+fixtureNested+"/"+projectID,
		"DELETE "+fixtureNested+"/"+replacementID,
		"DELETE "+fixtureFlat+"/"+hubID)
	slices.Sort(wantWrites)
	if got := f.writes(); !slices.Equal(got, wantWrites) {
		t.Fatalf("lifecycle writes = %v, want %v", got, wantWrites)
	}
}

func TestTerraformUserRegistrationIsImportOnly(t *testing.T) {
	f := setupFixtureHub(t)
	tf := terraformCLI(t, f)
	config := fmt.Sprintf(`
resource "scion_gcp_service_account" "user" {
  scope = "user"
  scope_id = %q
  email = %q
}
`, fixtureUser, fixtureEmail)
	tf.config(config)
	contains(t, tf.run(1, "plan", "-no-color"), "User registration cannot be created or replaced")
	tf.run(0, "import", "-no-color", "scion_gcp_service_account.user", "user/"+fixtureUser+"/"+fixtureUserSA)
	tf.run(0, "plan", "-no-color", "-detailed-exitcode")
	contains(t, tf.run(1, "plan", "-no-color", "-replace=scion_gcp_service_account.user"), "User registration cannot be created or replaced")
	tf.config(strings.Replace(config, fixtureEmail, "other@gcp-project.iam.gserviceaccount.com", 1))
	contains(t, tf.run(1, "plan", "-no-color"), "User registration cannot be created or replaced")
	if got := f.writes(); len(got) != 0 {
		t.Fatalf("user import or plan sent writes: %v", got)
	}
	tf.config(config)
	tf.run(0, "destroy", "-no-color", "-auto-approve")
	if got := f.writes(); !slices.Equal(got, []string{"DELETE " + fixtureFlat + "/" + fixtureUserSA}) {
		t.Fatalf("wrong user registration writes: %v", got)
	}
}

func TestTerraformVerifyIsExplicit(t *testing.T) {
	f := setupFixtureHub(t)
	tf := terraformCLI(t, f)
	var version struct {
		Terraform string `json:"terraform_version"`
	}
	if err := json.Unmarshal([]byte(tf.run(0, "version", "-json")), &version); err != nil {
		t.Fatal(err)
	}
	var major, minor int
	if _, err := fmt.Sscanf(version.Terraform, "%d.%d", &major, &minor); err != nil {
		t.Fatal(err)
	}
	if major == 1 && minor < 14 {
		t.Skip("Terraform Actions require 1.14 or later")
	}

	f.mu.Lock()
	f.accounts[fixtureUserSA] = fixtureRegistration(locator{scope: projectScope, scopeID: fixtureProject, id: fixtureUserSA})
	f.mu.Unlock()
	tf.config(fmt.Sprintf(`
data "scion_gcp_service_account" "target" {
  id = %[1]q
  scope = "project"
  scope_id = %[2]q
}
output "verified" {
  value = data.scion_gcp_service_account.target.verified
}
action "scion_gcp_service_account_verify" "target" {
  config {
    id = %[1]q
    scope = "project"
    scope_id = %[2]q
  }
}
`, fixtureUserSA, fixtureProject))
	contains(t, tf.run(0, "apply", "-no-color", "-auto-approve"), "verified = false")
	if got := f.writes(); len(got) != 0 {
		t.Fatalf("ordinary apply invoked Verify: %v", got)
	}
	invoke := []string{"apply", "-no-color", "-auto-approve", "-invoke=action.scion_gcp_service_account_verify.target"}
	tf.run(0, invoke...)
	contains(t, tf.run(0, "output", "-no-color", "verified"), "false")
	contains(t, tf.run(0, "apply", "-no-color", "-auto-approve", "-refresh-only"), "verified = true")

	f.mu.Lock()
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/verify") {
			return false
		}
		row := f.accounts[fixtureUserSA]
		row.Verified, row.VerificationStatus = new(bool), "failed"
		f.accounts[fixtureUserSA] = row
		writeFixtureError(w, http.StatusBadGateway, "gcp_verification_failed", "must-not-leak-upstream-diagnostic")
		return true
	}
	f.mu.Unlock()
	out := tf.run(1, invoke...)
	contains(t, out, "gcp_verification_failed")
	if strings.Contains(out, "must-not-leak-upstream-diagnostic") {
		t.Fatal("Terraform exposed raw upstream verification diagnostics")
	}
	contains(t, tf.run(0, "apply", "-no-color", "-auto-approve", "-refresh-only"), "verified = false")
	post := "POST " + fixtureNested + "/" + fixtureUserSA + "/verify"
	if got := f.writes(); !slices.Equal(got, []string{post, post}) {
		t.Fatalf("verify attempted extra writes: %v", got)
	}
}

func TestTerraformReadAndDeleteFailuresRetainState(t *testing.T) {
	f := setupFixtureHub(t)
	tf := terraformCLI(t, f)
	tf.config(fmt.Sprintf(`
resource "scion_gcp_service_account" "hub" {
  scope = "hub"
  email = %q
}
`, fixtureEmail))
	tf.run(0, "apply", "-no-color", "-auto-approve")
	id := f.id(hubScope)
	for _, step := range []struct {
		method, code, message, want string
		status                      int
		args                        []string
	}{
		{http.MethodGet, "forbidden", "non-public", "HTTP 403", 403, []string{"plan", "-refresh-only"}},
		{http.MethodGet, "not_found", "GCP Service Account not found", "scoped collection still contains", 404, []string{"plan", "-refresh-only"}},
		{http.MethodDelete, "sa_in_use", "use force=true to delete", "GCP registration is in use", 409, []string{"destroy", "-auto-approve"}},
		{http.MethodDelete, "internal_error", "call may have failed", "The provider did not retry DELETE", 500, []string{"destroy", "-auto-approve"}},
	} {
		f.mu.Lock()
		f.override = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != step.method || r.URL.Path != fixtureFlat+"/"+id {
				return false
			}
			writeFixtureError(w, step.status, step.code, step.message)
			return true
		}
		f.mu.Unlock()
		contains(t, tf.run(1, append(step.args, "-no-color")...), step.want)
		contains(t, tf.run(0, "state", "list"), "scion_gcp_service_account.hub")
	}
	post := "POST " + fixtureFlat + "?scope=hub"
	remove := "DELETE " + fixtureFlat + "/" + id
	if got := f.writes(); !slices.Equal(got, []string{remove, remove, post}) {
		t.Fatalf("observed retries or incorrect delete scope: %v", got)
	}

	f.mu.Lock()
	f.override = nil
	delete(f.accounts, id)
	f.mu.Unlock()
	tf.run(0, "apply", "-refresh-only", "-auto-approve", "-no-color")
	if out := tf.run(0, "state", "list"); strings.Contains(out, "scion_gcp_service_account.hub") {
		t.Fatalf("confirmed absence did not remove the registration:\n%s", out)
	}
}

func TestTerraformAmbiguousCreateDoesNotRetry(t *testing.T) {
	f := setupFixtureHub(t)
	tf := terraformCLI(t, f)
	f.mu.Lock()
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || r.URL.Path != fixtureFlat {
			return false
		}
		f.accounts[fixtureUserSA] = fixtureRegistration(locator{scope: hubScope, id: fixtureUserSA})
		writeFixtureError(w, http.StatusInternalServerError, "internal_error", "response lost after registration")
		return true
	}
	f.mu.Unlock()
	tf.config(fmt.Sprintf(`
resource "scion_gcp_service_account" "hub" {
  scope = "hub"
  email = %q
}
`, fixtureEmail))
	contains(t, tf.run(1, "apply", "-auto-approve", "-no-color"), "Registration create outcome is uncertain")
	if got := f.writes(); !slices.Equal(got, []string{"POST " + fixtureFlat + "?scope=hub"}) {
		t.Fatalf("create attempted extra writes: %v", got)
	}
	if out := tf.run(0, "state", "list"); strings.Contains(out, "scion_gcp_service_account.hub") {
		t.Fatalf("ambiguous create adopted a registration:\n%s", out)
	}
}
