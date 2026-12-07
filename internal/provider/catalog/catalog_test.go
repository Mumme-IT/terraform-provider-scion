package catalog

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/Mumme-IT/scion-terraform-provider/internal/signedupload"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

const (
	fixtureToken = "fixture-catalog-token"
	projectID    = "10000000-0000-4000-8000-000000000001"
	userID       = "10000000-0000-4000-8000-000000000002"
	templateID   = "20000000-0000-4000-8000-000000000001"
	harnessID    = "20000000-0000-4000-8000-000000000002"
	otherID      = "20000000-0000-4000-8000-000000000003"
)

// Terraform launches the test binary as a protocol 6 provider.
func TestMain(m *testing.M) {
	if os.Getenv("SCION_F01_TEST_PROVIDER") == "1" {
		objectStorageClient = catalogStorageFixtureClient()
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

func catalogStorageFixtureClient() *signedupload.Client {
	addr := os.Getenv("SCION_F01_STORAGE_ADDR")
	roots := x509.NewCertPool()
	trusted := roots.AppendCertsFromPEM([]byte(os.Getenv("SCION_F01_STORAGE_CERT")))
	host, _, err := net.SplitHostPort(addr)
	loopback := err == nil && net.ParseIP(host).IsLoopback()
	return signedupload.NewClient(&http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{RootCAs: roots, ServerName: host, MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, destination string) (net.Conn, error) {
			if destination != "storage.googleapis.com:443" || !loopback || !trusted {
				return nil, errors.New("unexpected storage fixture destination")
			}
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	})
}

type testProvider struct{}

func (testProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
}

func (testProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}

func (testProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(os.Getenv("SCION_F01_FIXTURE_CERT"))) {
		resp.Diagnostics.AddError("Fixture configuration failed", "Invalid fixture certificate.")
		return
	}
	token := os.Getenv("SCION_F01_FIXTURE_TOKEN")
	if token == "" {
		token = fixtureToken
	}
	client, err := hub.NewWithRootCAs(os.Getenv("SCION_F01_FIXTURE_ENDPOINT"), token, roots)
	if err != nil {
		resp.Diagnostics.AddError("Fixture configuration failed", err.Error())
		return
	}
	resp.ResourceData = client
	resp.DataSourceData = client
}

func (testProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{NewTemplateResource, NewHarnessConfigResource}
}

func (testProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		NewHarnessConfigDataSource, NewTemplatesDataSource, NewHarnessConfigsDataSource, NewCatalogDiscoveryDataSource,
	}
}

type terraformFixture struct {
	t           *testing.T
	bin, dir    string
	environment []string
}

func catalogServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+fixtureToken {
			t.Error("catalog request did not use fixture authentication")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-ID", "fixture-catalog")
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

func newTerraformFixture(t *testing.T, server *httptest.Server) terraformFixture {
	t.Helper()
	bin, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("terraform is not installed")
	}
	dir := t.TempDir()
	plugins := filepath.Join(dir, "bin")
	if err := os.Mkdir(plugins, 0700); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(executable, filepath.Join(plugins, "terraform-provider-scion")); err != nil {
		t.Fatal(err)
	}
	cliConfig := filepath.Join(dir, "terraform.rc")
	writeFixture(t, cliConfig, fmt.Sprintf("provider_installation {\n dev_overrides { \"local/scion\" = %q }\n}", plugins))
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	return terraformFixture{t, bin, dir, append(os.Environ(),
		"TF_CLI_CONFIG_FILE="+cliConfig, "TF_DATA_DIR="+filepath.Join(dir, ".terraform"),
		"TF_IN_AUTOMATION=1", "SCION_F01_TEST_PROVIDER=1",
		"SCION_F01_FIXTURE_ENDPOINT="+server.URL+"/api/v1", "SCION_F01_FIXTURE_CERT="+string(cert),
	)}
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
	cmd.Dir, cmd.Env = f.dir, f.environment
	output, err := cmd.CombinedOutput()
	return string(output), err
}

func (f terraformFixture) mustRun(args ...string) string {
	f.t.Helper()
	output, err := f.run(args...)
	if err != nil {
		f.t.Fatalf("terraform %v: %v\n%s", args, err, output)
	}
	return output
}

func (f terraformFixture) mustFail(want string, args ...string) {
	f.t.Helper()
	output, err := f.run(args...)
	if err == nil || !strings.Contains(strings.Join(strings.Fields(output), " "), want) {
		f.t.Fatalf("terraform %v: expected failure containing %q, got %v\n%s", args, want, err, output)
	}
}

func writeFixture(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func fixtureJSON(t *testing.T, w http.ResponseWriter, status int, value any) {
	t.Helper()
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Error(err)
	}
}

