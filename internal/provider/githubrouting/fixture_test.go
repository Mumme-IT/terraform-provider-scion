package githubrouting

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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
	fixtureToken = "scion-g05-local-fixture"
	repository   = "testorg/shared"
	projectA     = "00000000-0000-4000-8000-000000000001"
	projectB     = "00000000-0000-4000-8000-000000000002"
	projectC     = "00000000-0000-4000-8000-000000000003"
	principalA   = "00000000-0000-4000-8000-000000000004"
	principalB   = "00000000-0000-4000-8000-000000000005"
	fixturePath  = "/api/v1/github-app/repo-routing"
	projectPath  = "/api/v1/projects/"
	rawSettings  = "fixture-private-settings-text"
	rawError     = "fixture-private-error-text"
	updated      = "2026-03-01T04:05:06Z"
	fetched      = "2026-03-01T04:06:06Z"
)

// TLS fixture for the Scion contract at 8333e761f381d4baa0ea8019712aa76ec97ea03d.
// Both installations manage testorg/shared, but their routing overrides differ.
type fixtureHub struct {
	mu             sync.Mutex
	principal      string
	principalKind  string
	installations  map[int64]bool
	bindings       map[string]int64
	candidates     map[int64][]string
	overrides      map[int64]string
	unauthorized   map[string]bool
	statusByPath   map[string]int
	listOverride   any
	putRouteStatus int
	failRoutePut   bool
	ignoreRoutePut bool
	settings       map[string]settingsValues
	settingsStatus int
	ignoreSettings bool
	options        map[string]any
	calls          []string
	mutations      []string
}

func newFixtureHub() *fixtureHub {
	return &fixtureHub{
		principal: principalA, principalKind: "user",
		installations: map[int64]bool{101: true, 202: true},
		bindings:      map[string]int64{projectA: 101, projectB: 202, projectC: 101},
		candidates:    map[int64][]string{101: {projectA, projectC}, 202: {projectB}},
		overrides:     map[int64]string{202: projectB},
		unauthorized:  make(map[string]bool),
		statusByPath:  make(map[string]int),
		settings:      map[string]settingsValues{projectA: {Text: rawSettings}},
		options:       optionReply("labels", []string{"fixture-label"}, false, fetched, ""),
	}
}

