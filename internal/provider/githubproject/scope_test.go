package githubproject

import (
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestGitHubProjectCreateScope(t *testing.T) {
	server := newFixtureHub(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unverified create sent %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusForbidden)
	})
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL, fixtureToken, roots)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		fingerprint types.String
		diagnostic  string
	}{
		{types.StringNull(), "Unverified project GitHub create plan"},
		{types.StringUnknown(), "Unverified project GitHub create plan"},
		{types.StringValue(strings.Repeat("0", 64)), "Project GitHub Hub endpoint changed since planning"},
	} {
		state := tfsdk.State{Schema: singletonSchema("Fixture resource.")}
		if diags := state.Set(t.Context(), singleton{
			ProjectID: types.StringValue(projectID), EndpointFingerprint: test.fingerprint,
		}); diags.HasError() {
			t.Fatal(diags)
		}
		plan := tfsdk.Plan{Schema: state.Schema, Raw: state.Raw}
		var diags diag.Diagnostics
		if _, ok := (projectClient{client: client}).initializeCreationScope(t.Context(), plan, nil, &diags); ok ||
			len(diags) != 1 || diags[0].Summary() != test.diagnostic {
			t.Errorf("want %q, got %v", test.diagnostic, diags)
		}
	}
}

func TestTerraformGitHubProjectScope(t *testing.T) {
	resources := []string{
		"scion_project_github_installation.binding",
		"scion_project_github_permissions.permissions",
		"scion_project_git_identity.identity",
		"scion_project_github_extra_repos.extra",
	}
	var homeObjects, homeProfiles, foreignObjects, foreignProfiles atomic.Int32
	var profileUnavailable atomic.Bool
	home := newTerraformFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/me" {
			homeProfiles.Add(1)
			if profileUnavailable.Load() {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if r.Header.Get("Authorization") == "Bearer "+otherUserToken {
				fmt.Fprint(w, `{"id":"72ea5966-fe90-4a05-8ccf-9682bb900674","principalKind":"user","credentialKind":"uat","credentialScope":"hub"}`)
				return
			}
		} else {
			homeObjects.Add(1)
		}
		serveScopedProject(t, w, r)
	})
	foreignHub := newFixtureHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/me" {
			foreignProfiles.Add(1)
		} else {
			foreignObjects.Add(1)
		}
		serveScopedProject(t, w, r)
	})
	foreign := home.withHub(foreignHub)
	config := func(installation int, permission, mode, repo string) {
		home.config(fmt.Sprintf(`
resource "scion_project_github_installation" "binding" {
  project_id = %[1]q
  installation_id = %[2]d
  lifecycle { create_before_destroy = true }
}
resource "scion_project_github_permissions" "permissions" {
  project_id = %[1]q
  contents = %[3]q
  lifecycle { create_before_destroy = true }
}
resource "scion_project_git_identity" "identity" {
  project_id = %[1]q
  mode = %[4]q
  lifecycle { create_before_destroy = true }
}
resource "scion_project_github_extra_repos" "extra" {
  project_id = %[1]q
  repos = [%[5]q]
  lifecycle { create_before_destroy = true }
}`, projectID, installation, permission, mode, repo))
	}
	reimport := func() {
		for _, addr := range resources {
			home.mustRun("import", "-no-color", addr, projectID)
		}
	}
	checkBlocked := func(f terraformFixture, diagnostic string, args ...string) {
		t.Helper()
		out, err := f.run(args...)
		if err == nil || strings.Count(out, "Error: "+diagnostic) != len(resources) {
			t.Fatalf("terraform %v: want %q for all %d resources, got %v\n%s", args, diagnostic, len(resources), err, out)
		}
	}
	config(42, "read", "bot", "example/legacy")
	reimport()
	home.withToken(rotatedToken).mustRun("plan", "-detailed-exitcode", "-no-color")
	config(44, "write", "co-authored", "example/next")
	checkBlocked(foreign, "Project GitHub Hub endpoint changed", "plan", "-no-color")
	home.mustRun("plan", "-no-color", "-out=update")
	checkBlocked(foreign, "Project GitHub Hub endpoint changed", "apply", "-no-color", "update")
	home.mustRun("plan", "-destroy", "-no-color", "-out=destroy")
	checkBlocked(foreign, "Project GitHub Hub endpoint changed", "apply", "-no-color", "destroy")
	checkBlocked(foreign, "Project GitHub Hub endpoint changed", "apply", "-refresh=false", "-auto-approve", "-no-color")
	checkBlocked(foreign, "Project GitHub Hub endpoint changed", "destroy", "-refresh=false", "-auto-approve", "-no-color")

	before := homeObjects.Load()
	otherUser := home.withToken(otherUserToken)
	checkBlocked(otherUser, "Project GitHub principal changed", "plan", "-no-color")
	checkBlocked(otherUser, "Project GitHub principal changed", "apply", "-refresh=false", "-auto-approve", "-no-color")
	checkBlocked(otherUser, "Project GitHub principal changed", "destroy", "-refresh=false", "-auto-approve", "-no-color")
	profileUnavailable.Store(true)
	checkBlocked(home, "Cannot verify project GitHub principal", "plan", "-no-color")
	profileUnavailable.Store(false)
	forgetFixtureScopes(t, home.dir)
	checkBlocked(home, "Unverified project GitHub state scope", "plan", "-no-color")
	checkBlocked(home, "Unverified project GitHub state scope", "apply", "-refresh=false", "-auto-approve", "-no-color")
	checkBlocked(home, "Unverified project GitHub state scope", "destroy", "-refresh=false", "-auto-approve", "-no-color")
	if got := homeObjects.Load() - before; got != 0 {
		t.Fatalf("unverified ownership allowed %d object requests", got)
	}

	config(42, "read", "bot", "example/legacy")
	home.mustRun(append([]string{"state", "rm"}, resources...)...)
	reimport()
	home.withToken(rotatedToken).mustRun("plan", "-detailed-exitcode", "-no-color")

	beforeObjects, beforeProfiles := homeObjects.Load(), homeProfiles.Load()
	replaceArgs := []string{"plan", "-refresh=false", "-no-color", "-out=replace"}
	for _, addr := range resources {
		replaceArgs = append(replaceArgs, "-replace="+addr)
	}
	home.mustRun(replaceArgs...)
	if got := home.mustRun("show", "-json", "replace"); strings.Count(got, `["create","delete"]`) != len(resources) {
		t.Fatalf("want %d create-before-destroy replacements, got %s", len(resources), got)
	}
	if homeObjects.Load() != beforeObjects || homeProfiles.Load() != beforeProfiles {
		t.Fatal("planning a replacement with refresh disabled sent HTTP requests")
	}
	// Terraform checks computed values while expanding the saved plan and can
	// reject the endpoint change before dispatching Create.
	out, err := foreign.run("apply", "-no-color", "replace")
	mismatches := strings.Count(out, ".endpoint_fingerprint: was") +
		strings.Count(out, "Error: Project GitHub Hub endpoint changed since planning")
	if err == nil || mismatches != len(resources) {
		t.Fatalf("want endpoint mismatch for all replacements, got %v\n%s", err, out)
	}
	if objects, profiles := foreignObjects.Load(), foreignProfiles.Load(); objects != 0 || profiles != 0 {
		t.Fatalf("wrong Hub received %d object and %d profile requests", objects, profiles)
	}
}

