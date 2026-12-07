package trigger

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
	"sync"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/preset"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/webhook"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

func TestMain(m *testing.M) {
	if os.Getenv("SCION_T04_TEST_PROVIDER") == "1" {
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
	if !roots.AppendCertsFromPEM([]byte(os.Getenv("SCION_T04_FIXTURE_CERT"))) {
		resp.Diagnostics.AddError("Fixture configuration failed", "Invalid fixture certificate.")
		return
	}
	client, err := hub.NewWithRootCAs(os.Getenv("SCION_T04_FIXTURE_ENDPOINT"), "fixture-token", roots)
	if err != nil {
		resp.Diagnostics.AddError("Fixture configuration failed", err.Error())
		return
	}
	resp.ResourceData = client
	resp.DataSourceData = client
}

func (fixtureProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{preset.NewDataSource}
}

func (fixtureProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{NewResource, webhook.NewResource}
}

type fixtureHub struct {
	mu               sync.Mutex
	row              map[string]any
	golden           []byte
	writes           []string
	bodies           []map[string]any
	postCode         int
	breakAfterUpdate bool
}

const (
	projectID = fixtureProject
	triggerID = fixtureTrigger
)

func (fixture *fixtureHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	base := "/api/v1/projects/" + projectID
	collection := base + "/triggers"
	item := collection + "/" + triggerID
	reply := func(code int, value any) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(value)
	}
	itemNotFound := func() {
		reply(http.StatusNotFound, map[string]any{"error": map[string]string{"code": "not_found", "message": "Trigger not found"}})
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/trigger-presets/compile":
		_, _ = w.Write(fixture.golden)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/auth/me":
		reply(http.StatusOK, map[string]string{"id": "fd7b2c2d-2cab-45f2-9218-059d8cd35b0a",
			"principalKind": "user", "credentialKind": "uat", "credentialScope": "project:" + projectID})
	case r.Method == http.MethodGet && r.URL.Path == base:
		reply(http.StatusOK, map[string]string{"id": projectID})
	case r.Method == http.MethodGet && r.URL.Path == item:
		if fixture.row == nil {
			itemNotFound()
			return
		}
		w.Header().Set("ETag", fmt.Sprintf(`"%v"`, fixture.row["authorizationRevision"]))
		reply(http.StatusOK, fixture.row)
	case r.Method == http.MethodGet && r.URL.Path == collection && r.URL.Query().Get("name") == "pr-review":
		reply(http.StatusOK, map[string]any{"triggers": []any{fixture.row}, "totalCount": 1})
	case (r.Method == http.MethodPost && r.URL.Path == collection) || (r.Method == http.MethodPatch && r.URL.Path == item):
		var submitted map[string]any
		if err := json.NewDecoder(r.Body).Decode(&submitted); err != nil {
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		fixture.writes = append(fixture.writes, r.Method)
		fixture.bodies = append(fixture.bodies, submitted)
		code := http.StatusOK
		if r.Method == http.MethodPost {
			code = http.StatusCreated
			if fixture.postCode == http.StatusAccepted {
				reply(fixture.postCode, map[string]string{"proposalId": triggerID})
				return
			}
			fixture.row = copyMap(submitted)
			fixture.row["id"], fixture.row["projectId"], fixture.row["status"] = triggerID, projectID, "active"
			fixture.row["authorizationRevision"] = float64(0)
			action := fixture.row["actions"].([]any)[0].(map[string]any)
			action["agentRole"], action["agentRoleSource"], action["effectiveAgentRole"] = "baseline", "installation_default", "readonly"
			if fixture.postCode == http.StatusServiceUnavailable {
				reply(fixture.postCode, map[string]any{"error": map[string]string{"code": "internal", "message": "lost fixture reply"}})
				return
			}
		} else {
			if submitted["expectedRevision"] != fixture.row["authorizationRevision"] {
				reply(http.StatusConflict, map[string]any{"error": map[string]string{"code": "revision_conflict"}})
				return
			}
			for key, value := range submitted {
				switch key {
				case "expectedRevision":
				case "actions":
					// The pinned handler treats an echoed stored default at the
					// same index as preserving provenance when its token is unchanged.
					before := fixture.row["actions"].([]any)[0].(map[string]any)
					next := copyMap(value.([]any)[0].(map[string]any))
					if next["agentRole"] == before["agentRole"] && next["githubToken"] == before["githubToken"] {
						next["agentRoleSource"], next["effectiveAgentRole"] = before["agentRoleSource"], before["effectiveAgentRole"]
					}
					fixture.row[key] = []any{next}
					fixture.row["authorizationRevision"] = float64(1)
				case "match":
					current := fixture.row["match"].(map[string]any)
					change := value.(map[string]any)
					if _, hasForm := change["form"]; !hasForm {
						delete(current, "form")
					}
					for field, contents := range change {
						current[field] = contents
					}
					fixture.row["authorizationRevision"] = float64(1)
				default:
					fixture.row[key] = value
				}
			}
		}
		w.Header().Set("ETag", fmt.Sprintf(`"%v"`, fixture.row["authorizationRevision"]))
		reply(code, fixture.row)
		if r.Method == http.MethodPatch && fixture.breakAfterUpdate {
			fixture.row["match"].(map[string]any)["rulesBroken"] = true
		}
	case r.Method == http.MethodDelete && r.URL.Path == item:
		fixture.writes = append(fixture.writes, r.Method)
		fixture.row = nil
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "unexpected fixture request", http.StatusBadRequest)
	}
}

