package githubproject

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

const (
	// The TLS handlers model the Scion API at 8333e761f381d4baa0ea8019712aa76ec97ea03d.
	fixtureToken = "scion-g04-fixture-token"
	projectID    = "62ea5966-fe90-4a05-8ccf-9682bb900674"
	projectPath  = "/api/v1/projects/" + projectID
)

func TestMain(m *testing.M) {
	if os.Getenv("SCION_G04_TEST_PROVIDER") == "1" {
		err := providerserver.Serve(context.Background(), func() provider.Provider {
			return testProvider{}
		}, providerserver.ServeOpts{Address: "registry.terraform.io/local/scion"})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

type testProvider struct{}

func (testProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
}

func (testProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}

func (testProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(os.Getenv("SCION_G04_FIXTURE_CERT"))) {
		resp.Diagnostics.AddError("Fixture configuration failed", "The fixture certificate is missing or invalid.")
		return
	}
	client, err := hub.NewWithRootCAs(os.Getenv("SCION_G04_FIXTURE_ENDPOINT"), fixtureToken, roots)
	if err != nil {
		resp.Diagnostics.AddError("Fixture configuration failed", err.Error())
		return
	}
	resp.ResourceData = client
	resp.DataSourceData = client
	resp.ActionData = client
}

func (testProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{NewInstallationResource, NewExtraReposResource, NewPermissionsResource, NewGitIdentityResource}
}

func (testProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{NewStatusDataSource}
}

func (testProvider) Actions(context.Context) []func() action.Action {
	return []func() action.Action{NewCheckAction}
}

type terraformFixture struct {
	t   *testing.T
	bin string
	dir string
	env []string
}

func newTerraformFixture(t *testing.T, handler http.HandlerFunc) terraformFixture {
	t.Helper()
	bin, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("terraform is not installed")
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+fixtureToken {
			t.Error("missing fixture credential")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	dir := t.TempDir()
	providerBin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(providerBin, filepath.Join(dir, "terraform-provider-scion")); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(dir, "terraform.rc"), fmt.Sprintf(`provider_installation {
  dev_overrides { "local/scion" = %q }
}`, dir))
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	return terraformFixture{t: t, bin: bin, dir: dir, env: append(os.Environ(),
		"TF_CLI_CONFIG_FILE="+filepath.Join(dir, "terraform.rc"), "TF_IN_AUTOMATION=1",
		"SCION_G04_TEST_PROVIDER=1", "SCION_G04_FIXTURE_CERT="+string(cert),
		"SCION_G04_FIXTURE_ENDPOINT="+server.URL)}
}

func (f terraformFixture) config(body string) {
	f.t.Helper()
	writeFixture(f.t, filepath.Join(f.dir, "main.tf"), `terraform {
  required_providers {
    scion = { source = "local/scion" }
  }
}
`+body)
}

func (f terraformFixture) run(args ...string) (string, error) {
	f.t.Helper()
	cmd := exec.CommandContext(f.t.Context(), f.bin, args...)
	cmd.Dir, cmd.Env = f.dir, f.env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (f terraformFixture) mustRun(args ...string) string {
	f.t.Helper()
	out, err := f.run(args...)
	if err != nil {
		f.t.Fatalf("terraform %v: %v\n%s", args, err, out)
	}
	return out
}

func (f terraformFixture) mustFail(diagnostic string, args ...string) {
	f.t.Helper()
	out, err := f.run(args...)
	if err == nil || !strings.Contains(out, diagnostic) {
		f.t.Fatalf("terraform %v: want %q, got %v\n%s", args, diagnostic, err, out)
	}
}

func writeFixture(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}
