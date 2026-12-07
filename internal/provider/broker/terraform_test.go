package broker_test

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
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/broker"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

func TestMain(m *testing.M) {
	if os.Getenv("SCION_B01_TEST_PROVIDER") == "1" {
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

type fixtureProvider struct{}

func (fixtureProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
}

func (fixtureProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}

func (fixtureProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(os.Getenv("SCION_B01_FIXTURE_CERT"))) {
		resp.Diagnostics.AddError("Fixture configuration failed", "The fixture certificate is missing or invalid.")
		return
	}
	client, err := hub.NewWithRootCAs(os.Getenv("SCION_B01_FIXTURE_ENDPOINT"), os.Getenv("SCION_B01_FIXTURE_TOKEN"), roots)
	if err != nil {
		resp.Diagnostics.AddError("Fixture configuration failed", err.Error())
		return
	}
	resp.DataSourceData, resp.ResourceData, resp.ActionData = client, client, client
}

func (fixtureProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{broker.NewRuntimeBrokerDataSource, broker.NewRuntimeBrokersDataSource}
}

func (fixtureProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{broker.NewProjectProviderResource}
}

func (fixtureProvider) Actions(context.Context) []func() action.Action {
	return []func() action.Action{broker.NewRuntimeBrokerUpdateAction}
}

const resourceAddress = "scion_project_provider.link"

const (
	fixtureUser         = "10000000-0000-0000-0000-000000000001"
	fixtureOtherUser    = "10000000-0000-0000-0000-000000000002"
	fixtureRotatedToken = "scion-broker-fixture-rotated-token"
	fixtureOtherToken   = "scion-broker-fixture-other-token"
	fixtureNoProfile    = "scion-broker-fixture-no-profile"
)

type linkFixture struct {
	mu         sync.Mutex
	links      map[string]string
	calls      int
	addressed  int
	writes     []string
	listStatus int
	postStatus int
	postCode   string
	deleteLost bool
}

func (f *linkFixture) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	collection := "/api/v1/projects/" + projectID + "/providers"
	f.calls++
	if r.URL.Path != "/api/v1/auth/me" {
		f.addressed++
	}
	row := func(project, path string) string {
		return fmt.Sprintf(`{"projectId":%q,"brokerId":%q,"brokerName":"builder","localPath":%q,"status":"offline","linkedBy":"user-1","linkedAt":"2026-03-01T10:11:12Z","policyEligible":true}`, project, brokerID, path)
	}
	if r.Method != http.MethodGet {
		f.writes = append(f.writes, r.Method+" "+r.URL.Path)
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/auth/me":
		user := fixtureUser
		switch r.Header.Get("Authorization") {
		case "Bearer " + fixtureToken, "Bearer " + fixtureRotatedToken:
		case "Bearer " + fixtureOtherToken:
			user = fixtureOtherUser
		case "Bearer " + fixtureNoProfile:
			w.WriteHeader(http.StatusForbidden)
			return
		default:
			t.Error("missing fixture credential")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprintf(w, `{"id":%q,"principalKind":"user","credentialKind":"uat","credentialScope":%q}`, user, "project:"+projectID)
	case r.Method == http.MethodGet && r.URL.Path == collection:
		if f.listStatus != 0 {
			w.WriteHeader(f.listStatus)
			fmt.Fprint(w, `{"error":{"code":"denied","message":"fixture-private-detail"}}`)
			return
		}
		path, ok := f.links[projectID]
		if ok {
			fmt.Fprintf(w, `{"providers":[%s]}`, row(projectID, path))
		} else {
			fmt.Fprint(w, `{"providers":[]}`)
		}
	case r.Method == http.MethodPost && r.URL.Path == collection:
		var payload map[string]string
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload["brokerId"] != brokerID ||
			len(payload) != 1 && (len(payload) != 2 || payload["localPath"] != "/work/builder") {
			t.Errorf("unexpected link request: %v, %v", payload, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if f.postStatus != 0 {
			w.Header().Set("X-Request-ID", "fixture-create")
			w.WriteHeader(f.postStatus)
			fmt.Fprintf(w, `{"error":{"code":%q,"message":"fixture-private-detail"}}`, f.postCode)
			return
		}
		f.links[projectID] = payload["localPath"]
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"provider":%s}`, row(projectID, payload["localPath"]))
	case r.Method == http.MethodDelete && r.URL.Path == collection+"/"+brokerID:
		delete(f.links, projectID)
		if f.deleteLost {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		t.Errorf("unexpected link request: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	}
}

func TestTerraformProjectProvider(t *testing.T) {
	f := &linkFixture{links: map[string]string{otherProject: "/work/other"}}
	tf := startTerraform(t, func(w http.ResponseWriter, r *http.Request) { f.serve(t, w, r) })
	linkConfig := fmt.Sprintf(`
resource "scion_project_provider" "link" {
  project_id = %q
  broker_id  = %q
}
`, projectID, brokerID)
	tf.config(linkConfig)
	tf.mustRun("apply", "-auto-approve")
	state := tf.mustRun("state", "show", resourceAddress)
	for _, value := range []string{"offline", projectID + "/" + brokerID, "user-1"} {
		if !strings.Contains(state, value) {
			t.Errorf("state does not contain %q:\n%s", value, state)
		}
	}
	tf.mustRun("plan", "-detailed-exitcode")

	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		f.mu.Lock()
		f.listStatus = status
		f.mu.Unlock()
		out := tf.mustFail("Cannot refresh project provider", "apply", "-refresh-only", "-auto-approve")
		if !strings.Contains(out, fmt.Sprintf("HTTP %d", status)) || strings.Contains(out, "fixture-private-detail") {
			t.Fatalf("unexpected refresh diagnostic:\n%s", out)
		}
		tf.mustRun("state", "show", resourceAddress)
	}
	f.mu.Lock()
	f.listStatus = 0
	f.mu.Unlock()

	tf.mustRun("state", "rm", resourceAddress)
	tf.mustFail("Project provider link already exists", "apply", "-auto-approve")
	tf.mustFail("Invalid project provider import ID", "import", resourceAddress, brokerID)
	tf.mustRun("import", resourceAddress, projectID+"/"+brokerID)
	tf.mustRun("plan", "-detailed-exitcode")

	tf.config(strings.Replace(linkConfig, "  broker_id", "  local_path = \"/work/builder\"\n  broker_id", 1))
	tf.mustRun("plan", "-out=replace.tfplan")
	if plan := tf.mustRun("show", "-json", "replace.tfplan"); !strings.Contains(plan, `"actions":["delete","create"]`) {
		t.Fatalf("local path change did not plan replacement:\n%s", plan)
	}
	tf.mustRun("apply", "replace.tfplan")
	tf.mustRun("plan", "-detailed-exitcode")

	f.mu.Lock()
	f.deleteLost = true
	f.mu.Unlock()
	tf.mustRun("destroy", "-auto-approve")
	if stateList := tf.mustRun("state", "list"); strings.Contains(stateList, resourceAddress) {
		t.Fatalf("confirmed unlink remained in state: %s", stateList)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	collection := "/api/v1/projects/" + projectID + "/providers"
	wantWrites := []string{"POST " + collection, "DELETE " + collection + "/" + brokerID,
		"POST " + collection, "DELETE " + collection + "/" + brokerID}
	if !reflect.DeepEqual(f.writes, wantWrites) || !reflect.DeepEqual(f.links, map[string]string{otherProject: "/work/other"}) {
		t.Fatalf("wrong mutation sequence or scope: writes %v; links %v", f.writes, f.links)
	}
}

func TestTerraformLinkDenialsDoNotRetry(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		code   string
		want   string
	}{
		{"consent unclear", http.StatusForbidden, "forbidden", "broker-side consent"},
		{"policy refusal", http.StatusForbidden, "broker_policy_admin_managed_only", "admin-managed broker policy"},
		{"ambiguous creation", http.StatusBadGateway, "upstream", "Verify its state"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := &linkFixture{links: map[string]string{}, postStatus: test.status, postCode: test.code}
			tf := startTerraform(t, func(w http.ResponseWriter, r *http.Request) { f.serve(t, w, r) })
			tf.config(fmt.Sprintf("resource \"scion_project_provider\" \"link\" {\nproject_id = %q\nbroker_id = %q\n}", projectID, brokerID))
			out := tf.mustFail(test.want, "apply", "-auto-approve")
			if strings.Contains(out, "fixture-private-detail") || !strings.Contains(out, "fixture-create") {
				t.Fatalf("unexpected creation diagnostic:\n%s", out)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.writes) != 1 {
				t.Fatalf("expected one POST without replay, got %v", f.writes)
			}
		})
	}
}

func TestTerraformRuntimeBrokerMetadata(t *testing.T) {
	var mu sync.Mutex
	name, userLabels, patchCount := "old-name", `,"pool":"old"`, 0
	tf := startTerraform(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		const collection = "/api/v1/runtime-brokers"
		row := func() string {
			return fmt.Sprintf(`{"id":%q,"name":%q,"status":"offline","labels":{"scion.io/broker-role":"runtime"%s},"policyEligible":true,"secret":"omit-me"}`, brokerID, name, userLabels)
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == collection:
			fmt.Fprintf(w, `{"brokers":[%s]}`, row())
		case r.Method == http.MethodPatch && r.URL.Path == collection+"/"+brokerID:
			var body map[string]any
			want := map[string]any{"name": "new-name", "labels": map[string]any{}}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !reflect.DeepEqual(body, want) {
				t.Errorf("unexpected PATCH body: %v, %v", body, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			name, userLabels = "new-name", ""
			patchCount++
			fmt.Fprint(w, row())
		default:
			t.Errorf("unexpected runtime broker request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	readConfig := fmt.Sprintf(`
data "scion_runtime_brokers" "all" {}
data "scion_runtime_broker" "one" { broker_id = %q }
output "names" { value = [for broker in data.scion_runtime_brokers.all.brokers : broker.name] }
output "status" { value = data.scion_runtime_broker.one.status }
`, brokerID)
	tf.config(readConfig)
	tf.mustRun("apply", "-auto-approve")
	if state := tf.mustRun("show"); !strings.Contains(state, "offline") || strings.Contains(state, "omit-me") {
		t.Fatalf("unexpected runtime metadata state:\n%s", state)
	}
	var installed struct {
		Terraform string `json:"terraform_version"`
	}
	if err := json.Unmarshal([]byte(tf.mustRun("version", "-json")), &installed); err != nil {
		t.Fatal(err)
	}
	var major, minor int
	if _, err := fmt.Sscanf(installed.Terraform, "%d.%d", &major, &minor); err != nil {
		t.Fatal(err)
	}
	if major < 1 || major == 1 && minor < 14 {
		t.Log("runtime lookup verified; Terraform 1.14 or later is required for action invocation")
		return
	}
	tf.config(readConfig + fmt.Sprintf(`
action "scion_runtime_broker_update" "metadata" {
  config {
    broker_id = %q
    labels = {}
    name = "new-name"
  }
}
`, brokerID))
	tf.mustRun("plan", "-detailed-exitcode")
	tf.mustRun("plan", "-invoke=action.scion_runtime_broker_update.metadata")
	mu.Lock()
	writesBeforeInvoke := patchCount
	mu.Unlock()
	if writesBeforeInvoke != 0 {
		t.Fatalf("read or plan sent %d PATCH requests", writesBeforeInvoke)
	}
	tf.mustRun("apply", "-auto-approve", "-invoke=action.scion_runtime_broker_update.metadata")
	tf.mustRun("apply", "-refresh-only", "-auto-approve")
	if state := tf.mustRun("show"); !strings.Contains(state, "new-name") || !strings.Contains(state, "scion.io/broker-role") ||
		strings.Contains(state, `"pool"`) {
		t.Fatalf("unexpected runtime metadata after invoke:\n%s", state)
	}
	mu.Lock()
	defer mu.Unlock()
	if patchCount != 1 {
		t.Fatalf("expected exactly one explicit PATCH, got %d", patchCount)
	}
}

type terraformFixture struct {
	t   *testing.T
	bin string
	dir string
	env []string
}

func startTerraform(t *testing.T, handler http.HandlerFunc) terraformFixture {
	t.Helper()
	return newTerraformFixture(t).withHub(startFixture(t, handler), fixtureToken)
}

func newTerraformFixture(t *testing.T) terraformFixture {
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
	return terraformFixture{t: t, bin: bin, dir: dir, env: append(os.Environ(),
		"TF_CLI_CONFIG_FILE="+rc, "TF_DATA_DIR="+filepath.Join(dir, ".terraform"), "TF_IN_AUTOMATION=1",
		"SCION_B01_TEST_PROVIDER=1")}
}

func (f terraformFixture) withHub(server *httptest.Server, token string) terraformFixture {
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	f.env = append(append([]string(nil), f.env...), "SCION_B01_FIXTURE_ENDPOINT="+server.URL, "SCION_B01_FIXTURE_CERT="+string(cert),
		"SCION_B01_FIXTURE_TOKEN="+token)
	return f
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

func (f terraformFixture) run(args ...string) (string, error) {
	// The state subcommands do not all accept the shared -no-color flag.
	if args[0] != "version" && args[0] != "state" {
		args = append([]string{args[0], "-no-color"}, args[1:]...)
	}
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

func (f terraformFixture) mustFail(want string, args ...string) string {
	f.t.Helper()
	out, err := f.run(args...)
	if err == nil || !strings.Contains(strings.Join(strings.Fields(out), " "), want) {
		f.t.Fatalf("terraform %v: want %q; got %v\n%s", args, want, err, out)
	}
	return out
}

func writeFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}