// Each Hub serves the same project UUID, installation, overrides and CAS version.
func serveScopedProject(t *testing.T, w http.ResponseWriter, r *http.Request) {
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v1/auth/me":
		fixtureProjectUser(w)
	case "GET " + projectPath:
		fmt.Fprintf(w, `{"id":%q,"githubPermissions":{"contents":"read"},"gitIdentity":{"mode":"bot"}}`, projectID)
	case "GET " + projectPath + "/github":
		fmt.Fprintf(w, `{"project_id":%q,
			"association":{"installation_id":42,"authorized":true,"verified":true,"write_allowed":true},
			"can":{"bind":true,"unbind":true,"discover":true},
			"permissions":{"mode":"custom","requested":{"contents":"read"},"app_grant_known":false,"app_granted":null,"effective":{},"capped":[],"cap_reasons":{}},
			"extra_repos":{"repos":[{"repo":"example/legacy","status":"ok"}],"version":"v1","max":20,"policy":"project_admin"}}`, projectID)
	case "GET " + projectPath + "/github-permissions":
		fmt.Fprint(w, `{"contents":"read"}`)
	case "GET " + projectPath + "/git-identity":
		fmt.Fprint(w, `{"mode":"bot"}`)
	default:
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func forgetFixtureScopes(t *testing.T, dir string) {
	t.Helper()
	path := filepath.Join(dir, "terraform.tfstate")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]json.RawMessage
	var resources []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(state["resources"], &resources); err != nil {
		t.Fatal(err)
	}
	for _, resource := range resources {
		var instances []map[string]json.RawMessage
		if err := json.Unmarshal(resource["instances"], &instances); err != nil {
			t.Fatal(err)
		}
		for _, instance := range instances {
			if len(instance["private"]) == 0 {
				t.Fatal("import left no private state")
			}
			delete(instance, "private")
		}
		resource["instances"], err = json.Marshal(instances)
		if err != nil {
			t.Fatal(err)
		}
	}
	state["resources"], err = json.Marshal(resources)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, path, string(raw))
}