func fixtureBody(t *testing.T, r *http.Request, want map[string]any) {
	t.Helper()
	var got map[string]any
	if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
		t.Errorf("decode %s %s: %v", r.Method, r.URL, err)
	} else if !reflect.DeepEqual(got, want) {
		t.Errorf("%s %s body = %#v; want %#v", r.Method, r.URL, got, want)
	}
}

func fixtureItem(scope, scopeID, id, name, slug, status string) map[string]any {
	return map[string]any{
		"scope": scope, "scopeId": scopeID, "id": id, "name": name, "slug": slug, "status": status,
		"storageUri": "gs://fixture-do-not-store/", "agentConfig": map[string]string{"value": "fixture-do-not-store"},
	}
}

func fixtureManifest(item map[string]any) {
	item["contentHash"] = "fixture-manifest-hash"
	item["files"] = []map[string]any{
		{"path": "z.txt", "size": 1, "hash": "fixture-z", "mode": "0755", "url": "https://fixture-do-not-store/"},
		{"path": "a.txt", "size": 0, "hash": "fixture-a"},
	}
}

func TestTerraformMetadataLifecycle(t *testing.T) {
	for _, family := range []struct {
		typeName, collection, wrapper, id, status string
	}{
		{"template", "templates", "template", templateID, "pending"},
		{"harness_config", "harness-configs", "harnessConfig", harnessID, "active"},
	} {
		t.Run(family.typeName, func(t *testing.T) {
			var mu sync.Mutex
			var item map[string]any
			var creates, updates, deletes int
			var masked bool
			collection := "/api/v1/" + family.collection
			server := catalogServer(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.Method == http.MethodPost && r.URL.RequestURI() == collection:
					creates++
					want := map[string]any{
						"name": "Catalog Item", "slug": "", "description": "Original", "displayName": "",
						"scope": "project", "scopeId": projectID,
					}
					item = fixtureItem("project", projectID, family.id, "Catalog Item", "catalog-item", family.status)
					item["description"] = "Original"
					if family.typeName == "harness_config" {
						want["harness"], item["harness"] = "claude", "claude"
					}
					fixtureBody(t, r, want)
					fixtureJSON(t, w, http.StatusCreated, map[string]any{
						family.wrapper: item, "uploadUrls": []string{"https://fixture-do-not-store/"},
					})
				case r.Method == http.MethodGet && r.URL.RequestURI() == collection+"/"+family.id:
					if masked || item == nil {
						fixtureJSON(t, w, http.StatusNotFound, map[string]any{
							"error": map[string]string{"code": "not_found", "message": "fixture-unredacted-error"},
						})
						return
					}
					fixtureJSON(t, w, http.StatusOK, item)
				case r.Method == http.MethodPut && r.URL.RequestURI() == collection+"/"+family.id:
					updates++
					fixtureBody(t, r, map[string]any{
						"name": "Renamed Item", "slug": "catalog-item", "description": "", "displayName": "",
					})
					item["name"], item["description"] = "Renamed Item", ""
					fixtureJSON(t, w, http.StatusOK, item)
				case r.Method == http.MethodDelete && r.URL.RequestURI() == collection+"/"+family.id+"?deleteFiles=false":
					deletes++
					if item["contentHash"] != "fixture-manifest-hash" {
						t.Error("metadata update did not preserve the manifest")
					}
					item = nil
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected lifecycle request: %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusBadRequest)
				}
			})

			tf := newTerraformFixture(t, server)
			address := "scion_" + family.typeName + ".example"
			config := fmt.Sprintf(`
resource "scion_%s" "example" {
  scope       = "project"
  scope_id    = %q
  name        = "Catalog Item"
  description = "Original"
`, family.typeName, projectID)
			if family.typeName == "harness_config" {
				config += "  initial_harness = \"claude\"\n"
			}
			config += "}\n"
			tf.config(config)
			tf.mustRun("apply", "-no-color", "-auto-approve")
			state := tf.mustRun("show", "-json")
			assertCatalogState(t, state, `"id":"project/`+projectID+"/"+family.id+`"`,
				`"status":"`+family.status+`"`, `"content_published":false`, `"manifest":[]`)
			tf.mustRun("plan", "-no-color", "-detailed-exitcode")

			// Publish externally, then update only metadata through Terraform.
			mu.Lock()
			item["status"] = "active"
			fixtureManifest(item)
			mu.Unlock()
			tf.config(strings.NewReplacer("Catalog Item", "Renamed Item", `"Original"`, `""`).Replace(config))

			// A saved plan must not replace metadata changed after planning.
			tf.mustRun("plan", "-no-color", "-out=plan")
			mu.Lock()
			item["description"] = "External update"
			mu.Unlock()
			tf.mustFail("metadata changed after planning", "apply", "-no-color", "plan")
			mu.Lock()
			item["description"] = "Original"
			mu.Unlock()

			tf.mustRun("apply", "-no-color", "-auto-approve")
			assertCatalogState(t, tf.mustRun("show", "-json"), `"name":"Renamed Item"`, `"slug":"catalog-item"`,
				`"content_published":true`, `"content_hash":"fixture-manifest-hash"`,
				`"manifest":[{"hash":"fixture-a","mode":"0644","path":"a.txt","size":0},{"hash":"fixture-z","mode":"0755","path":"z.txt","size":1}]`)

			tf.mustRun("state", "rm", "-no-color", address)
			tf.mustFail("different or invalid catalog identity", "import", "-no-color", address, "global/"+family.id)
			tf.mustRun("import", "-no-color", address, "project/"+projectID+"/"+family.id)
			tf.mustRun("plan", "-no-color", "-detailed-exitcode")
			mu.Lock()
			masked = true
			mu.Unlock()
			tf.mustFail("absence cannot be verified", "plan", "-no-color")
			tf.mustFail("absence cannot be verified", "destroy", "-refresh=false", "-no-color", "-auto-approve")
			assertCatalogState(t, tf.mustRun("show", "-json"), `"id":"project/`+projectID+"/"+family.id+`"`)
			mu.Lock()
			masked = false
			mu.Unlock()
			tf.mustRun("destroy", "-no-color", "-auto-approve")
			mu.Lock()
			defer mu.Unlock()
			if creates != 1 || updates != 1 || deletes != 1 {
				t.Fatalf("got %d creates, %d updates, %d deletes; each must occur exactly once", creates, updates, deletes)
			}
		})
	}
}

