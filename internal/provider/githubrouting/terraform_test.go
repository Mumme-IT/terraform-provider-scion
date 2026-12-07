package githubrouting

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

const routeAddress = "scion_github_repo_routing.primary"

func routeConfig(project string) string {
	return fmt.Sprintf(`
resource "scion_github_repo_routing" "primary" {
  installation_id    = 101
  repository         = %q
  primary_project_id = %q
}
`, repository, project)
}

func assertAttributes(t *testing.T, data map[string]any, want map[string]any) {
	t.Helper()
	for name, value := range want {
		if got, ok := data[name]; !ok || !reflect.DeepEqual(got, value) {
			t.Errorf("%s = %#v (present: %t); want %#v", name, got, ok, value)
		}
	}
}

func TestTerraformPrimaryRouteLifecycle(t *testing.T) {
	h := newFixtureHub()
	f := newTerraformFixture(t, h.start(t))
	put := "PUT " + fixturePath + "/" + repository
	remove := "DELETE " + fixturePath + "/" + repository + "?installation=101"
	apply := []string{"apply", "-auto-approve", "-no-color"}
	plan := []string{"plan", "-no-color"}

	f.config(routeConfig(projectA))
	f.run("no explicit primary project", "import", "-no-color", routeAddress, "101/"+repository)
	f.run("Invalid GitHub primary route import ID", "import", "-no-color", routeAddress, "0101/"+repository)
	h.assertMutations(t)

	h.change(func() { h.overrides[101] = projectA })
	f.run("Import required", apply...)
	h.assertMutations(t)
	f.run("", "import", "-no-color", routeAddress, "101/"+repository)
	h.assertMutations(t)
	assertAttributes(t, f.state()[routeAddress], map[string]any{
		"id": "101/" + repository, "installation_id": float64(101), "repository": repository,
		"primary_project_id": projectA, "routing_status": activeRoute,
	})

	f.config(routeConfig(projectC))
	f.run("", "plan", "-no-color", "-out=update.plan")
	h.change(func() { h.overrides[101] = projectC })
	f.run("GitHub primary route changed", "apply", "-no-color", "update.plan")
	f.run("GitHub primary route changed", "plan", "-no-color", "-destroy")
	h.assertMutations(t)
	assertAttributes(t, f.state()[routeAddress], map[string]any{"primary_project_id": projectA})

	h.change(func() { h.overrides[101] = projectA })
	f.run("", "plan", "-destroy", "-no-color", "-out=delete.plan")
	h.change(func() { h.overrides[101] = projectC })
	f.run("GitHub primary route changed", "apply", "-no-color", "delete.plan")
	h.assertMutations(t)
	assertAttributes(t, f.state()[routeAddress], map[string]any{"primary_project_id": projectA})

	h.change(func() { h.overrides[101] = projectA })
	f.run("", apply...)
	h.assertMutations(t, put)
	assertAttributes(t, f.state()[routeAddress], map[string]any{"primary_project_id": projectC})

	h.change(func() { h.principal = principalB })
	f.run("authenticated Hub principal differs", plan...)
	h.change(func() { h.principal = principalA; h.principalKind = "agent" })
	f.run("primary routing requires an identifiable Hub user", plan...)
	h.change(func() { h.principalKind = "user"; h.statusByPath[fixturePath] = http.StatusForbidden })
	f.run("HTTP 403", plan...)
	h.change(func() { h.statusByPath[fixturePath] = http.StatusNotFound })
	f.run("HTTP 404", plan...)
	h.change(func() {
		delete(h.statusByPath, fixturePath)
		delete(h.installations, 101)
	})
	f.run("HTTP 404", plan...)
	h.change(func() {
		h.installations[101] = true
		h.statusByPath[projectPath+projectC+"/github"] = http.StatusNotFound
	})
	f.run("HTTP 404", plan...)
	h.assertMutations(t)
	assertAttributes(t, f.state()[routeAddress], map[string]any{"primary_project_id": projectC})

	h.change(func() {
		delete(h.statusByPath, projectPath+projectC+"/github")
		h.candidates[101] = []string{projectA}
		h.bindings[projectC] = 202
	})
	f.run("", "apply", "-refresh-only", "-auto-approve", "-no-color")
	assertAttributes(t, f.state()[routeAddress], map[string]any{"primary_project_id": projectC, "routing_status": stalePrimary})
	f.config(routeConfig(projectA))
	f.run("GitHub primary route is stale", apply...)
	h.assertMutations(t)

	f.run("", "destroy", "-auto-approve", "-no-color")
	h.assertMutations(t, remove)
	if _, exists := f.state()[routeAddress]; exists {
		t.Fatal("destroy retained the routing resource")
	}
	h.change(func() {
		if h.overrides[101] != "" || h.overrides[202] != projectB {
			t.Fatalf("unexpected overrides after scoped destroy: %v", h.overrides)
		}
	})

	f.config(routeConfig(projectB))
	f.run("did not confirm the requested project, GitHub repository, and installation together", apply...)
	f.config(routeConfig(projectA))
	h.change(func() { h.unauthorized[projectA] = true })
	f.run("did not report verified authorization", apply...)
	h.assertMutations(t)

	h.change(func() { h.unauthorized[projectA] = false; h.failRoutePut = true })
	f.run("HTTP 409 (not_a_candidate)", apply...)
	h.assertMutations(t, put)
	h.change(func() { h.failRoutePut = false; h.putRouteStatus = http.StatusAccepted })
	f.run("Hub returned HTTP 202; expected HTTP 200", apply...)
	h.assertMutations(t, put)
	h.change(func() { h.putRouteStatus = 0; h.ignoreRoutePut = true })
	f.run("the subsequent read did not confirm the written primary project", apply...)
	h.assertMutations(t, put)
	h.change(func() { h.ignoreRoutePut = false })
	f.run("", apply...)
	h.assertMutations(t, put)
	assertAttributes(t, f.state()[routeAddress], map[string]any{"primary_project_id": projectA})

	h.change(func() { delete(h.overrides, 101) })
	f.run("", "apply", "-refresh-only", "-auto-approve", "-no-color")
	if _, exists := f.state()[routeAddress]; exists {
		t.Fatal("verified absence did not remove the routing resource from state")
	}
	h.assertMutations(t)
}

