package credentials_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/credentials"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

const (
	fixtureEndpoint = "SCION_K01_FIXTURE_ENDPOINT"
	fixtureBearer   = "fabricated-fixture-bearer"
	fixtureMarker   = "fictional_only_secret_marker_875ad"
	fixtureUser     = "00000000-0000-4000-8000-000000000001"
	fixtureProject  = "00000000-0000-4000-8000-000000000002"
	fixtureBroker   = "00000000-0000-4000-8000-000000000003"
	fixtureHub      = "fixture-hub"
	fixtureKey      = "shared ä%?#"
	escapedKey      = "shared%20%C3%A4%25%3F%23"
)

type fixtureProvider struct{}

func (fixtureProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName, resp.Version = "scion", "0.0.1"
}

func (fixtureProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}

func (fixtureProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	client, err := hub.New(os.Getenv(fixtureEndpoint), fixtureBearer)
	if err != nil {
		resp.Diagnostics.AddError("Fixture client failed", "Check the local test endpoint.")
		return
	}
	resp.ResourceData, resp.DataSourceData = client, client
}

func (fixtureProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{credentials.NewEnvVarResource, credentials.NewSecretResource}
}

func (fixtureProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{credentials.NewEnvVarsDataSource, credentials.NewSecretMetadataDataSource}
}

func TestMain(m *testing.M) {
	if os.Getenv(fixtureEndpoint) == "" {
		os.Exit(m.Run())
	}
	err := providerserver.Serve(context.Background(), func() provider.Provider { return fixtureProvider{} }, providerserver.ServeOpts{
		Address: "registry.terraform.io/local/scion",
	})
	if err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

type fakeHub struct {
	mu       sync.Mutex
	records  map[string]map[string]any
	writes   map[string]int
	stream   int
	fail     string
	forbid   bool
	disguise bool
	partial  bool
}

func newFakeHub() *fakeHub {
	return &fakeHub{records: map[string]map[string]any{}, writes: map[string]int{}}
}

func (h *fakeHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	write := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if v != nil {
			_ = json.NewEncoder(w).Encode(v)
		}
	}
	failure := func(status int, code, message string) {
		write(status, map[string]any{"error": map[string]string{"code": code, "message": message}})
	}
	if r.Header.Get("Authorization") != "Bearer "+fixtureBearer {
		failure(http.StatusUnauthorized, "unauthorized", "Wrong fixture credential")
		return
	}
	if r.URL.Path == "/api/v1/auth/me" && r.Method == http.MethodGet {
		write(http.StatusOK, map[string]string{"id": fixtureUser, "principalKind": "user", "credentialKind": "interactive"})
		return
	}
	if h.forbid {
		failure(http.StatusForbidden, "forbidden", "Fixture denied scope access")
		return
	}
	var body map[string]any
	if r.Method == http.MethodPut || r.Method == http.MethodPatch {
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			failure(http.StatusBadRequest, "invalid_body", "Invalid request")
			return
		}
	}
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/api/v1/")
	parts := strings.Split(path, "/")
	scope, scopeID := r.URL.Query().Get("scope"), ""
	switch parts[0] {
	case "projects", "runtime-brokers":
		scope, scopeID = "project", fixtureProject
		if parts[0] == "runtime-brokers" {
			scope, scopeID = "runtime_broker", fixtureBroker
		}
		if len(parts) < 3 || parts[1] != scopeID {
			failure(http.StatusNotFound, "not_found", "Parent not found")
			return
		}
		parts = parts[2:]
	default:
		if r.Method == http.MethodPut {
			scope, _ = body["scope"].(string)
		}
		if scope == "user" {
			scopeID = fixtureUser
		} else if scope == "hub" {
			scopeID = fixtureHub
		}
	}
	collection := parts[0]
	if scopeID == "" || (collection != "env" && collection != "secrets") || len(parts) > 2 {
		failure(http.StatusBadRequest, "invalid_scope", "Unexpected route")
		return
	}
	prefix := scope + "/" + collection + "/"
	if len(parts) == 1 && r.Method == http.MethodGet {
		entries := []map[string]any{}
		for key, record := range h.records {
			if strings.HasPrefix(key, prefix) {
				entries = append(entries, record)
			}
		}
		field := "envVars"
		if collection == "secrets" {
			field = "secrets"
		}
		write(http.StatusOK, map[string]any{"scope": scope, "scopeId": scopeID, field: entries, "truncated": h.partial})
		return
	}
	wantKey := escapedKey
	if scope == "runtime_broker" {
		wantKey = "ns%2F" + escapedKey
	}
	if len(parts) != 2 || parts[1] != wantKey {
		failure(http.StatusBadRequest, "invalid_key", "Incorrectly encoded key")
		return
	}
	key, _ := url.PathUnescape(parts[1])
	recordKey := prefix + key
	record := h.records[recordKey]
	if h.disguise {
		failure(http.StatusNotFound, "not_found", "route not found")
		return
	}
	if record == nil && r.Method != http.MethodPut {
		failure(http.StatusNotFound, "not_found", "Resource not found")
		return
	}
	switch r.Method {
	case http.MethodGet:
		write(http.StatusOK, record)
	case http.MethodPut, http.MethodPatch:
		h.writes[collection+" "+r.Method]++
		if h.fail == collection {
			w.Header().Set("X-Request-ID", fixtureMarker)
			failure(http.StatusBadRequest, fixtureMarker, fixtureMarker)
			return
		}
		created := record == nil
		if created {
			h.stream++
			record = map[string]any{
				"id": fmt.Sprintf("00000000-0000-4000-8000-%012d", 100+h.stream), "key": key,
				"scope": scope, "scopeId": scopeID,
			}
			h.records[recordKey] = record
		}
		for _, field := range []string{"description", "injectionMode", "allowProgeny", "type", "target"} {
			if value, ok := body[field]; ok {
				record[field] = value
			}
		}
		record["updated"] = time.Now().UTC().Format(time.RFC3339Nano)
		if collection == "env" {
			record["value"] = body["value"]
		} else if r.Method == http.MethodPut {
			if body["encoding"] != "raw" || body["value"] != fixtureMarker {
				failure(http.StatusBadRequest, "invalid_fixture_value", "Fixture did not get the write-only input")
				return
			}
			version, _ := record["version"].(int)
			record["version"] = version + 1
		}
		if r.Method == http.MethodPatch {
			if _, present := body["value"]; present {
				failure(http.StatusBadRequest, "invalid_fixture_patch", "Metadata patch sent a value")
				return
			}
			write(http.StatusOK, record)
		} else if collection == "env" {
			write(http.StatusOK, map[string]any{"created": created, "envVar": record})
		} else {
			write(http.StatusOK, map[string]any{"created": created, "secret": record})
		}
	case http.MethodDelete:
		h.writes[collection+" "+r.Method]++
		delete(h.records, recordKey)
		write(http.StatusNoContent, nil)
	default:
		failure(http.StatusMethodNotAllowed, "method_not_allowed", "Unexpected method")
	}
}

