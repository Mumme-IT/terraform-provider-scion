package gitssh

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
)

const (
	fixtureEndpoint    = "SCION_K02_FIXTURE_ENDPOINT"
	fixtureActions     = "SCION_K02_FIXTURE_ACTIONS"
	fixtureMarker      = "fictional_only_ssh_private_key_ba15"
	changedFingerprint = "SHA256:gOPgXFWkBoXrFVwpjf0SBo3P1kFs+IvH5q/vnQhNpFw"
	pinLine            = "git.example.test " + publicKey
)

func TestMain(m *testing.M) {
	if os.Getenv(fixtureEndpoint) == "" {
		os.Exit(m.Run())
	}
	err := providerserver.Serve(context.Background(), func() provider.Provider { return fixtureProvider{} }, providerserver.ServeOpts{
		Address: "registry.terraform.io/local/scion", ProtocolVersion: 6,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

type fixtureProvider struct{}

func (fixtureProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
}
func (fixtureProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}
func (fixtureProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	client, err := hub.New(os.Getenv(fixtureEndpoint), "fabricated-fixture-bearer")
	if err != nil {
		resp.Diagnostics.AddError("Fixture client failed", err.Error())
		return
	}
	resp.ResourceData, resp.DataSourceData, resp.ActionData = client, client, client
}
func (fixtureProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{NewKeyResource}
}
func (fixtureProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{NewKnownHostsDataSource}
}
func (fixtureProvider) Actions(context.Context) []func() action.Action {
	if os.Getenv(fixtureActions) == "1" {
		return []func() action.Action{NewKnownHostsSetAction, NewKnownHostsScanAction}
	}
	return nil
}

type fixtureHub struct {
	mu       sync.Mutex
	version  int
	rotated  bool
	pins     string
	mask     bool
	conflict bool
	writes   []string
}

func (h *fixtureHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	fail := func(status int, code, message string) {
		writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
	}
	if r.Header.Get("Authorization") != "Bearer fabricated-fixture-bearer" || r.URL.RawQuery != "" {
		fail(http.StatusUnauthorized, "unauthorized", "Unexpected credential or query")
		return
	}
	if r.Method == http.MethodGet {
		switch r.URL.Path {
		case "/api/v1/auth/me":
			writeJSON(w, http.StatusOK, map[string]string{"id": principalID, "principalKind": "user", "credentialKind": "uat", "credentialScope": "project:" + projectID})
			return
		case "/api/v1/projects/" + projectID:
			writeJSON(w, http.StatusOK, map[string]string{"id": projectID})
			return
		}
	}
	if h.mask {
		fail(http.StatusNotFound, "not_found", "route not found")
		return
	}
	if r.URL.Path == hostsRoute+"/scan" && r.Method == http.MethodPost {
		h.writes = append(h.writes, "scan POST")
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil ||
			len(body) != 2 || body["host"] != "git.example.test" || body["port"] != float64(22) {
			fail(http.StatusBadRequest, "invalid_scan", "Unexpected scan target")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"host": "git.example.test", "port": 22, "known_hosts": pinLine, "keys": []map[string]string{
			{"key_type": "ssh-ed25519", "public_key": publicKey, "fingerprint": fingerprint, "known_hosts_line": pinLine},
		}})
		return
	}
	var body map[string]any
	if r.Method == http.MethodPut {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			fail(http.StatusBadRequest, "invalid_body", "Invalid request")
			return
		}
	}
	switch r.URL.Path {
	case keyRoute:
		switch r.Method {
		case http.MethodGet:
			if h.version == 0 {
				fail(http.StatusNotFound, "not_found", "Project SSH key not found")
			} else {
				writeJSON(w, http.StatusOK, h.key())
			}
			return
		case http.MethodPut:
			h.writes = append(h.writes, "key PUT")
			if h.conflict || body["expected_version"] != float64(h.version) {
				w.Header().Set("X-Request-ID", fixtureMarker)
				fail(http.StatusConflict, fixtureMarker, fixtureMarker)
				return
			}
			if body["generate"] != true && body["private_key"] != fixtureMarker ||
				body["generate"] == true && body["private_key"] != nil || len(body) != 2 {
				fail(http.StatusBadRequest, fixtureMarker, fixtureMarker)
				return
			}
			status := http.StatusCreated
			if h.version != 0 {
				status = http.StatusOK
				h.rotated = true
			}
			h.version++
			writeJSON(w, status, h.key())
			return
		case http.MethodDelete:
			h.writes = append(h.writes, "key DELETE")
			h.version, h.pins, h.rotated = 0, "", false
			w.WriteHeader(http.StatusNoContent)
			return
		}
	case hostsRoute:
		if h.version == 0 {
			fail(http.StatusNotFound, "not_found", "Project SSH key not found")
			return
		}
		if r.Method == http.MethodPut {
			h.writes = append(h.writes, "hosts PUT")
			if body["expected_version"] != float64(h.version) {
				fail(http.StatusConflict, "conflict", "Version conflict")
				return
			}
			raw, ok := body["known_hosts"].(string)
			if !ok || (raw == "" && body["source"] != nil) || (raw != "" && (raw != pinLine || body["source"] != "pinned")) {
				fail(http.StatusBadRequest, "invalid_pins", "Invalid fixture pins")
				return
			}
			h.version++
			h.pins = raw
		}
		if r.Method == http.MethodGet || r.Method == http.MethodPut {
			result := map[string]any{"project_id": projectID, "version": h.version}
			if h.pins != "" {
				result["known_hosts"], result["known_hosts_source"] = h.pins, "pinned"
			}
			writeJSON(w, http.StatusOK, result)
			return
		}
	}
	fail(http.StatusMethodNotAllowed, "method_not_allowed", "Unexpected Git SSH operation")
}

func (h *fixtureHub) key() map[string]any {
	key, fp := publicKey, fingerprint
	if h.rotated {
		key, fp = publicKey[:len(publicKey)-1]+"B", changedFingerprint
	}
	return map[string]any{
		"project_id": projectID, "version": h.version, "created_at": "2026-01-02T03:04:05Z",
		"key_type": "ssh-ed25519", "public_key": key, "fingerprint": fp, "private_key": fixtureMarker,
	}
}

func (h *fixtureHub) assertWrites(t *testing.T, want string) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if got := strings.Join(h.writes, ","); got != want {
		t.Fatalf("Mutation sequence = %q, want %q", got, want)
	}
}