func TestTerraformProjectLookupsAndExplicitSettingsAction(t *testing.T) {
	h := newFixtureHub()
	f := newTerraformFixture(t, h.start(t))
	apply := []string{"apply", "-auto-approve", "-no-color"}
	plan := []string{"plan", "-no-color"}
	const (
		optionsAddress  = "data.scion_project_github_options.current"
		settingsAddress = "data.scion_project_github_trigger_source_settings.current"
		actionName      = "action.scion_project_github_trigger_settings_set.explicit"
	)
	config := func(kind, scope string, installation int, text string) string {
		body := fmt.Sprintf(`
data "scion_github_repo_routings" "a" {
  installation_id = 101
}
data "scion_github_repo_routings" "b" {
  installation_id = 202
}
data "scion_project_github_trigger_source_settings" "current" {
  project_id      = %q
  installation_id = 101
  repository      = %q
}
data "scion_project_github_options" "current" {
  project_id      = %q
  installation_id = %d
  repository      = %q
  kind            = %q
}
`, projectA, repository, scope, installation, repository, kind)
		if f.actionReady {
			body += fmt.Sprintf(`
action "scion_project_github_trigger_settings_set" "explicit" {
  config {
    project_id              = %q
    installation_id         = %d
    repository              = %q
    unmatched_command_reply = true
    unmatched_command_text  = %q
  }
}
`, scope, installation, repository, text)
		}
		return body
	}
	f.config(config("labels", projectA, 101, "Public fixture response"))
	f.run("", apply...)
	state := f.state()
	assertAttributes(t, state[settingsAddress], map[string]any{
		"unmatched_command_reply": false, "unmatched_command_text_bytes": float64(len(rawSettings)),
		"multi_project_repo_warning": true, "readiness_status": "unavailable", "routing_status": noPrimary,
	})
	assertAttributes(t, state[optionsAddress], map[string]any{
		"status": "ok", "complete": true, "truncated": false, "fetched_at": fetched, "values": []any{"fixture-label"},
	})
	for address, wantPrimary := range map[string]any{
		"data.scion_github_repo_routings.a": nil,
		"data.scion_github_repo_routings.b": projectB,
	} {
		routes, ok := state[address]["routes"].([]any)
		if !ok || len(routes) != 1 {
			t.Fatalf("%s: want one route, got %#v", address, state[address])
		}
		assertAttributes(t, routes[0].(map[string]any), map[string]any{"repository": repository, "primary_project_id": wantPrimary})
	}
	h.assertMutations(t)

	for _, step := range []struct {
		kind, time, errorStatus, status string
		values                          []string
		truncated                       bool
		wantValues                      []any
	}{
		{kind: "branches", time: fetched, status: "truncated", values: []string{"fixture-branch"}, truncated: true, wantValues: []any{"fixture-branch"}},
		{kind: "labels", time: updated, status: "unverified_cache", values: []string{rawError}, wantValues: []any{}},
		{kind: "labels", time: "2026-03-01T04:05:15Z", status: "unverified_cache", values: []string{rawError}, wantValues: []any{}},
		{kind: "labels", errorStatus: "unavailable", status: "unavailable", values: []string{rawError}, wantValues: []any{}},
		{kind: "labels", errorStatus: rawError, status: "unknown_error", values: []string{rawError}, wantValues: []any{}},
		{kind: "commands_in_use", time: updated, status: "ok", values: []string{}, wantValues: []any{}},
	} {
		h.change(func() { h.options = optionReply(step.kind, step.values, step.truncated, step.time, step.errorStatus) })
		f.config(config(step.kind, projectA, 101, "Public fixture response"))
		f.run("", apply...)
		assertAttributes(t, f.state()[optionsAddress], map[string]any{
			"status": step.status, "complete": step.status == "ok", "truncated": step.truncated, "values": step.wantValues,
		})
	}

	h.change(func() { h.statusByPath[projectPath+projectA+"/github/options"] = http.StatusForbidden })
	f.run("HTTP 403", plan...)
	h.change(func() { h.statusByPath[projectPath+projectA+"/github/options"] = http.StatusNotFound })
	f.run("HTTP 404", plan...)
	h.change(func() { delete(h.statusByPath, projectPath+projectA+"/github/options") })
	f.config(config(commandsInUse, projectA, 202, "Public fixture response"))
	f.run("did not confirm the requested project, GitHub repository, and installation together", plan...)
	h.assertMutations(t)
	if !f.actionReady {
		return
	}

	f.config(config(commandsInUse, projectA, 101, "Public fixture response"))
	f.run("", "plan", "-no-color", "-invoke="+actionName, "-out=action.plan")
	h.assertMutations(t)
	put := "PUT " + projectPath + projectA + "/trigger-sources/github"
	f.run("", "apply", "-no-color", "action.plan")
	h.assertMutations(t, put)
	h.change(func() {
		if got := h.settings[projectA]; !got.Reply || got.Text != "Public fixture response" {
			t.Errorf("action did not set both settings: %#v", got)
		}
		if h.settings[projectB] != (settingsValues{}) {
			t.Errorf("action touched the other installation's project: %#v", h.settings[projectB])
		}
	})
	f.run("", append(apply, "-invoke="+actionName)...)
	h.assertMutations(t)
	f.config(config(commandsInUse, projectA, 101, strings.Repeat("é", 513)))
	f.run("at most 1024 bytes", append(apply, "-invoke="+actionName)...)
	h.assertMutations(t)

	f.config(config(commandsInUse, projectA, 101, ""))
	h.change(func() { h.settingsStatus = http.StatusForbidden })
	f.run("HTTP 403", append(apply, "-invoke="+actionName)...)
	h.assertMutations(t, put)
	h.change(func() { h.settingsStatus = 0; h.ignoreSettings = true })
	f.run("the subsequent read did not confirm both requested settings", append(apply, "-invoke="+actionName)...)
	h.assertMutations(t, put)
	h.change(func() { h.ignoreSettings = false })
	f.run("", append(apply, "-invoke="+actionName)...)
	h.assertMutations(t, put)
	f.run("", apply...)
	assertAttributes(t, f.state()[settingsAddress], map[string]any{
		"unmatched_command_reply": true, "unmatched_command_text_bytes": float64(0),
	})
	h.assertMutations(t)
}