func copyMap(original map[string]any) map[string]any {
	raw, _ := json.Marshal(original)
	var clone map[string]any
	_ = json.Unmarshal(raw, &clone)
	return clone
}

func TestTerraformTriggerCRUD(t *testing.T) {
	fixture := &fixtureHub{golden: readTestFile(t, "../preset/testdata/label_added__on_pr.json")}
	command, writeConfig := startTerraformFixture(t, fixture)
	config := string(readTestFile(t, "testdata/resource.tf"))
	config = strings.Replace(config, `  subject = { mode = "new" }`+"\n", "", 1)
	config = strings.Replace(config, `    github_token = "installation"`+"\n", "", 1)
	writeConfig(config)
	command.ok("validate")
	command.ok("apply", "-auto-approve")
	command.ok("plan", "-detailed-exitcode")

	fixture.mu.Lock()
	fixture.row["status"], fixture.row["statusReason"] = "paused", "source_deleted"
	fixture.mu.Unlock()
	command.ok("apply", "-refresh-only", "-auto-approve")
	got := command.ok("show", "-json")
	for _, field := range []string{`"status":"paused"`, `"status_reason":"source_deleted"`, `"agent_role":null`, `"effective_agent_role":"readonly"`} {
		if !strings.Contains(got, field) {
			t.Errorf("Missing %s in refreshed values", field)
		}
	}

	metadata := strings.Replace(config, `name       = "pr-review"`, "name = \"pr-review\"\n  description = \"Only metadata\"", 1)
	writeConfig(metadata)
	command.ok("apply", "-auto-approve")

	fixture.mu.Lock()
	fixture.row["actions"].([]any)[0].(map[string]any)["task"] = "External task edit."
	fixture.row["authorizationRevision"] = float64(1)
	fixture.mu.Unlock()
	out, err := command.run("plan", "-detailed-exitcode", "-out=drift")
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 || !strings.Contains(out, "External task edit.") {
		t.Fatalf("Expected external action drift, got %v\n%s", err, out)
	}
	command.ok("apply", "drift")
	command.ok("state", "rm", "scion_trigger.review")
	command.ok("import", "scion_trigger.review", projectID+"/"+triggerID)
	command.ok("plan", "-detailed-exitcode")
	command.ok("destroy", "-auto-approve")
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fmt.Sprint(fixture.writes) != "[POST PATCH PATCH DELETE]" {
		t.Fatalf("Trigger mutations = %v, want POST PATCH PATCH DELETE", fixture.writes)
	}
	post := fixture.bodies[0]
	if post["status"] != nil || post["expectedRevision"] != nil ||
		post["source"].(map[string]any)["id"] != "" || post["match"].(map[string]any)["form"] != nil {
		t.Fatalf("Unexpected create fields: %v", post)
	}
	match := post["match"].(map[string]any)
	rules := match["rules"].([]any)
	if len(rules) != 2 || !strings.Contains(fmt.Sprint(rules[0]), "event.attributes.label") ||
		!strings.Contains(fmt.Sprint(rules[1]), "event.attributes.sender_id") {
		t.Fatalf("Unexpected rule order: %v", rules)
	}
	patch := fixture.bodies[1]
	if len(patch) != 2 || patch["description"] != "Only metadata" || patch["expectedRevision"] != float64(0) {
		t.Fatalf("Unexpected metadata patch: %v", patch)
	}
	correction := fixture.bodies[2]
	if len(correction) != 2 || correction["expectedRevision"] != float64(1) ||
		correction["actions"].([]any)[0].(map[string]any)["agentRole"] != "baseline" {
		t.Fatalf("Action correction did not echo the stored default role: %v", correction)
	}
}