type terraformFixture struct {
	t   *testing.T
	bin string
	dir string
	env []string
}

func setupTerraform(t *testing.T, hub *fixtureHub, withActions bool) terraformFixture {
	t.Helper()
	bin, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("Terraform CLI is not installed")
	}
	server := httptest.NewTLSServer(hub)
	t.Cleanup(server.Close)
	tf := terraformFixture{t: t, bin: bin, dir: t.TempDir()}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(binary, filepath.Join(tf.dir, "terraform-provider-scion")); err != nil {
		t.Fatal(err)
	}
	tf.file("cli.tfrc", fmt.Sprintf(`provider_installation {
  dev_overrides { "local/scion" = %q }
  direct {}
}
`, tf.dir))
	tf.file("ca.pem", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})))
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "TF_") && !strings.HasPrefix(entry, fixtureEndpoint+"=") && !strings.HasPrefix(entry, fixtureActions+"=") {
			tf.env = append(tf.env, entry)
		}
	}
	tf.env = append(tf.env, fixtureEndpoint+"="+server.URL, "SSL_CERT_FILE="+filepath.Join(tf.dir, "ca.pem"),
		"TF_CLI_CONFIG_FILE="+filepath.Join(tf.dir, "cli.tfrc"), "TF_IN_AUTOMATION=1", "CHECKPOINT_DISABLE=1",
		"TF_VAR_marker="+fixtureMarker, "TF_LOG=TRACE", "TF_LOG_PATH="+filepath.Join(tf.dir, "trace.log"),
	)
	if withActions {
		tf.env = append(tf.env, fixtureActions+"=1")
	}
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
	if major < 1 || (major == 1 && (minor < 11 || withActions && minor < 14)) {
		t.Skip("Terraform CLI does not support this contract")
	}
	tf.file("provider.tf", `terraform {
  required_providers {
    scion = { source = "local/scion" }
  }
}
variable "marker" {
  type = string
  ephemeral = true
  sensitive = true
}
`)
	return tf
}

func (tf terraformFixture) file(name, contents string) {
	tf.t.Helper()
	if err := os.WriteFile(filepath.Join(tf.dir, name), []byte(contents), 0600); err != nil {
		tf.t.Fatal(err)
	}
}

