package agent

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

const providerAddress = "registry.terraform.io/mumme-it/scion"

// The same test binary serves only B02 to Terraform over the real protocol.
func TestMain(m *testing.M) {
	if os.Getenv("SCION_B02_FIXTURE_PROVIDER") != "1" {
		os.Exit(m.Run())
	}
	if err := providerserver.Serve(context.Background(), func() provider.Provider { return fixtureProvider{} },
		providerserver.ServeOpts{Address: providerAddress, ProtocolVersion: 6}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type fixtureProvider struct{}

func (fixtureProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
}

func (fixtureProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{}
}

func (fixtureProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	client, err := hub.New(os.Getenv("SCION_B02_FIXTURE_ENDPOINT"), "fixture-token")
	if err != nil {
		resp.Diagnostics.AddError("Fixture client", err.Error())
		return
	}
	resp.DataSourceData = client
	resp.ActionData = client
}

func (fixtureProvider) Resources(context.Context) []func() resource.Resource {
	return nil
}

func (fixtureProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{NewDataSource, NewListDataSource}
}

func (fixtureProvider) Actions(context.Context) []func() action.Action {
	return []func() action.Action{NewStart, NewStop, NewRestart}
}

type terraformFixture struct {
	t        *testing.T
	exe, dir string
	env      []string
}

func terraformCLI(t *testing.T, f *fixtureHub) terraformFixture {
	t.Helper()
	exe, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("Terraform CLI not on PATH")
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	configPath, certPath := filepath.Join(dir, "terraform.rc"), filepath.Join(dir, "root.pem")
	writeFile(t, filepath.Join(dir, "terraform-provider-scion_v0.1.0"), "#!/bin/sh\nexec \"$SCION_B02_FIXTURE_BINARY\" \"$@\"\n", 0700)
	writeFile(t, configPath, fmt.Sprintf("provider_installation {\n dev_overrides { %q = %q }\n direct {}\n}\n", providerAddress, dir), 0600)
	writeFile(t, certPath, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.server.Certificate().Raw})), 0600)
	return terraformFixture{t: t, exe: exe, dir: dir, env: append(os.Environ(),
		"TF_CLI_CONFIG_FILE="+configPath, "CHECKPOINT_DISABLE=1", "SSL_CERT_FILE="+certPath,
		"SCION_B02_FIXTURE_PROVIDER=1", "SCION_B02_FIXTURE_ENDPOINT="+f.server.URL, "SCION_B02_FIXTURE_BINARY="+binary)}
}

func writeFile(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func (tf terraformFixture) config(body string) {
	tf.t.Helper()
	writeFile(tf.t, filepath.Join(tf.dir, "main.tf"), `terraform {
  required_providers {
    scion = { source = "mumme-it/scion" }
  }
}
`+body, 0600)
}

func (tf terraformFixture) run(wantCode int, args ...string) string {
	tf.t.Helper()
	cmd := exec.CommandContext(tf.t.Context(), tf.exe, args...)
	cmd.Dir, cmd.Env = tf.dir, tf.env
	out, err := cmd.CombinedOutput()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		tf.t.Fatal(err)
	}
	if strings.Contains(string(out), secretMarker) || strings.Contains(string(out), "fixture-token") {
		tf.t.Fatalf("Terraform output for %v contained fixture secret data", args)
	}
	if code != wantCode {
		tf.t.Fatalf("terraform %s: exit %d, want %d\n%s", strings.Join(args, " "), code, wantCode, out)
	}
	return string(out)
}

func requireContains(t *testing.T, output, text string) {
	t.Helper()
	if !strings.Contains(strings.Join(strings.Fields(output), " "), text) {
		t.Fatalf("output must contain %q:\n%s", text, output)
	}
}

func requireWrites(t *testing.T, f *fixtureHub, wanted ...string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.writes, wanted) {
		t.Fatalf("Hub writes = %v, want %v", f.writes, wanted)
	}
}

func agentLookupConfig() string {
	return fmt.Sprintf(`
data "scion_agent" "target" {
  project_id = %q
  id         = %q
}
output "phase" {
  value = data.scion_agent.target.phase
}
`, fixtureProject, fixtureAgent)
}