func assertCatalogState(t *testing.T, state string, want ...string) {
	t.Helper()
	for _, text := range want {
		if !strings.Contains(state, text) {
			t.Errorf("missing %s in Terraform JSON:\n%s", text, state)
		}
	}
	if strings.Contains(state, "fixture-do-not-store") || strings.Contains(state, fixtureToken) {
		t.Error("Terraform JSON contains fixture storage or credential information")
	}
}

func TestTerraformScopedLookupAndDiscovery(t *testing.T) {
	global := fixtureItem("global", "", harnessID, "shared", "shared", "active")
	project := fixtureItem("project", projectID, templateID, "shared", "shared", "active")
	user := fixtureItem("user", userID, otherID, "shared", "shared", "pending")
	slugOnly := fixtureItem("project", projectID, otherID, "Other", "shared", "active")
	var badIdentity, wrongScope, repeatedCursor, partial atomic.Bool
	server := catalogServer(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case r.Method == http.MethodGet && r.URL.RequestURI() == "/api/v1/auth/me":
			id := userID
			if badIdentity.Load() {
				id = projectID
			}
			fixtureJSON(t, w, http.StatusOK, map[string]string{"id": id, "principalKind": "user"})
		case r.Method == http.MethodGet && r.URL.RequestURI() == "/api/v1/harness-configs/"+otherID:
			fixtureJSON(t, w, http.StatusOK, user)
		case r.Method == http.MethodGet && r.URL.RequestURI() == "/api/v1/harness-configs/"+templateID:
			fixtureJSON(t, w, http.StatusOK, project)
		case r.Method == http.MethodGet && r.URL.RequestURI() == "/api/v1/harness-configs/"+harnessID:
			fixtureJSON(t, w, http.StatusOK, global)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/harness-configs":
			var entries = []map[string]any{}
			next, total := "", 0
			switch {
			case q.Get("scope") == "global" && q.Get("scopeId") == "" && q.Get("status") == "active":
				entries, total = []map[string]any{global}, 1
			case q.Get("scope") == "user" && q.Get("scopeId") == userID && q.Get("status") == "pending":
				entries, total = []map[string]any{user}, 1
			case q.Get("scope") == "project" && q.Get("scopeId") == projectID && q.Get("status") == "active":
				total = 2
				switch q.Get("cursor") {
				case "":
					entries, next = []map[string]any{slugOnly}, "fixture+opaque/="
					if wrongScope.Load() {
						entries = []map[string]any{global}
					}
				case "fixture+opaque/=":
					entries = []map[string]any{project}
					if repeatedCursor.Load() {
						next = "fixture+opaque/="
					}
					if partial.Load() {
						entries = []map[string]any{}
					}
				default:
					t.Errorf("unexpected cursor %q", q.Get("cursor"))
				}
			case q.Get("name") != "shared" || (q.Get("status") != "pending" && q.Get("status") != "archived" && q.Get("status") != "active"):
				t.Errorf("unexpected harness config query: %s", r.URL)
			}
			fixtureJSON(t, w, http.StatusOK, map[string]any{"harnessConfigs": entries, "totalCount": total, "nextCursor": next})
		case r.Method == http.MethodGet && r.URL.RequestURI() == "/api/v1/templates?scope=project&scopeId="+projectID+"&status=active":
			fixtureJSON(t, w, http.StatusOK, map[string]any{"templates": []map[string]any{project}, "totalCount": 1})
		case r.Method == http.MethodPost && r.URL.RequestURI() == "/api/v1/resources/discover":
			fixtureBody(t, r, map[string]any{
				"scope": "global", "kind": "template", "sourceUrl": "https://example.test/catalog.tar.gz",
			})
			fixtureJSON(t, w, http.StatusOK, map[string]any{"resources": []string{"z", "a"}, "skipped": []string{"b"}, "count": 2})
		case r.Method == http.MethodPost && r.URL.RequestURI() == "/api/v1/projects/"+projectID+"/discover-harness-configs":
			fixtureBody(t, r, map[string]any{"workspacePath": "catalog/configs"})
			fixtureJSON(t, w, http.StatusOK, map[string]any{"resources": []string{"custom"}, "count": 1})
		default:
			t.Errorf("unexpected lookup request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	tf := newTerraformFixture(t, server)
	tf.config(fmt.Sprintf(`
data "scion_harness_config" "global" {
  scope = "global"
  name  = "shared"
}
data "scion_harness_config" "project" {
  scope    = "project"
  scope_id = %[1]q
  name     = "shared"
}
data "scion_harness_config" "user" {
  scope    = "user"
  scope_id = %[2]q
  name     = "shared"
}
data "scion_harness_configs" "listed" {
  scope    = "project"
  scope_id = %[1]q
}
data "scion_templates" "listed" {
  scope    = "project"
  scope_id = %[1]q
}
data "scion_catalog_discovery" "remote" {
  kind       = "template"
  scope      = "global"
  source_url = "https://example.test/catalog.tar.gz"
}
data "scion_catalog_discovery" "workspace" {
  kind           = "harness-config"
  scope          = "project"
  scope_id       = %[1]q
  workspace_path = "catalog/configs"
}
output "scope_ids" {
  value = [
    data.scion_harness_config.global.item.id,
    data.scion_harness_config.project.item.id,
    data.scion_harness_config.user.item.id,
  ]
}
output "listed" {
  value = [length(data.scion_harness_configs.listed.items), length(data.scion_templates.listed.items)]
}
output "discoveries" {
  value = [data.scion_catalog_discovery.remote.resources, data.scion_catalog_discovery.workspace.resources]
}
output "discovery_counts" {
 value = [data.scion_catalog_discovery.remote.resource_count, data.scion_catalog_discovery.workspace.resource_count]
}
`, projectID, userID))
	tf.mustRun("plan", "-no-color", "-out=plan")
	plan := tf.mustRun("show", "-json", "plan")
	assertCatalogState(t, plan)
	assertPlanOutputs(t, plan, map[string]string{
		"scope_ids":        fmt.Sprintf(`["global/%s","project/%s/%s","user/%s/%s"]`, harnessID, projectID, templateID, userID, otherID),
		"discoveries":      `[["a","z"],["custom"]]`,
		"discovery_counts": `[2,1]`,
		"listed":           `[2,1]`,
	})

	for _, scenario := range []struct {
		name string
		flag *atomic.Bool
		want string
	}{
		{"wrong principal", &badIdentity, "scope_id does not match the authenticated Hub user"},
		{"wrong scope", &wrongScope, "different or invalid catalog identity"},
		{"repeated cursor", &repeatedCursor, "repeated a catalog cursor"},
		{"partial list", &partial, "partial or inconsistent catalog listing"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			scenario.flag.Store(true)
			defer scenario.flag.Store(false)
			tf := tf
			tf.t = t
			tf.mustFail(scenario.want, "plan", "-no-color")
		})
	}
}

func assertPlanOutputs(t *testing.T, raw string, want map[string]string) {
	t.Helper()
	var plan struct {
		PlannedValues struct {
			Outputs map[string]struct {
				Value json.RawMessage `json:"value"`
			} `json:"outputs"`
		} `json:"planned_values"`
	}
	if err := json.Unmarshal([]byte(raw), &plan); err != nil {
		t.Fatal(err)
	}
	for output, expected := range want {
		if got := string(plan.PlannedValues.Outputs[output].Value); got != expected {
			t.Errorf("planned %s = %s; want %s", output, got, expected)
		}
	}
}
