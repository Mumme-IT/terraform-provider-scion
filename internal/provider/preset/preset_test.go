package preset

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
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
)

// TestMain lets Terraform launch the test binary as a protocol 6 provider.
func TestMain(m *testing.M) {
	if os.Getenv("SCION_T03_TEST_PROVIDER") == "1" {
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

const fixtureToken = "scion-preset-fixture-token"

type testProvider struct{}

func (testProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
}

func (testProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}

func (testProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(os.Getenv("SCION_T03_FIXTURE_CERT"))) {
		resp.Diagnostics.AddError("Fixture configuration failed", "The fixture certificate is missing or invalid.")
		return
	}
	client, err := hub.NewWithRootCAs(os.Getenv("SCION_T03_FIXTURE_ENDPOINT"), fixtureToken, roots)
	if err != nil {
		resp.Diagnostics.AddError("Fixture configuration failed", err.Error())
		return
	}
	resp.DataSourceData = client
}

func (testProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{NewDataSource}
}

func (testProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{func() resource.Resource { return testTrigger{} }}
}

// testTrigger only stores planned values locally. It never writes to the Hub.
type testTrigger struct{}

func (testTrigger) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_trigger"
}

func (testTrigger) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{Attributes: map[string]schema.Attribute{
		"match":   MatchAttribute(),
		"subject": SubjectAttribute(),
		"actions": DispatchActionsAttribute(),
	}}
}

func (testTrigger) Create(_ context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	resp.State.Raw = req.Plan.Raw
}

func (testTrigger) Read(context.Context, resource.ReadRequest, *resource.ReadResponse) {}

func (testTrigger) Update(_ context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.State.Raw = req.Plan.Raw
}

func (testTrigger) Delete(context.Context, resource.DeleteRequest, *resource.DeleteResponse) {}