func TestTerraformTriggerImportedForm(t *testing.T) {
	var row map[string]any
	if err := json.Unmarshal(readTestFile(t, "testdata/read.json"), &row); err != nil {
		t.Fatal(err)
	}
	fixture := &fixtureHub{row: row, golden: readTestFile(t, "../preset/testdata/label_added__on_pr.json")}
	command, writeConfig := startTerraformFixture(t, fixture)
	config := string(readTestFile(t, "testdata/resource.tf"))
	start := strings.Index(config, "    rules = concat")
	end := start + strings.Index(config[start:], "\n  }")
	original := config[:start] + "    rules = data.scion_trigger_preset.pr_label.rules" + config[end:]
	original = strings.Replace(original, "  source", "  description = \"Review requests\"\n  max_concurrent_dispatches = 2\n  source", 1)
	writeConfig(original)
	command.ok("import", "scion_trigger.review", projectID+"/"+triggerID)
	command.ok("plan", "-detailed-exitcode")
	withForm := strings.Replace(original, "    rules = data.scion_trigger_preset.pr_label.rules",
		"    rules = data.scion_trigger_preset.pr_label.rules\n    form = data.scion_trigger_preset.pr_label.form", 1)
	writeConfig(withForm)
	command.ok("plan", "-detailed-exitcode")

	writeConfig(strings.Replace(config, "  source", "  description = \"Review requests\"\n  max_concurrent_dispatches = 2\n  source", 1))
	command.ok("plan", "-out=plan")
	var plan struct {
		Changes []struct {
			Change struct {
				Before map[string]any `json:"before"`
				After  map[string]any `json:"after"`
			} `json:"change"`
		} `json:"resource_changes"`
	}
	if err := json.Unmarshal([]byte(command.ok("show", "-json", "plan")), &plan); err != nil ||
		len(plan.Changes) != 1 {
		t.Fatalf("Cannot read criteria plan: %v, %+v", err, plan)
	}
	delta := plan.Changes[0].Change
	if delta.Before["match"].(map[string]any)["form"] == nil || delta.After["match"].(map[string]any)["form"] != nil {
		t.Fatal("Plan did not remove the undeclared form after criteria changed")
	}
	command.ok("apply", "plan")
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fmt.Sprint(fixture.writes) != "[PATCH]" {
		t.Fatalf("Trigger mutations = %v, want PATCH", fixture.writes)
	}
	patch := fixture.bodies[0]
	if len(patch) != 2 || patch["expectedRevision"] != float64(3) || patch["match"].(map[string]any)["form"] != nil {
		t.Fatalf("Unexpected criteria patch: %v", patch)
	}
}

func TestTerraformTriggerUnconfirmedCreate(t *testing.T) {
	for _, tc := range []struct {
		code int
		want string
	}{
		{http.StatusAccepted, "trigger proposal (HTTP 202)"},
		{http.StatusServiceUnavailable, "definition matches; ownership unconfirmed"},
	} {
		t.Run(http.StatusText(tc.code), func(t *testing.T) {
			fixture := &fixtureHub{
				golden: readTestFile(t, "../preset/testdata/label_added__on_pr.json"), postCode: tc.code,
			}
			command, writeConfig := startTerraformFixture(t, fixture)
			writeConfig(string(readTestFile(t, "testdata/resource.tf")))
			out, err := command.run("apply", "-auto-approve")
			if err == nil || !strings.Contains(out, tc.want) {
				t.Fatalf("Expected %q, got %v\n%s", tc.want, err, out)
			}
			state, _ := command.run("state", "list")
			if strings.Contains(state, "scion_trigger.review") {
				t.Fatalf("An unconfirmed trigger was adopted: %s", state)
			}
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if fmt.Sprint(fixture.writes) != "[POST]" {
				t.Fatalf("Trigger mutations = %v, want one POST", fixture.writes)
			}
		})
	}
}