func (tf terraformFixture) run(want int, args ...string) string {
	tf.t.Helper()
	cmd := exec.Command(tf.bin, args...)
	cmd.Dir, cmd.Env = tf.dir, tf.env
	output, err := cmd.CombinedOutput()
	tf.noMarker("Terraform output", output)
	for _, name := range []string{"terraform.tfstate", "terraform.tfstate.backup", "trace.log"} {
		data, err := os.ReadFile(filepath.Join(tf.dir, name))
		if err == nil {
			tf.noMarker(name, data)
		} else if !os.IsNotExist(err) {
			tf.t.Fatal(err)
		}
	}
	got := 0
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			got = exit.ExitCode()
		} else {
			tf.t.Fatal(err)
		}
	}
	if got != want {
		tf.t.Fatalf("Terraform %s exited %d, want %d\n%s", args[0], got, want, output)
	}
	return string(output)
}

func (tf terraformFixture) noMarker(location string, data []byte) {
	tf.t.Helper()
	if bytes.Contains(data, []byte(fixtureMarker)) {
		tf.t.Fatalf("Private key marker leaked into %s", location)
	}
}

func (tf terraformFixture) checkSavedPlan(filename string) {
	tf.t.Helper()
	archive, err := zip.OpenReader(filepath.Join(tf.dir, filename))
	if err != nil {
		tf.t.Fatal(err)
	}
	defer archive.Close()
	for _, file := range archive.File {
		reader, err := file.Open()
		if err != nil {
			tf.t.Fatal(err)
		}
		contents, err := io.ReadAll(reader)
		reader.Close()
		if err != nil {
			tf.t.Fatal(err)
		}
		tf.noMarker(file.Name, contents)
	}
}

func (tf terraformFixture) keyConfig(settings string) {
	tf.file("key.tf", fmt.Sprintf("resource \"scion_project_git_ssh_key\" \"target\" {\n project_id = %q\n%s\n}\n", projectID, settings))
}

func TestTerraformKeyLifecycle(t *testing.T) {
	h := &fixtureHub{version: 1}
	tf := setupTerraform(t, h, false)
	const address = "scion_project_git_ssh_key.target"
	tf.keyConfig(" generate = true\n private_key_wo = \"public-test-only\"\n expected_version = 0\n private_key_wo_version = 1")
	tf.run(1, "plan", "-no-color")
	tf.keyConfig(" expected_version = 0\n private_key_wo_version = 1")
	if out := tf.run(1, "plan", "-no-color"); !strings.Contains(out, "Missing SSH key source") {
		t.Fatal("Plan did not diagnose the missing key source")
	}
	h.assertWrites(t, "")
	generateConfig := " generate = true\n expected_version = 0\n private_key_wo_version = 1"
	tf.keyConfig(generateConfig)
	tf.run(1, "apply", "-no-color", "-auto-approve")
	h.assertWrites(t, "key PUT")

	tf.keyConfig("")
	tf.run(0, "import", "-no-color", address, projectID)
	tf.run(0, "plan", "-no-color", "-detailed-exitcode")
	h.assertWrites(t, "key PUT")
	tf.keyConfig(" private_key_wo = var.marker\n expected_version = 1\n private_key_wo_version = 1")
	tf.run(0, "plan", "-no-color", "-out=rotation.tfplan")
	tf.checkSavedPlan("rotation.tfplan")
	tf.run(0, "show", "-json", "rotation.tfplan")
	tf.run(0, "apply", "-no-color", "rotation.tfplan")
	if state := tf.run(0, "show", "-json"); !strings.Contains(state, changedFingerprint) ||
		!strings.Contains(state, `"private_key_wo":null`) {
		t.Fatal("Terraform state did not contain the new public fingerprint and a null write-only field")
	}
	tf.run(0, "plan", "-no-color", "-detailed-exitcode")
	h.assertWrites(t, "key PUT,key PUT")
	tf.run(1, "plan", "-no-color", "-replace="+address)

	tf.keyConfig(" generate = true\n expected_version = 2\n private_key_wo_version = 1")
	tf.run(1, "plan", "-no-color")
	tf.keyConfig(" generate = true\n expected_version = 1\n private_key_wo_version = 2")
	tf.run(1, "plan", "-no-color")
	h.assertWrites(t, "key PUT,key PUT")

	tf.keyConfig(" generate = true\n expected_version = 2\n private_key_wo_version = 2")
	tf.run(0, "plan", "-no-color", "-out=stale.tfplan")
	h.mu.Lock()
	h.version, h.pins = 3, pinLine
	h.mu.Unlock()
	tf.run(1, "apply", "-no-color", "stale.tfplan")
	h.assertWrites(t, "key PUT,key PUT")

	tf.keyConfig(" generate = true\n expected_version = 3\n private_key_wo_version = 2")
	tf.file("hosts.tf", fmt.Sprintf(`data "scion_project_git_known_hosts" "target" { project_id = %q }`, projectID))
	tf.run(0, "apply", "-no-color", "-auto-approve", "-refresh-only")
	if state := tf.run(0, "show", "-json"); !strings.Contains(state, changedFingerprint) ||
		!strings.Contains(state, pinLine) || !strings.Contains(state, `"remote_version":3`) {
		t.Fatal("Refresh did not observe the external Known Hosts write without rotating the key")
	}
	if err := os.Remove(filepath.Join(tf.dir, "hosts.tf")); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.conflict = true
	h.mu.Unlock()
	tf.run(1, "apply", "-no-color", "-auto-approve")
	h.assertWrites(t, "key PUT,key PUT,key PUT")
	h.mu.Lock()
	h.mask = true
	h.mu.Unlock()
	tf.run(1, "plan", "-no-color")
	if state := tf.run(0, "state", "list"); !strings.Contains(state, address) {
		t.Fatal("An ambiguous 404 removed the key from state")
	}
	h.mu.Lock()
	h.mask = false
	h.mu.Unlock()
	tf.run(1, "destroy", "-no-color", "-auto-approve")
	h.assertWrites(t, "key PUT,key PUT,key PUT")
	h.mu.Lock()
	h.pins = ""
	h.conflict = false
	h.mu.Unlock()
	tf.run(0, "destroy", "-no-color", "-auto-approve")
	h.assertWrites(t, "key PUT,key PUT,key PUT,key DELETE")

	tf.keyConfig(generateConfig)
	tf.run(0, "apply", "-no-color", "-auto-approve")
	tf.run(0, "plan", "-no-color", "-detailed-exitcode")
	h.assertWrites(t, "key PUT,key PUT,key PUT,key DELETE,key PUT")
}