func (h *fixtureHub) start(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+fixtureToken {
			t.Error("missing the fixture credential")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		h.serve(t, w, r)
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

func (h *fixtureHub) change(update func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	update()
}

func (h *fixtureHub) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	h.calls = append(h.calls, r.Method+" "+r.URL.RequestURI())
	if r.Method != http.MethodGet {
		h.mutations = append(h.mutations, r.Method+" "+r.URL.RequestURI())
	}
	w.Header().Set("Content-Type", "application/json")
	fail := func(status int, code string) {
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"error":{"code":%q,"message":%q,"details":%q}}`, code, rawError, rawError)
	}
	reply := func(result any) { _ = json.NewEncoder(w).Encode(result) }
	installation := func(raw string) int64 {
		id, _ := strconv.ParseInt(raw, 10, 64)
		return id
	}
	if status := h.statusByPath[r.URL.Path]; status != 0 {
		fail(status, "fixture_refusal")
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/auth/me":
		reply(map[string]any{"id": h.principal, "principalKind": h.principalKind})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/github-app/installations/"):
		id := installation(strings.TrimPrefix(r.URL.Path, "/api/v1/github-app/installations/"))
		if !h.installations[id] {
			fail(http.StatusNotFound, "not_found")
			return
		}
		reply(map[string]any{"installation_id": id})
	case r.Method == http.MethodGet && r.URL.Path == fixturePath:
		id := installation(r.URL.Query().Get("installation"))
		if id <= 0 || len(r.URL.Query()["installation"]) != 1 {
			t.Errorf("unscoped routing list: %s", r.URL.RequestURI())
			fail(http.StatusBadRequest, "invalid_request")
			return
		}
		if h.listOverride != nil {
			reply(h.listOverride)
			return
		}
		if !h.installations[id] || (len(h.candidates[id]) == 0 && h.overrides[id] == "") {
			reply([]any{})
			return
		}
		reply([]any{h.route(id)})
	case r.Method == http.MethodPut && r.URL.Path == fixturePath+"/"+repository:
		var payload map[string]json.RawMessage
		var id int64
		var primary string
		if json.NewDecoder(r.Body).Decode(&payload) != nil || len(payload) != 2 ||
			json.Unmarshal(payload["installation_id"], &id) != nil ||
			json.Unmarshal(payload["primary_project_id"], &primary) != nil ||
			r.URL.RawQuery != "" {
			t.Error("invalid route body or query")
			fail(http.StatusBadRequest, "invalid_request")
			return
		}
		if h.bindings[primary] != id || !h.installations[id] || h.failRoutePut {
			fail(http.StatusConflict, "not_a_candidate")
			return
		}
		if h.putRouteStatus != 0 {
			w.WriteHeader(h.putRouteStatus)
			return
		}
		before := h.overrides[id]
		h.overrides[id] = primary
		ack := h.route(id)
		if h.ignoreRoutePut {
			h.overrides[id] = before
		}
		reply(ack)
	case r.Method == http.MethodDelete && r.URL.Path == fixturePath+"/"+repository:
		id := installation(r.URL.Query().Get("installation"))
		if id <= 0 || len(r.URL.Query()["installation"]) != 1 {
			t.Errorf("unscoped routing DELETE: %s", r.URL.RequestURI())
			fail(http.StatusBadRequest, "invalid_request")
			return
		}
		if !h.installations[id] {
			fail(http.StatusNotFound, "not_found")
			return
		}
		delete(h.overrides, id)
		w.WriteHeader(http.StatusNoContent)
	case strings.HasPrefix(r.URL.Path, projectPath):
		project, subpath, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, projectPath), "/")
		id := h.bindings[project]
		if id == 0 {
			fail(http.StatusNotFound, "not_found")
			return
		}
		switch {
		case subpath == "github" && r.Method == http.MethodGet:
			reply(map[string]any{
				"project_id": project,
				"remote":     map[string]any{"owner": "TestOrg", "repo": "shared", "on_app_host": true},
				"association": map[string]any{
					"installation_id": id, "authorized": !h.unauthorized[project], "verified": true,
				},
			})
		case subpath == "" && r.Method == http.MethodGet:
			reply(map[string]any{"id": project, "githubInstallationId": id, "updated": updated})
		case subpath == "github/options" && r.Method == http.MethodGet:
			if r.URL.Query().Get("kind") != h.options["kind"] {
				t.Error("wrong GitHub option kind")
			}
			reply(h.options)
		case subpath == "trigger-sources/github" && r.Method == http.MethodGet:
			reply(h.settingsReply(project))
		case subpath == "trigger-sources/github" && r.Method == http.MethodPut:
			if h.settingsStatus != 0 {
				fail(h.settingsStatus, "fixture_refusal")
				return
			}
			var fields map[string]json.RawMessage
			var want settingsValues
			if json.NewDecoder(r.Body).Decode(&fields) != nil || len(fields) != 2 ||
				json.Unmarshal(fields["unmatched_command_reply"], &want.Reply) != nil ||
				json.Unmarshal(fields["unmatched_command_text"], &want.Text) != nil {
				t.Error("invalid settings PUT payload")
				fail(http.StatusBadRequest, "invalid_request")
				return
			}
			if !h.ignoreSettings {
				h.settings[project] = want
			}
			ack := h.settingsReply(project)
			ack["unmatched_command_reply"], ack["unmatched_command_text"] = want.Reply, want.Text
			reply(ack)
		default:
			t.Errorf("unexpected project route %s %s", r.Method, r.URL)
			fail(http.StatusNotFound, "not_found")
		}
	default:
		t.Errorf("unexpected route %s %s", r.Method, r.URL)
		fail(http.StatusNotFound, "not_found")
	}
}

func (h *fixtureHub) route(id int64) map[string]any {
	primary := h.overrides[id]
	status := noPrimary
	var target *string
	if primary != "" {
		status, target = stalePrimary, &primary
	}
	candidates := make([]map[string]any, 0)
	for _, project := range h.candidates[id] {
		candidates = append(candidates, map[string]any{"id": project, "name": rawError, "has_github_triggers": true})
		if project == primary {
			status = activeRoute
		}
	}
	return map[string]any{
		"installation_id": id, "repo": repository, "projects": candidates, "primary_project_id": target, "status": status,
	}
}

func (h *fixtureHub) settingsReply(project string) map[string]any {
	return map[string]any{
		"unmatched_command_reply": h.settings[project].Reply,
		"unmatched_command_text":  h.settings[project].Text,
		"readiness":               map[string]any{"ready": false, "error": rawError, "checked_at": fetched},
		"routing":                 map[string]any{"status": "none", "is_primary": false, "other_projects": []string{rawError}},
		"warnings":                []string{"multi_project_repo", rawError},
	}
}

func optionReply(kind string, values []string, truncated bool, fetchedAt, failure string) map[string]any {
	response := map[string]any{"kind": kind, "values": values, "truncated": truncated}
	if fetchedAt != "" {
		response["fetched_at"] = fetchedAt
	}
	if failure != "" {
		response["error"] = failure
	}
	return response
}

func (h *fixtureHub) assertMutations(t *testing.T, want ...string) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if strings.Join(h.mutations, ",") != strings.Join(want, ",") {
		t.Fatalf("mutation requests = %v; want %v", h.mutations, want)
	}
	h.mutations = nil
}

func fixtureClient(t *testing.T, server *httptest.Server) *hub.Client {
	t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL, fixtureToken, roots)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestMain(m *testing.M) {
	if os.Getenv("SCION_G05_TEST_PROVIDER") == "1" {
		err := providerserver.Serve(context.Background(), func() provider.Provider { return fixtureProvider{} },
			providerserver.ServeOpts{Address: "registry.terraform.io/local/scion", ProtocolVersion: 6})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

type fixtureProvider struct{}

var _ provider.ProviderWithActions = fixtureProvider{}

func (fixtureProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
}

func (fixtureProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}

func (fixtureProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(os.Getenv("SCION_G05_TEST_CERT"))) {
		resp.Diagnostics.AddError("Fixture configuration failed", "Invalid fixture certificate.")
		return
	}
	client, err := hub.NewWithRootCAs(os.Getenv("SCION_G05_TEST_ENDPOINT"), fixtureToken, roots)
	if err != nil {
		resp.Diagnostics.AddError("Fixture configuration failed", err.Error())
		return
	}
	resp.ResourceData, resp.DataSourceData, resp.ActionData = client, client, client
}

func (fixtureProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{NewRepoRoutingResource}
}

func (fixtureProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{NewRepoRoutingsDataSource, NewProjectTriggerSourceSettingsDataSource, NewProjectOptionsDataSource}
}

func (fixtureProvider) Actions(context.Context) []func() action.Action {
	return []func() action.Action{NewProjectTriggerSettingsSetAction}
}

type terraformFixture struct {
	t           *testing.T
	binary      string
	dir         string
	env         []string
	actionReady bool
}

func newTerraformFixture(t *testing.T, server *httptest.Server) terraformFixture {
	t.Helper()
	binary, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("Terraform CLI is not installed")
	}
	f := terraformFixture{t: t, binary: binary, dir: t.TempDir()}
	providerBin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(providerBin, filepath.Join(f.dir, "terraform-provider-scion")); err != nil {
		t.Fatal(err)
	}
	f.write("terraform.rc", fmt.Sprintf(`provider_installation {
  dev_overrides { "local/scion" = %q }
}`, f.dir))
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	f.env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + f.dir, "CHECKPOINT_DISABLE=1", "TF_IN_AUTOMATION=1",
		"TF_CLI_CONFIG_FILE=" + filepath.Join(f.dir, "terraform.rc"), "SCION_G05_TEST_PROVIDER=1",
		"SCION_G05_TEST_CERT=" + string(cert), "SCION_G05_TEST_ENDPOINT=" + server.URL,
	}
	var version struct {
		Value string `json:"terraform_version"`
	}
	if err := json.Unmarshal([]byte(f.run("", "version", "-json")), &version); err != nil {
		t.Fatal(err)
	}
	major, minor := 0, 0
	if _, err := fmt.Sscanf(version.Value, "%d.%d", &major, &minor); err != nil {
		t.Fatal(err)
	}
	if major < 1 || (major == 1 && minor < 11) {
		t.Skipf("Terraform %s does not meet the provider minimum", version.Value)
	}
	f.actionReady = major > 1 || minor >= 14
	t.Logf("Terraform %s", version.Value)
	return f
}

func (f terraformFixture) write(name, text string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(text), 0600); err != nil {
		f.t.Fatal(err)
	}
}

func (f terraformFixture) config(body string) {
	f.t.Helper()
	f.write("main.tf", `terraform {
  required_providers {
    scion = { source = "local/scion" }
  }
}
`+body)
}

func (f terraformFixture) run(failure string, args ...string) string {
	f.t.Helper()
	cmd := exec.CommandContext(f.t.Context(), f.binary, args...)
	cmd.Dir, cmd.Env = f.dir, f.env
	out, err := cmd.CombinedOutput()
	text := string(out)
	switch {
	case failure == "" && err != nil:
		f.t.Fatalf("terraform %v: %v\n%s", args, err, text)
	case failure != "" && (err == nil || !strings.Contains(strings.Join(strings.Fields(text), " "), failure)):
		f.t.Fatalf("terraform %v: want %q, got %v\n%s", args, failure, err, text)
	}
	if strings.Contains(text, rawError) || strings.Contains(text, rawSettings) || strings.Contains(text, fixtureToken) {
		f.t.Fatalf("terraform %v exposed a raw fixture value", args)
	}
	return text
}

func (f terraformFixture) state() map[string]map[string]any {
	f.t.Helper()
	var state struct {
		Values struct {
			Root struct {
				Resources []struct {
					Address string         `json:"address"`
					Values  map[string]any `json:"values"`
				} `json:"resources"`
			} `json:"root_module"`
		} `json:"values"`
	}
	if err := json.Unmarshal([]byte(f.run("", "show", "-json")), &state); err != nil {
		f.t.Fatal(err)
	}
	result := make(map[string]map[string]any)
	for _, entry := range state.Values.Root.Resources {
		result[entry.Address] = entry.Values
	}
	return result
}