func TestTerraformTriggerUnreadableUpdateKeepsPriorState(t *testing.T) {
	fixture := &fixtureHub{
		golden: readTestFile(t, "../preset/testdata/label_added__on_pr.json"), breakAfterUpdate: true,
	}
	command, writeConfig := startTerraformFixture(t, fixture)
	config := string(readTestFile(t, "testdata/resource.tf"))
	writeConfig(config)
	command.ok("apply", "-auto-approve")
	writeConfig(strings.Replace(config, `name       = "pr-review"`, "name = \"pr-review\"\n  description = \"Unconfirmed metadata\"", 1))
	out, err := command.run("apply", "-auto-approve")
	if err == nil || !strings.Contains(out, "Updated trigger cannot be read") {
		t.Fatalf("Expected an unreadable update, got %v\n%s", err, out)
	}
	state := command.ok("show", "-json")
	if !strings.Contains(state, `"id":"`+triggerID+`"`) || strings.Contains(state, "Unconfirmed metadata") {
		t.Fatal("Terraform did not retain the last confirmed state")
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fmt.Sprint(fixture.writes) != "[POST PATCH]" {
		t.Fatalf("Trigger mutations = %v, want POST and PATCH", fixture.writes)
	}
}

func TestTriggerAbsenceRequiresBoundNamespaceAndUser(t *testing.T) {
	server := httptest.NewTLSServer(&fixtureHub{})
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL, "fixture-token", roots)
	if err != nil {
		t.Fatal(err)
	}
	api := triggerAPI{client: client, namespace: namespaceFingerprint(server.URL + "/api/v1")}
	ctx := t.Context()
	scope, err := api.bindScope(ctx, projectID, objectScope{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.item(ctx, projectID, triggerID); !triggerNotFound(err) {
		t.Fatalf("Expected the pinned item 404, got %v", err)
	}
	if err := api.confirmAbsence(ctx, projectID, scope); err != nil {
		t.Fatalf("Expected confirmed absence, got %v", err)
	}
	for _, invalid := range []objectScope{
		{},
		{Namespace: scope.Namespace},
		{Namespace: scope.Namespace, User: fingerprint("different-user")},
		{Namespace: fingerprint("different-namespace"), User: scope.User},
	} {
		if err := api.confirmAbsence(ctx, projectID, invalid); err == nil {
			t.Fatal("Accepted item absence without a verified namespace and the same user")
		}
	}
}

type terraformFixture struct {
	t      *testing.T
	server *httptest.Server
	run    func(...string) (string, error)
}

func (fixture terraformFixture) ok(args ...string) string {
	fixture.t.Helper()
	out, err := fixture.run(args...)
	if err != nil {
		fixture.t.Fatalf("Terraform %v: %v\n%s", args, err, out)
	}
	return out
}

func startTerraformFixture(t *testing.T, handler http.Handler) (terraformFixture, func(string)) {
	t.Helper()
	tf, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("Terraform CLI is not installed")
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
	configPath := filepath.Join(dir, "terraform.rc")
	writeTestFile(t, configPath, fmt.Sprintf("provider_installation {\n dev_overrides { \"local/scion\" = %q }\n}", binDir))
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	return terraformFixture{t: t, server: server, run: func(args ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), tf, append(args, "-no-color")...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"TF_CLI_CONFIG_FILE="+configPath, "TF_DATA_DIR="+filepath.Join(dir, ".terraform"),
			"TF_IN_AUTOMATION=1", "SCION_T04_TEST_PROVIDER=1",
			"SCION_T04_FIXTURE_ENDPOINT="+server.URL+"/api/v1", "SCION_T04_FIXTURE_CERT="+string(pemBytes))
		out, err := cmd.CombinedOutput()
		return string(out), err
	}}, func(config string) { writeTestFile(t, filepath.Join(dir, "main.tf"), config) }
}

func readTestFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func writeTestFile(t *testing.T, path, value string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
}
