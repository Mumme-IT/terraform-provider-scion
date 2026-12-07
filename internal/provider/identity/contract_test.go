package identity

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
	callerID = "fdfd1978-2909-4576-aead-ad0f59802db8"
	otherID  = "f9aaa573-730d-4978-9597-ccd1ce05976a"
	tokenID  = "c4956da6-e15c-43fd-90a0-70555bfbf651"
)

type fixtureProvider struct{}

func TestMain(m *testing.M) {
	if os.Getenv("SCION_I01_TEST_PROVIDER") == "1" {
		err := providerserver.Serve(context.Background(), func() provider.Provider { return fixtureProvider{} },
			providerserver.ServeOpts{Address: "registry.terraform.io/local/scion"})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

func (fixtureProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
}

func (fixtureProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}

func (fixtureProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(os.Getenv("SCION_I01_CERT"))) {
		resp.Diagnostics.AddError("Fixture configuration failed", "Invalid fixture certificate.")
		return
	}
	client, err := hub.NewWithRootCAs(os.Getenv("SCION_I01_ENDPOINT"), "fixture-bearer", roots)
	if err != nil {
		resp.Diagnostics.AddError("Fixture configuration failed", err.Error())
		return
	}
	resp.DataSourceData, resp.ResourceData, resp.ActionData = client, client, client
}

func (fixtureProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{NewAccessTokensDataSource}
}

func (fixtureProvider) Actions(context.Context) []func() action.Action {
	return []func() action.Action{NewAccessTokenRevokeAction}
}

func (fixtureProvider) Resources(context.Context) []func() resource.Resource { return nil }

func terraformFixture(t *testing.T, handler http.HandlerFunc) (writeConfig func(string), run func(...string) (string, error)) {
	t.Helper()
	tf, err := exec.LookPath("terraform")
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
	write := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("terraform.rc", fmt.Sprintf(`provider_installation {
  dev_overrides { "local/scion" = %q }
}`, binDir))
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-bearer" {
			t.Error("missing fixture Bearer credential")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	return func(config string) {
			write("main.tf", `terraform {
  required_providers {
    scion = { source = "local/scion" }
  }
}
`+config)
		}, func(args ...string) (string, error) {
			t.Helper()
			cmd := exec.CommandContext(t.Context(), tf, args...)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(),
				"TF_CLI_CONFIG_FILE="+filepath.Join(dir, "terraform.rc"),
				"TF_DATA_DIR="+filepath.Join(dir, ".terraform"),
				"TF_IN_AUTOMATION=1", "SCION_I01_TEST_PROVIDER=1",
				"SCION_I01_ENDPOINT="+server.URL, "SCION_I01_CERT="+string(cert),
			)
			out, err := cmd.CombinedOutput()
			return string(out), err
		}
}

func TestTerraformAccessTokenMetadataAndExplicitRevoke(t *testing.T) {
	for _, credential := range []string{"interactive", "uat"} {
		t.Run(credential, func(t *testing.T) {
			var revokeRequests int
			write, run := terraformFixture(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/auth/me":
					fmt.Fprintf(w, `{"id":%q,"principalKind":"user","credentialKind":%q,"credentialScope":"hub"}`, callerID, credential)
				case "GET /api/v1/auth/tokens":
					if credential != "interactive" {
						t.Error("a limited credential reached token metadata")
					}
					fmt.Fprintf(w, `{"items":[{"id":%q,"name":"fixture","boundary":{"kind":"hub"},"scopes":["user:read"],"revoked":false,"created":"2026-01-02T03:04:05Z","token":"secret-canary","keyHash":"hash-canary"}]}`, tokenID)
				case "POST /api/v1/auth/tokens/" + tokenID + "/revoke":
					revokeRequests++
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			write(fmt.Sprintf(`
data "scion_access_tokens" "mine" {
  user_id = %q
}
output "tokens" {
  value = data.scion_access_tokens.mine.items
}
action "scion_access_token_revoke" "one" {
  config {
    user_id = %q
    token_id = %q
  }
}
`, callerID, callerID, tokenID))
			out, err := run("plan", "-no-color")
			if credential == "uat" {
				if err == nil || !strings.Contains(out, "session credential") || revokeRequests != 0 {
					t.Fatalf("expected a refusal for the limited credential: %v\n%s", err, out)
				}
				return
			}
			if err != nil || !strings.Contains(out, tokenID) || strings.Contains(out, "canary") || revokeRequests != 0 {
				t.Fatalf("expected metadata only and no mutations: %v\n%s", err, out)
			}
			out, err = run("apply", "-no-color", "-auto-approve", "-invoke=action.scion_access_token_revoke.one")
			if err != nil || revokeRequests != 1 {
				t.Fatalf("expected one explicit revocation: %v\n%s", err, out)
			}
		})
	}
}