func TestTerraformCredentialsOnTLS(t *testing.T) {
	terraform, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("Terraform 1.11 or newer is required for the local CLI contract")
	}
	dir := t.TempDir()
	h := newFakeHub()
	server := httptest.NewTLSServer(h)
	t.Cleanup(server.Close)
	plugins := filepath.Join(dir, "plugins")
	if err := os.Mkdir(plugins, 0700); err != nil {
		t.Fatal(err)
	}
	providerBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(providerBinary, filepath.Join(plugins, "terraform-provider-scion")); err != nil {
		t.Fatal(err)
	}
	putFile := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	putFile("cli.tfrc", fmt.Sprintf(`provider_installation {
  dev_overrides { "local/scion" = %q }
  direct {}
}
`, plugins))
	putFile("ca.pem", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})))
	env := []string{}
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "TF_") {
			env = append(env, entry)
		}
	}
	env = append(env, fixtureEndpoint+"="+server.URL, "SSL_CERT_FILE="+filepath.Join(dir, "ca.pem"),
		"TF_CLI_CONFIG_FILE="+filepath.Join(dir, "cli.tfrc"), "TF_IN_AUTOMATION=1", "CHECKPOINT_DISABLE=1",
		"TF_VAR_marker="+fixtureMarker, "TF_LOG=TRACE", "TF_LOG_PATH="+filepath.Join(dir, "trace.log"),
	)
	cli := func(expectedExit int, args ...string) string {
		t.Helper()
		cmd := exec.Command(terraform, args...)
		cmd.Dir = dir
		cmd.Env = env
		output, err := cmd.CombinedOutput()
		testNoMarker(t, "Terraform output", output)
		for _, name := range []string{"trace.log", "terraform.tfstate", "terraform.tfstate.backup", "plan.tfplan"} {
			contents, err := os.ReadFile(filepath.Join(dir, name))
			if err == nil {
				testNoMarker(t, name, contents)
			} else if name == "trace.log" || !os.IsNotExist(err) {
				t.Fatal(err)
			}
		}
		if args[0] == "plan" && expectedExit == 0 && strings.Contains(strings.Join(args, " "), "-out=plan.tfplan") {
			checkSavedPlan(t, filepath.Join(dir, "plan.tfplan"))
		}
		exitCode := 0
		if err != nil {
			if exit, ok := err.(*exec.ExitError); ok {
				exitCode = exit.ExitCode()
			} else {
				t.Fatal(err)
			}
		}
		if exitCode != expectedExit {
			t.Fatalf("terraform %s exit = %d, want %d\n%s", args[0], exitCode, expectedExit, output)
		}
		return string(output)
	}
	assertWrites := func(collection, method string, want int) {
		t.Helper()
		h.mu.Lock()
		defer h.mu.Unlock()
		if got := h.writes[collection+" "+method]; got != want {
			t.Fatalf("%s %s count = %d, want %d", collection, method, got, want)
		}
	}
	envValue := "plain"
	config := func(signal int, description string, importOnly bool) {
		var config strings.Builder
		config.WriteString(`terraform {
  required_version = ">= 1.11"
  required_providers {
    scion = {
      source = "local/scion"
    }
  }
}
variable "marker" {
  type = string
  ephemeral = true
  sensitive = true
}
`)
		scopes := []struct{ scope, id, label string }{
			{"hub", "", "hub"}, {"user", fixtureUser, "user"},
			{"project", fixtureProject, "project"}, {"broker", fixtureBroker, "broker"},
		}
		for _, item := range scopes {
			if importOnly && item.scope != "project" {
				continue
			}
			for _, name := range []string{"env_var", "secret"} {
				if importOnly && name == "env_var" {
					continue
				}
				key := fixtureKey
				if item.scope == "broker" {
					key = "ns/" + key
				}
				fmt.Fprintf(&config, "resource \"scion_%s\" %q {\n  scope = %q\n  key = %q\n", name, item.label, item.scope, key)
				if item.id != "" {
					fmt.Fprintf(&config, "  scope_id = %q\n", item.id)
				}
				if !importOnly || signal > 0 {
					config.WriteString("  local_secret_storage = true\n")
				}
				if name == "env_var" {
					fmt.Fprintf(&config, "  value = %q\n", item.scope+" "+envValue)
				} else {
					fmt.Fprintf(&config, "  description = %q\n", description)
					if signal > 0 {
						fmt.Fprintf(&config, "  value_wo_version = %d\n  value_wo = var.marker\n", signal)
					}
				}
				config.WriteString("}\n")
			}
		}
		putFile("credential.tf", config.String())
	}

	// Both Env and Secret must remain distinct across scopes.
	// Use different phases because Env PUT/DELETE can delete a same-key secret.
	config(1, "", false)
	for _, scope := range []string{"hub", "user", "project", "broker"} {
		cli(0, "apply", "-no-color", "-auto-approve", "-target=scion_env_var."+scope)
	}
	assertWrites("env", "PUT", 4)
	envValue = "updated"
	config(1, "", false)
	cli(0, "apply", "-no-color", "-auto-approve", "-target=scion_env_var.project")
	assertWrites("env", "PUT", 5)
	envPlan := cli(0, "plan", "-no-color", "-detailed-exitcode", "-target=scion_env_var.project")
	if !strings.Contains(envPlan, "No changes.") {
		t.Fatal("Updated Env did not produce an empty plan")
	}
	cli(2, "plan", "-no-color", "-detailed-exitcode")
	cli(0, "show", "-json")
	h.mu.Lock()
	h.records["project/secrets/"+fixtureKey] = map[string]any{
		"id": "00000000-0000-4000-8000-000000000066", "key": fixtureKey,
		"scope": "project", "scopeId": fixtureProject, "type": "file",
		"target": "/fixture", "updated": time.Now().UTC().Format(time.RFC3339Nano),
	}
	h.mu.Unlock()
	cli(1, "destroy", "-no-color", "-auto-approve", "-target=scion_env_var.project")
	assertWrites("env", "DELETE", 0)
	h.mu.Lock()
	delete(h.records, "project/secrets/"+fixtureKey)
	h.mu.Unlock()
	for _, scope := range []string{"hub", "user", "project", "broker"} {
		cli(0, "destroy", "-no-color", "-auto-approve", "-target=scion_env_var."+scope)
	}
	assertWrites("env", "DELETE", 4)

	secretPlan := func() []string {
		return []string{"-target=scion_secret.hub", "-target=scion_secret.user", "-target=scion_secret.project", "-target=scion_secret.broker"}
	}
	cli(0, append([]string{"plan", "-no-color", "-out=plan.tfplan"}, secretPlan()...)...)
	cli(0, "show", "-json", "plan.tfplan")
	cli(0, "apply", "-no-color", "plan.tfplan")
	assertWrites("secrets", "PUT", 4)
	cli(0, append([]string{"plan", "-no-color", "-detailed-exitcode"}, secretPlan()...)...)

	config(2, "", false)
	cli(0, "apply", "-no-color", "-auto-approve", "-target=scion_secret.project")
	assertWrites("secrets", "PUT", 5)
	config(2, "metadata only", false)
	cli(0, "apply", "-no-color", "-auto-approve", "-target=scion_secret.project")
	assertWrites("secrets", "PUT", 5)
	assertWrites("secrets", "PATCH", 1)

	h.mu.Lock()
	record := h.records["project/secrets/"+fixtureKey]
	delete(record, "version")
	record["description"] = "external metadata"
	// An unexpected response value must never enter Terraform state.
	record["value"] = fixtureMarker
	h.mu.Unlock()
	drift := cli(2, "plan", "-no-color", "-detailed-exitcode", "-target=scion_secret.project")
	if !strings.Contains(drift, "external metadata") {
		t.Fatal("Terraform did not report external metadata drift")
	}

	for _, scope := range []string{"hub", "user", "project", "broker"} {
		cli(0, "state", "rm", "scion_secret."+scope)
	}
	config(0, "external metadata", true)
	cli(0, "import", "-no-color", "scion_secret.project", "project/"+fixtureProject+"/"+escapedKey)
	if state := cli(0, "show", "-json"); !strings.Contains(state, `"value_drift":"unknown"`) ||
		!strings.Contains(state, `"remote_version":null`) {
		t.Fatal("Imported state did not distinguish an absent version from value drift")
	}
	cli(0, "plan", "-no-color", "-detailed-exitcode")
	assertWrites("secrets", "PUT", 5)

	putFile("data.tf", fmt.Sprintf(`data "scion_secret_metadata" "project" {
  scope = "project"
  scope_id = %q
}
data "scion_env_vars" "project" {
  scope = "project"
  scope_id = %q
}
`, fixtureProject, fixtureProject))
	cli(0, "apply", "-no-color", "-auto-approve")
	cli(0, "apply", "-no-color", "-auto-approve")
	assertWrites("secrets", "PUT", 5)
	assertWrites("secrets", "PATCH", 1)
	h.mu.Lock()
	h.partial = true
	h.mu.Unlock()
	cli(1, "plan", "-no-color")
	h.mu.Lock()
	h.partial = false
	h.mu.Unlock()

	config(3, "external metadata", true)
	h.mu.Lock()
	h.fail = "secrets"
	h.mu.Unlock()
	cli(1, "apply", "-no-color", "-auto-approve")
	assertWrites("secrets", "PUT", 6)
	h.mu.Lock()
	h.fail, h.forbid = "", true
	h.mu.Unlock()
	cli(1, "plan", "-no-color")
	assertWrites("secrets", "PUT", 6)
	h.mu.Lock()
	h.forbid, h.disguise = false, true
	h.mu.Unlock()
	cli(1, "plan", "-no-color")
	assertWrites("secrets", "PUT", 6)
	h.mu.Lock()
	h.disguise = false
	h.mu.Unlock()
	cli(0, "apply", "-no-color", "-auto-approve")
	cli(0, "destroy", "-no-color", "-auto-approve")
	assertWrites("secrets", "DELETE", 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.records) != 3 || h.records["project/secrets/"+fixtureKey] != nil {
		t.Fatal("Delete did not leave the same keys in other scopes untouched")
	}
}

func testNoMarker(t *testing.T, name string, contents []byte) {
	t.Helper()
	if bytes.Contains(contents, []byte(fixtureMarker)) {
		t.Fatalf("write-only marker was present in %s", name)
	}
}

func checkSavedPlan(t *testing.T, path string) {
	t.Helper()
	archive, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	for _, file := range archive.File {
		entry, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		contents, err := io.ReadAll(entry)
		entry.Close()
		if err != nil {
			t.Fatal(err)
		}
		testNoMarker(t, "saved plan entry "+file.Name, contents)
	}
}
