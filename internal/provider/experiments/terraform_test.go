package experiments

import (
	"context"
	"crypto/x509"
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
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	fixtureProviderEnv = "SCION_EXPERIMENT_FIXTURE_PROVIDER"
	fixtureEndpointEnv = "SCION_EXPERIMENT_FIXTURE_ENDPOINT"
	fixtureTokenEnv    = "SCION_EXPERIMENT_FIXTURE_TOKEN"
	fixtureRootsEnv    = "SCION_EXPERIMENT_FIXTURE_ROOTS"
	overrideAddress    = "scion_experiment_override.managed"
)

func TestMain(m *testing.M) {
	if os.Getenv(fixtureProviderEnv) == "1" {
		if err := providerserver.Serve(context.Background(), func() provider.Provider { return fixtureProvider{} },
			providerserver.ServeOpts{Address: "registry.terraform.io/local/scion"}); err != nil {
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

func (fixtureProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema.Attributes = map[string]schema.Attribute{"endpoint": schema.StringAttribute{Optional: true}}
}

func (fixtureProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var config struct {
		Endpoint types.String `tfsdk:"endpoint"`
	}
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	endpoint := config.Endpoint.ValueString()
	if endpoint == "" {
		endpoint = os.Getenv(fixtureEndpointEnv)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(os.Getenv(fixtureRootsEnv))) {
		resp.Diagnostics.AddError("Fixture configuration failed", "Invalid fixture certificate.")
		return
	}
	client, err := hub.NewWithRootCAs(endpoint, os.Getenv(fixtureTokenEnv), roots)
	if err != nil {
		resp.Diagnostics.AddError("Fixture configuration failed", err.Error())
		return
	}
	resp.ResourceData = client
}

func (fixtureProvider) DataSources(context.Context) []func() datasource.DataSource { return nil }

func (fixtureProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{NewOverrideResource}
}

func TestTerraformOverrideScope(t *testing.T) {
	bin, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("terraform is not installed")
	}
	first, second := startOverrideHub(t, "false"), startOverrideHub(t, "false")
	f := newTerraformFixture(t, bin, first, second)

	f.config("primary", false)
	f.run("", "import", overrideAddress, testID)

	f.config("secondary", true)
	f.run("Hub endpoint differs", "plan", "-refresh-only")
	f.run("Hub endpoint differs", "apply", "-refresh=false", "-auto-approve")
	f.run("Hub endpoint differs", "destroy", "-refresh=false", "-auto-approve")

	f.config("primary", true)
	f.run("", "plan", "-refresh=false", "-out=change.tfplan")
	t.Setenv(fixtureEndpointEnv, second.server.URL)
	f.run("Hub endpoint differs", "apply", "change.tfplan")
	t.Setenv(fixtureEndpointEnv, first.server.URL)
	f.run("", "plan", "-destroy", "-refresh=false", "-out=destroy.tfplan")
	t.Setenv(fixtureEndpointEnv, second.server.URL)
	f.run("Hub endpoint differs", "apply", "destroy.tfplan")
	t.Setenv(fixtureEndpointEnv, first.server.URL)
	f.run("", "plan", "-refresh=false", "-out=change.tfplan")
	t.Setenv(fixtureTokenEnv, "fixture-other")
	f.run("Hub principal differs", "apply", "change.tfplan")
	f.run("Hub principal differs", "plan", "-refresh-only")
	f.run("Hub principal differs", "destroy", "-refresh=false", "-auto-approve")
	first.assertRequests(t, 2, 0)
	second.assertRequests(t, 0, 0)

	// A new credential for the same principal and an equivalent endpoint still match the saved plan.
	t.Setenv(fixtureTokenEnv, testToken)
	f.run("", "plan", "-refresh=false", "-out=change.tfplan")
	t.Setenv(fixtureTokenEnv, "fixture-renewed")
	t.Setenv(fixtureEndpointEnv, first.server.URL+"/api/v1/")
	f.run("", "apply", "change.tfplan")
	first.assertRequests(t, 2, 1)

	// Pre-binding states must fail on refresh and in the write paths until explicitly re-imported.
	f.removeStateBinding()
	f.config("primary", false)
	for _, args := range [][]string{
		{"plan", "-refresh-only"},
		{"apply", "-refresh=false", "-auto-approve"},
		{"destroy", "-refresh=false", "-auto-approve"},
	} {
		f.run("state has no verified Hub and principal binding", args...)
	}
	first.assertRequests(t, 2, 1)
	f.run("", "state", "rm", overrideAddress)
	f.run("", "import", overrideAddress, testID)
	f.run("", "destroy", "-refresh=false", "-auto-approve")
	first.assertRequests(t, 4, 2)
	second.assertRequests(t, 0, 0)
}

func TestTerraformOverrideReplacementPinsEndpoint(t *testing.T) {
	bin, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("terraform is not installed")
	}
	first, second := startOverrideHub(t, "false"), startOverrideHub(t, "null")
	f := newTerraformFixture(t, bin, first, second)
	f.config("primary", true)
	f.run("", "import", overrideAddress, testID)

	f.run("", "plan", "-refresh=false", "-replace="+overrideAddress, "-out=replace.tfplan")
	first.assertRequests(t, 2, 0)

	t.Setenv(fixtureEndpointEnv, second.server.URL)
	// Terraform can reject the pinned value during final planning, before Create.
	f.run("invalid new value for .hub_fingerprint", "apply", "replace.tfplan")
	second.assertNoRequests(t)

	f.run("Hub endpoint differs", "plan", "-refresh=false", "-replace="+overrideAddress)
	second.assertNoRequests(t)
}

type overrideHub struct {
	server   *httptest.Server
	mu       sync.Mutex
	requests int
	reads    int
	writes   int
	revision int64
	value    string
}

func startOverrideHub(t *testing.T, value string) *overrideHub {
	t.Helper()
	h := &overrideHub{revision: 7, value: value}
	h.server = httptest.NewTLSServer(h)
	t.Cleanup(h.server.Close)
	return h
}

func (h *overrideHub) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.requests++
	w.Header().Set("Content-Type", "application/json")
	switch req.Method + " " + req.URL.RequestURI() {
	case "GET " + authPath:
		id, kind := testUser, "uat"
		switch req.Header.Get("Authorization") {
		case "Bearer " + testToken:
		case "Bearer fixture-renewed":
			kind = "interactive"
		case "Bearer fixture-other":
			id = "314a045a-9790-49db-986e-a42fb4833dea"
		default:
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, authDocument("user", kind, "hub", id))
	case "GET " + adminPath:
		h.reads++
		_, _ = io.WriteString(w, adminDocument(h.revision, false, h.value))
	case "PUT " + adminPath:
		h.writes++
		var update overrideRequest
		if err := json.NewDecoder(req.Body).Decode(&update); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		value, ok := update.Overrides[testName]
		if !ok || len(update.Overrides) != 1 || update.ExpectedRevision != h.revision {
			w.WriteHeader(http.StatusConflict)
			return
		}
		h.revision++
		h.value = "null"
		if value != nil {
			h.value = fmt.Sprint(*value)
		}
		_, _ = io.WriteString(w, adminDocument(h.revision, false, h.value))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (h *overrideHub) assertRequests(t *testing.T, reads, writes int) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.reads != reads || h.writes != writes {
		t.Fatalf("Hub %s received %d reads and %d writes; want %d reads and %d writes",
			h.server.URL, h.reads, h.writes, reads, writes)
	}
}

func (h *overrideHub) assertNoRequests(t *testing.T) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.requests != 0 {
		t.Fatalf("Hub %s received %d HTTP requests (%d experiment reads, %d writes); want no requests",
			h.server.URL, h.requests, h.reads, h.writes)
	}
}