func TestTerraformAgentDataSources(t *testing.T) {
	f := newFixture(t)
	tf := terraformCLI(t, f)
	tf.config(agentLookupConfig() + fmt.Sprintf(`
data "scion_agents" "project" {
  project_id = %q
}
output "id" {
  value = data.scion_agent.target.id
}
output "listed" {
  value = [for agent in data.scion_agents.project.agents : agent.id]
}
`, fixtureProject))
	app := tf.run(0, "apply", "-no-color", "-auto-approve")
	requireContains(t, app, `id = "`+fixtureAgent+`"`)
	requireContains(t, app, `phase = "created"`)
	requireContains(t, tf.run(0, "output", "-no-color", "listed"), fixtureAgent)
	tf.run(0, "plan", "-no-color", "-detailed-exitcode")
	requireContains(t, tf.run(0, "show", "-json"), `"labels":{"owner":"one"}`)

	f.mu.Lock()
	f.row.Phase = "running"
	f.mu.Unlock()
	requireContains(t, tf.run(0, "apply", "-no-color", "-auto-approve", "-refresh-only"), `phase = "running"`)

	f.mu.Lock()
	f.row = agentRow{}
	f.mu.Unlock()
	requireContains(t, tf.run(1, "plan", "-no-color"), "Cannot read Scion agent")
	requireWrites(t, f)
}

func TestTerraformAgentActionsAreExplicit(t *testing.T) {
	f := newFixture(t)
	tf := terraformCLI(t, f)
	var version struct {
		Terraform string `json:"terraform_version"`
	}
	if err := json.Unmarshal([]byte(tf.run(0, "version", "-json")), &version); err != nil {
		t.Fatal(err)
	}
	var major, minor int
	if _, err := fmt.Sscanf(version.Terraform, "%d.%d", &major, &minor); err != nil {
		t.Fatal(err)
	}
	if major == 1 && minor < 14 {
		t.Skip("Terraform Actions require 1.14 or later")
	}
	config := agentLookupConfig()
	for _, operation := range []string{"start", "stop", "restart"} {
		config += fmt.Sprintf(`
action "scion_agent_%s" "target" {
  config {
    project_id = data.scion_agent.target.project_id
    agent_id   = data.scion_agent.target.id
  }
}
`, operation)
	}
	tf.config(config)
	tf.run(0, "apply", "-no-color", "-auto-approve")
	tf.run(0, "plan", "-no-color", "-detailed-exitcode")
	requireWrites(t, f)
	invoke := func(code int, operation string) string {
		return tf.run(code, "apply", "-no-color", "-auto-approve", "-invoke=action.scion_agent_"+operation+".target")
	}
	requireContains(t, invoke(1, "restart"), "Agent is not eligible for restart")
	invoke(0, "start")
	requireContains(t, tf.run(0, "output", "-no-color", "phase"), `"created"`)
	requireContains(t, tf.run(0, "apply", "-no-color", "-auto-approve", "-refresh-only"), `phase = "running"`)

	f.mu.Lock()
	f.row.Launch = &agentLaunch{State: "active", Active: true}
	f.mu.Unlock()
	requireContains(t, invoke(1, "restart"), "No lifecycle request was sent")
	requireWrites(t, f, "POST "+itemPath+"/start")
	f.mu.Lock()
	f.row.Launch = &agentLaunch{State: "ended"}
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || r.URL.Path != itemPath+"/restart" {
			return false
		}
		writeJSON(w, http.StatusOK, struct {
			agentRow
			Warnings []string `json:"warnings"`
		}{f.row, []string{"agent is launching; restart not performed", secretMarker}})
		return true
	}
	f.mu.Unlock()
	requireContains(t, invoke(1, "restart"), "Agent restart not verified")
	f.mu.Lock()
	f.override = nil
	f.mu.Unlock()
	invoke(0, "restart")
	invoke(0, "stop")
	requireContains(t, tf.run(0, "output", "-no-color", "phase"), `"running"`)
	requireContains(t, tf.run(0, "apply", "-no-color", "-auto-approve", "-refresh-only"), `phase = "stopped"`)
	invoke(0, "start")

	f.mu.Lock()
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || r.URL.Path != itemPath+"/stop" {
			return false
		}
		f.row.Phase, f.row.ContainerStatus = "stopped", "stop_queued"
		writeJSON(w, http.StatusAccepted, f.row)
		return true
	}
	f.mu.Unlock()
	requireContains(t, invoke(1, "stop"), "unexpected Hub HTTP 202")
	requireContains(t, invoke(1, "start"), "No lifecycle request was sent")
	requireWrites(t, f, "POST "+itemPath+"/start", "POST "+itemPath+"/restart",
		"POST "+itemPath+"/restart", "POST "+itemPath+"/stop", "POST "+itemPath+"/start", "POST "+itemPath+"/stop")
}