func TestTerraformKnownHostsTrustIsExplicit(t *testing.T) {
	h := &fixtureHub{version: 1}
	tf := setupTerraform(t, h, true)
	configureActions := func(pins string, version int, trust bool) {
		tf.file("hosts.tf", fmt.Sprintf(`
data "scion_project_git_known_hosts" "target" {
  project_id = %[1]q
}
action "scion_project_git_known_hosts_scan" "target" {
  config {
    project_id = %[1]q
    host = "git.example.test"
  }
}
action "scion_project_git_known_hosts_set" "target" {
  config {
    project_id = %[1]q
    known_hosts = %[2]q
    expected_version = %[3]d
    confirm_trust = %[4]t
  }
}
`, projectID, pins, version, trust))
	}
	configureActions("  # verified out of band\nGIT.example.test "+publicKey+" comment\n"+pinLine+"\n", 1, true)
	tf.run(0, "apply", "-no-color", "-auto-approve")
	h.assertWrites(t, "")
	proposal := tf.run(0, "apply", "-no-color", "-auto-approve", "-invoke=action.scion_project_git_known_hosts_scan.target")
	if !strings.Contains(proposal, fingerprint) || !strings.Contains(proposal, "Unverified SSH host key proposals") {
		t.Fatal("Scan did not report an unverified public proposal")
	}
	h.assertWrites(t, "scan POST")
	set := []string{"apply", "-no-color", "-auto-approve", "-invoke=action.scion_project_git_known_hosts_set.target"}
	tf.run(0, set...)
	h.assertWrites(t, "scan POST,hosts PUT")
	tf.run(1, set...)
	h.assertWrites(t, "scan POST,hosts PUT")
	tf.run(0, "apply", "-no-color", "-auto-approve", "-refresh-only")
	if state := tf.run(0, "show", "-json"); !strings.Contains(state, pinLine) ||
		!strings.Contains(state, `"remote_version":2`) {
		t.Fatal("Known Hosts refresh did not observe the explicit pins and new version")
	}
	configureActions("", 2, false)
	tf.run(1, set...)
	h.assertWrites(t, "scan POST,hosts PUT")
	configureActions("", 2, true)
	tf.run(0, set...)
	h.assertWrites(t, "scan POST,hosts PUT,hosts PUT")
	tf.run(0, "apply", "-no-color", "-auto-approve", "-refresh-only")
	if state := tf.run(0, "show", "-json"); strings.Contains(state, pinLine) ||
		!strings.Contains(state, `"remote_version":3`) {
		t.Fatal("Refresh after explicit clear did not observe the empty pin set")
	}
}