type terraformFixture struct {
	t                *testing.T
	bin, dir, second string
}

func newTerraformFixture(t *testing.T, bin string, first, second *overrideHub) terraformFixture {
	t.Helper()
	f := terraformFixture{t: t, bin: bin, dir: t.TempDir(), second: second.server.URL}
	pluginDir := filepath.Join(f.dir, "bin")
	if err := os.Mkdir(pluginDir, 0700); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(executable, filepath.Join(pluginDir, "terraform-provider-scion")); err != nil {
		t.Fatal(err)
	}
	f.writeFile("terraform.rc", fmt.Sprintf("provider_installation {\n dev_overrides { \"local/scion\" = %q }\n}\n", pluginDir))
	t.Setenv(fixtureProviderEnv, "1")
	t.Setenv(fixtureEndpointEnv, first.server.URL)
	t.Setenv(fixtureTokenEnv, testToken)
	var roots []byte
	for _, h := range []*overrideHub{first, second} {
		roots = append(roots, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: h.server.Certificate().Raw})...)
	}
	t.Setenv(fixtureRootsEnv, string(roots))
	return f
}

func (f terraformFixture) config(alias string, override bool) {
	f.t.Helper()
	f.writeFile("main.tf", fmt.Sprintf(`terraform {
  required_providers {
    scion = { source = "local/scion" }
  }
}
provider "scion" {
  alias = "primary"
}
provider "scion" {
  alias    = "secondary"
  endpoint = %q
}
resource "scion_experiment_override" "managed" {
  provider = scion.%s
  name     = %q
  override = %t
  lifecycle {
    create_before_destroy = true
  }
}
`, f.second, alias, testName, override))
}