func TestTerraformPlan(t *testing.T) {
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
	write(t, filepath.Join(dir, "terraform.rc"), fmt.Sprintf(`provider_installation {
  dev_overrides { "local/scion" = %q }
}`, binDir))

	configPath := filepath.Join(dir, "main.tf")
	responsePath := filepath.Join(dir, "response.json")
	config := read(t, "testdata/dispatch.tf")
	// Match, subject and form are from the Scion v0.4.0-preview.6 golden
	// (8333e761), with representative values for the ignored suggestions.
	golden := read(t, "testdata/label_added__on_pr.json")
	write(t, configPath, config)
	write(t, responsePath, golden)
	var status atomic.Int32
	status.Store(http.StatusOK)
	server := startCompileFixture(t, responsePath, &status)
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})

	run := func(args ...string) (string, error) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), tf, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"TF_CLI_CONFIG_FILE="+filepath.Join(dir, "terraform.rc"),
			"TF_DATA_DIR="+filepath.Join(dir, ".terraform"),
			"TF_IN_AUTOMATION=1", "SCION_T03_TEST_PROVIDER=1",
			"SCION_T03_FIXTURE_ENDPOINT="+server.URL+"/api/v1",
			"SCION_T03_FIXTURE_CERT="+string(certificate),
		)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	mustRun := func(args ...string) string {
		t.Helper()
		out, err := run(args...)
		if err != nil {
			t.Fatalf("terraform %v: %v\n%s", args, err, out)
		}
		return out
	}

	providerSchema := mustRun("providers", "schema", "-json")
	for _, attribute := range []string{"suggested_action", "suggested_actions", "branch", "ack_comment"} {
		if strings.Contains(providerSchema, fmt.Sprintf("%q:", attribute)) {
			t.Fatalf("unexpected attribute in provider schema: %s", attribute)
		}
	}
	mustRun("validate", "-no-color")
	mustRun("plan", "-no-color", "-out=plan")
	plan := mustRun("show", "-json", "plan")
	const labelRule = "event.attributes.label == 'agent:review' && event.attributes.is_pull_request == 'true' && event.attributes.is_fork == 'false' && event.attributes.sender_type != 'Bot'"
	const senderRule = "('sender_id' in event.attributes) && event.attributes.sender_id == '12345'"
	assertPlan(t, plan, labelRule, senderRule, "create")
	t.Run("planned CEL rules", func(t *testing.T) { assertCELMatches(t, labelRule, senderRule) })
	mustRun("apply", "-no-color", "plan")
	mustRun("plan", "-no-color", "-detailed-exitcode")

	changedRule := "(" + labelRule + ")"
	write(t, responsePath, strings.Replace(golden, labelRule, changedRule, 1))
	mustRun("plan", "-no-color", "-out=plan")
	assertPlan(t, mustRun("show", "-json", "plan"), changedRule, senderRule, "update")

	t.Run("invalid compiler form", func(t *testing.T) {
		write(t, responsePath, strings.Replace(golden, `"version": 1`, `"version": 2`, 1))
		t.Cleanup(func() { write(t, responsePath, golden) })
		out, err := run("plan", "-no-color")
		if err == nil || !strings.Contains(out, "Invalid compiled preset form") {
			t.Fatalf("expected form diagnostic, got %v\n%s", err, out)
		}
	})
	t.Run("invalid compile input", func(t *testing.T) {
		start := strings.Index(config, "fields = {")
		end := strings.Index(config[start:], "\n  }") + start + len("\n  }")
		write(t, configPath, config[:start]+`fields = ["agent:review"]`+config[end:])
		t.Cleanup(func() { write(t, configPath, config) })
		out, err := run("plan", "-no-color")
		if err == nil || !strings.Contains(out, "Invalid preset fields") {
			t.Fatalf("expected fields diagnostic, got %v\n%s", err, out)
		}
	})
	t.Run("unmodified preset form", func(t *testing.T) {
		start := strings.Index(config, "    rules = concat(")
		end := strings.Index(config[start:], "\n  }") + start
		pureConfig := config[:start] + `    rules = data.scion_trigger_preset.pr_label.rules
    form  = data.scion_trigger_preset.pr_label.form` + config[end:]
		write(t, configPath, pureConfig)
		t.Cleanup(func() { write(t, configPath, config) })
		mustRun("plan", "-no-color", "-out=plan")
		assertPlan(t, mustRun("show", "-json", "plan"), labelRule, "", "update")

		invalidForm := `merge(data.scion_trigger_preset.pr_label.form, { version = 2 })`
		write(t, configPath, strings.Replace(pureConfig, "form  = data.scion_trigger_preset.pr_label.form", "form  = "+invalidForm, 1))
		out, err := run("plan", "-no-color")
		if err == nil || !strings.Contains(out, "Invalid preset form version") {
			t.Fatalf("expected form version diagnostic, got %v\n%s", err, out)
		}
	})
	t.Run("nonliteral template", func(t *testing.T) {
		out, err := run("plan", "-no-color", `-var=template=${event.attributes.head_ref}`)
		if err == nil || !strings.Contains(out, "Invalid dispatch template") {
			t.Fatalf("expected template diagnostic, got %v\n%s", err, out)
		}

		write(t, configPath, strings.Replace(config, "var.template", "data.scion_trigger_preset.pr_label.form.fields.label", 1))
		write(t, responsePath, strings.Replace(golden, `"label": "agent:review"`, `"label": "${event.attributes.head_ref}"`, 1))
		t.Cleanup(func() {
			write(t, configPath, config)
			write(t, responsePath, golden)
		})
		out, err = run("plan", "-no-color")
		if err == nil || !strings.Contains(out, "Invalid dispatch template") {
			t.Fatalf("expected template diagnostic after resolving the data source, got %v\n%s", err, out)
		}
	})
	t.Run("unexpected success status", func(t *testing.T) {
		status.Store(http.StatusAccepted)
		t.Cleanup(func() { status.Store(http.StatusOK) })
		out, err := run("plan", "-no-color")
		if err == nil || !strings.Contains(out, "returned HTTP 202; expected HTTP 200") ||
			!strings.Contains(out, "fixture-compile") {
			t.Fatalf("expected status diagnostic with request ID, got %v\n%s", err, out)
		}
	})
	t.Run("compiler error", func(t *testing.T) {
		status.Store(http.StatusBadRequest)
		write(t, responsePath, `{"error":{"code":"validation_error","message":"fixture-unredacted-error-detail"}}`)
		t.Cleanup(func() {
			status.Store(http.StatusOK)
			write(t, responsePath, golden)
		})
		out, err := run("plan", "-no-color")
		if err == nil || !strings.Contains(out, "HTTP 400 (validation_error)") ||
			!strings.Contains(out, "fixture-compile") || strings.Contains(out, "fixture-unredacted-error-detail") {
			t.Fatalf("expected redacted compiler diagnostic with status and request ID, got %v\n%s", err, out)
		}
	})
}

