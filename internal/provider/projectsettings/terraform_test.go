package projectsettings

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
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

const (
	projectA = "5215c1a8-c010-4ed1-8f6e-e85b3f36f8f6"
	projectB = "4cb23a97-b93c-423c-b854-86ee03ad84f8"
	policyA  = "646654d1-1b4f-4fa9-aa03-49031735438e"
	policyB  = "e87a1a39-7e53-45a0-a544-f1e98eca86f5"
	userA    = "314a045a-9790-49db-986e-a42fb4833dea"
	userB    = "4f4cecf6-1698-40e0-aa29-746a1e7777f4"
	marker   = "p03-sensitive-fixture-marker"
)

func TestMain(m *testing.M) {
	if os.Getenv("SCION_P03_TEST_PROVIDER") == "1" {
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

func (fixtureProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}

func (fixtureProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(os.Getenv("SCION_P03_FIXTURE_CERT"))) {
		resp.Diagnostics.AddError("Fixture configuration failed", "Invalid fixture certificate.")
		return
	}
	client, err := hub.NewWithRootCAs(os.Getenv("SCION_P03_FIXTURE_ENDPOINT"), marker, roots)
	if err != nil {
		resp.Diagnostics.AddError("Fixture configuration failed", err.Error())
		return
	}
	resp.ResourceData, resp.DataSourceData, resp.ActionData = client, client, client
}

func (fixtureProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{NewProjectSettingsDataSource, NewProjectMessagingPolicyDataSource, NewMessagePolicyDecisionsDataSource}
}

func (fixtureProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{NewProjectMessagePolicyResource}
}

func (fixtureProvider) Actions(context.Context) []func() action.Action {
	return []func() action.Action{NewProjectSettingsSetAction, NewProjectMessagingPolicySetAction, NewProjectMessagePolicyTestAction}
}

type terraformFixture struct {
	t   *testing.T
	bin string
	dir string
	env []string
}

func startTerraform(t *testing.T, handler http.HandlerFunc) terraformFixture {
	t.Helper()
	bin, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("terraform is not installed")
	}
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.Mkdir(binDir, 0700); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(executable, filepath.Join(binDir, "terraform-provider-scion")); err != nil {
		t.Fatal(err)
	}
	rc := filepath.Join(dir, "terraform.rc")
	writeFile(t, rc, fmt.Sprintf("provider_installation {\n dev_overrides { \"local/scion\" = %q }\n}\n", binDir))
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	return terraformFixture{t: t, bin: bin, dir: dir, env: append(os.Environ(),
		"TF_CLI_CONFIG_FILE="+rc, "TF_DATA_DIR="+filepath.Join(dir, ".terraform"), "TF_IN_AUTOMATION=1",
		"CHECKPOINT_DISABLE=1", "SCION_P03_TEST_PROVIDER=1", "SCION_P03_FIXTURE_ENDPOINT="+server.URL,
		"SCION_P03_FIXTURE_CERT="+string(certificate))}
}

func writeFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func (f terraformFixture) config(body string) {
	f.t.Helper()
	writeFile(f.t, filepath.Join(f.dir, "main.tf"), `terraform {
  required_providers {
    scion = { source = "local/scion" }
  }
}
`+body)
}

func (f terraformFixture) run(want string, args ...string) string {
	f.t.Helper()
	if args[0] != "state" && args[0] != "version" {
		args = append([]string{args[0], "-no-color"}, args[1:]...)
	}
	cmd := exec.CommandContext(f.t.Context(), f.bin, args...)
	cmd.Dir, cmd.Env = f.dir, f.env
	output, err := cmd.CombinedOutput()
	out := string(output)
	if (want == "" && err != nil) || (want != "" && (err == nil || !strings.Contains(strings.Join(strings.Fields(out), " "), want))) {
		f.t.Fatalf("terraform %v: got %v, want %q\n%s", args, err, want, out)
	}
	if strings.Contains(out, marker) {
		f.t.Fatal("Terraform output or state contains the fixture secret")
	}
	return out
}

func (f terraformFixture) supportsActions() bool {
	f.t.Helper()
	var version struct {
		Terraform string `json:"terraform_version"`
	}
	if err := json.Unmarshal([]byte(f.run("", "version", "-json")), &version); err != nil {
		f.t.Fatal(err)
	}
	var major, minor int
	if _, err := fmt.Sscanf(version.Terraform, "%d.%d", &major, &minor); err != nil {
		f.t.Fatal(err)
	}
	return major > 1 || major == 1 && minor >= 14
}
