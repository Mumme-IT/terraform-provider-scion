package quota

import (
	"context"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

const quotaProviderAddress = "registry.terraform.io/mumme-it/scion"

func TestMain(m *testing.M) {
	if os.Getenv("SCION_QUOTA_TEST_PLUGIN") == "1" {
		err := providerserver.Serve(context.Background(), func() provider.Provider { return quotaFixtureProvider{} },
			providerserver.ServeOpts{Address: quotaProviderAddress, ProtocolVersion: 6})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

type quotaFixtureProvider struct{}

func (quotaFixtureProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
}

func (quotaFixtureProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {
}

func (quotaFixtureProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	client, err := hub.New(os.Getenv("SCION_QUOTA_TEST_HUB"), fixtureToken)
	if err != nil {
		resp.Diagnostics.AddError("Fixture client", err.Error())
		return
	}
	resp.ResourceData = client
}

func (quotaFixtureProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{NewLimitResource, NewEntitlementResource}
}

func (quotaFixtureProvider) DataSources(context.Context) []func() datasource.DataSource { return nil }

func TestTerraformQuotaSavedReplacementRejectsAnotherHub(t *testing.T) {
	terraform, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("Terraform CLI is not on PATH")
	}
	dir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(dir, "terraform-provider-scion")); err != nil {
		t.Fatal(err)
	}
	write := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("terraform.rc", fmt.Sprintf(`provider_installation {
  dev_overrides { %q = %q }
  direct {}
}`, quotaProviderAddress, dir))
	write("main.tf", fmt.Sprintf(`terraform {
  required_providers {
    scion = { source = "mumme-it/scion" }
  }
}
resource "scion_limit" "example" {
  name = "owned"
  resource_type = "agent"
  default_value = 10
  lifecycle { create_before_destroy = true }
}
resource "scion_entitlement" "example" {
  limit_id = %q
  subject_type = "system_default"
  scope_type = "system"
  value = 4
  lifecycle { create_before_destroy = true }
}`, limitID))

	items := quotaContractItems()
	first := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveQuotaIdentity(w, r, quotaUserID) {
			return
		}
		for _, item := range items {
			if r.Method == http.MethodGet && r.URL.Path == item.route {
				writeJSON(w, http.StatusOK, item.item)
				return
			}
		}
		t.Errorf("unexpected request to original Hub: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer first.Close()
	var wrongHubCalls atomic.Int32
	second := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !serveQuotaIdentity(w, r, quotaUserID) {
			wrongHubCalls.Add(1)
			t.Errorf("quota route reached on another Hub: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer second.Close()
	roots := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: first.Certificate().Raw}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: second.Certificate().Raw})...)
	write("roots.pem", string(roots))

	run := func(endpoint, rejected string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), terraform, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "SCION_QUOTA_TEST_PLUGIN=1", "SCION_QUOTA_TEST_HUB="+endpoint,
			"SSL_CERT_FILE="+filepath.Join(dir, "roots.pem"), "TF_CLI_CONFIG_FILE="+filepath.Join(dir, "terraform.rc"),
			"TF_IN_AUTOMATION=1")
		out, err := cmd.CombinedOutput()
		if (err != nil) != (rejected != "") || !strings.Contains(string(out), rejected) {
			t.Fatalf("terraform %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	addresses := []string{"scion_limit.example", "scion_entitlement.example"}
	for i, address := range addresses {
		run(first.URL, "", "import", "-no-color", address, items[i].importID)
	}
	for _, address := range addresses {
		out := run(first.URL, "", "plan", "-no-color", "-replace="+address, "-out=replacement.tfplan")
		if !strings.Contains(out, "create replacement and then destroy") {
			t.Fatalf("expected a create-before-destroy plan for %s:\n%s", address, out)
		}
		run(second.URL, ".scope_fingerprint", "apply", "-no-color", "replacement.tfplan")
	}
	if calls := wrongHubCalls.Load(); calls != 0 {
		t.Fatalf("sent %d quota requests to another Hub", calls)
	}
}