func startCompileFixture(t *testing.T, responsePath string, status *atomic.Int32) *httptest.Server {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.RequestURI() != "/api/v1/trigger-presets/compile" ||
			r.Header.Get("Authorization") != "Bearer "+fixtureToken || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected compile request: %s %s", r.Method, r.URL.RequestURI())
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var request struct {
			Preset string         `json:"preset"`
			Fields map[string]any `json:"fields"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("invalid compile request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		expectedFields := map[string]any{
			"on": "pull_request", "label": "agent:review", "include_forks": false,
			"allow_bots": false, "subject_mode": "new",
		}
		if request.Preset != "github.label_added" || !reflect.DeepEqual(request.Fields, expectedFields) {
			t.Errorf("unexpected compile request: %+v", request)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		payload, err := os.ReadFile(responsePath)
		if err != nil {
			t.Errorf("cannot read fixture response: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-ID", "fixture-compile")
		w.WriteHeader(int(status.Load()))
		_, _ = w.Write(payload)
	}))
	t.Cleanup(server.Close)
	return server
}

func assertPlan(t *testing.T, raw, labelRule, senderRule, action string) {
	t.Helper()
	type rule struct {
		Dialect string `json:"dialect"`
		Expr    string `json:"expr"`
	}
	type plannedForm struct {
		Preset  string         `json:"preset"`
		Version int            `json:"version"`
		Fields  map[string]any `json:"fields"`
	}
	var plan struct {
		ResourceChanges []struct {
			Address string `json:"address"`
			Change  struct {
				Actions []string `json:"actions"`
				After   struct {
					Match struct {
						Types []string     `json:"types"`
						Rules []rule       `json:"rules"`
						Form  *plannedForm `json:"form"`
					} `json:"match"`
					Subject struct {
						Mode string `json:"mode"`
					} `json:"subject"`
					Actions []map[string]any `json:"actions"`
				} `json:"after"`
			} `json:"change"`
		} `json:"resource_changes"`
		OutputChanges map[string]struct {
			After plannedForm `json:"after"`
		} `json:"output_changes"`
	}
	if err := json.Unmarshal([]byte(raw), &plan); err != nil {
		t.Fatal(err)
	}
	form := plan.OutputChanges["compiled_form"].After
	if form.Preset != "github.label_added" || form.Version != 1 ||
		form.Fields["include_forks"] != false || form.Fields["allow_bots"] != false ||
		form.Fields["label"] != "agent:review" {
		t.Fatalf("unexpected compiled form: %+v", form)
	}
	expectedRules := []rule{{"cel", labelRule}}
	var expectedForm *plannedForm
	if senderRule == "" {
		expectedForm = &form
	} else {
		expectedRules = append(expectedRules, rule{"cel", senderRule})
	}
	for _, resource := range plan.ResourceChanges {
		if resource.Address != "scion_trigger.review" {
			continue
		}
		change := resource.Change
		if !reflect.DeepEqual(change.Actions, []string{action}) {
			t.Fatalf("expected %s, got %v", action, change.Actions)
		}
		after := change.After
		if !reflect.DeepEqual(after.Match.Types, []string{"github.pull_request.labeled"}) ||
			!reflect.DeepEqual(after.Match.Rules, expectedRules) ||
			!reflect.DeepEqual(after.Match.Form, expectedForm) {
			t.Fatalf("unexpected trigger match: %+v", after.Match)
		}
		expectedActions := []map[string]any{{
			"type": "dispatch_agent", "template": "pr-review", "github_token": "installation", "agent_role": nil,
			"task": "Prüfe den Pull Request. Lies Repository und PR-Nummer aus der Datei unter SCION_TRIGGER_EVENT_FILE.",
		}}
		if after.Subject.Mode != "new" || !reflect.DeepEqual(after.Actions, expectedActions) {
			t.Fatalf("unexpected subject or actions: %+v, %+v", after.Subject, after.Actions)
		}
		return
	}
	t.Fatal("no change for scion_trigger.review")
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}