func (f terraformFixture) writeFile(name, content string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(content), 0600); err != nil {
		f.t.Fatal(err)
	}
}

func (f terraformFixture) run(want string, args ...string) {
	f.t.Helper()
	if args[0] != "state" {
		args = append([]string{args[0], "-no-color"}, args[1:]...)
	}
	cmd := exec.CommandContext(f.t.Context(), f.bin, args...)
	cmd.Dir = f.dir
	cmd.Env = append(os.Environ(), "TF_CLI_CONFIG_FILE="+filepath.Join(f.dir, "terraform.rc"),
		"TF_DATA_DIR="+filepath.Join(f.dir, ".terraform"), "TF_IN_AUTOMATION=1", "CHECKPOINT_DISABLE=1")
	output, err := cmd.CombinedOutput()
	if (want == "" && err != nil) || (want != "" && (err == nil || !strings.Contains(strings.Join(strings.Fields(string(output)), " "), want))) {
		f.t.Fatalf("terraform %v: got %v, want %q\n%s", args, err, want, output)
	}
}

func (f terraformFixture) removeStateBinding() {
	f.t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir, "terraform.tfstate"))
	if err != nil {
		f.t.Fatal(err)
	}
	for _, secret := range []string{testUser, testToken, "fixture-renewed", "fixture-other"} {
		if strings.Contains(string(raw), secret) {
			f.t.Fatal("Terraform state contains a raw principal ID or credential")
		}
	}
	// Retain the state envelope and remove only the two fields absent in old states.
	var state map[string]json.RawMessage
	if err := json.Unmarshal(raw, &state); err != nil {
		f.t.Fatal(err)
	}
	var resources []map[string]json.RawMessage
	if err := json.Unmarshal(state["resources"], &resources); err != nil || len(resources) != 1 {
		f.t.Fatalf("expected one resource in Terraform state: %v", err)
	}
	var instances []map[string]json.RawMessage
	if err := json.Unmarshal(resources[0]["instances"], &instances); err != nil || len(instances) != 1 {
		f.t.Fatalf("expected one instance in Terraform state: %v", err)
	}
	var attributes map[string]json.RawMessage
	if err := json.Unmarshal(instances[0]["attributes"], &attributes); err != nil {
		f.t.Fatal(err)
	}
	for _, field := range []string{"hub_fingerprint", "principal_fingerprint"} {
		var digest string
		if err := json.Unmarshal(attributes[field], &digest); err != nil || len(digest) != 64 {
			f.t.Fatalf("expected a stored fingerprint for %s", field)
		}
		delete(attributes, field)
	}
	instances[0]["attributes"], _ = json.Marshal(attributes)
	resources[0]["instances"], _ = json.Marshal(instances)
	state["resources"], _ = json.Marshal(resources)
	raw, err = json.Marshal(state)
	if err != nil {
		f.t.Fatal(err)
	}
	f.writeFile("terraform.tfstate", string(raw))
}
