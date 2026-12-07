package project_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTerraformProjectRejectsChangedEndpointOrPrincipal(t *testing.T) {
	fixture := &projectFixture{
		record:     map[string]any{"id": fixtureID, "name": "Fixture", "slug": "fixture"},
		deleteCode: http.StatusNoContent,
	}
	var foreignRequests, itemRequests atomic.Int64
	first := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/edge/") {
			foreignRequests.Add(1)
		}
		r.URL.Path = strings.TrimPrefix(r.URL.Path, "/edge")
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/auth/me" {
			switch r.Header.Get("Authorization") {
			case "Bearer " + fixtureToken:
				writeProfile(w, fixtureUserID, "hub")
			case "Bearer renewed-project-token":
				writeProfile(w, fixtureUserID, "project:"+fixtureID)
			case "Bearer other-user-token":
				writeProfile(w, "1311f035-39e5-4032-ba60-4bd06a9abac1", "project:"+fixtureID)
			case "Bearer wrong-project-token":
				writeProfile(w, fixtureUserID, "project:1311f035-39e5-4032-ba60-4bd06a9abac1")
			default:
				w.WriteHeader(http.StatusForbidden)
			}
			return
		}
		itemRequests.Add(1)
		fixture.handler(w, r)
	}))
	defer first.Close()
	second := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		foreignRequests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fixture.handler(w, r)
	}))
	defer second.Close()
	endpoint, token := first.URL+"/edge", fixtureToken
	run := terraformRunner(t, func() (string, string) { return endpoint, token }, first.Certificate(), second.Certificate())
	run(true, "configure-fixture", `resource "scion_project" "example" { name = "Fixture" }`)
	run(true, "import", "-no-color", "scion_project.example", fixtureID)
	endpoint, token = first.URL+"/edge/api/v1/", "renewed-project-token"
	run(true, "plan", "-detailed-exitcode", "-no-color")
	run(true, "configure-fixture", `resource "scion_project" "example" { name = "Renamed" }`)

	for _, test := range []struct {
		name, endpoint, token, want string
	}{
		{"other authority", second.URL, fixtureToken, "Hub API base differs"},
		{"other path on same authority", first.URL, fixtureToken, "Hub API base differs"},
		{"other principal", first.URL + "/edge", "other-user-token", "Hub principal differs"},
		{"same principal at wrong project boundary", first.URL + "/edge", "wrong-project-token", "scoped to a different project UUID"},
		{"now unreadable profile", first.URL + "/edge", "profile-forbidden-token", "could not confirm the Hub principal"},
	} {
		t.Log(test.name)
		endpoint, token = test.endpoint, test.token
		before := itemRequests.Load()
		for _, args := range [][]string{
			{"plan", "-no-color"},
			{"apply", "-refresh=false", "-auto-approve", "-no-color"},
			{"destroy", "-refresh=false", "-auto-approve", "-no-color"},
		} {
			if got := run(false, args...); !strings.Contains(strings.Join(strings.Fields(got), " "), test.want) {
				t.Fatalf("terraform %s: %s", args[0], got)
			}
		}
		if itemRequests.Load() != before || foreignRequests.Load() != 0 {
			t.Fatal("binding check allowed a project request or contacted the other API base")
		}
		if state := run(true, "state", "pull"); !strings.Contains(state, fixtureID) ||
			strings.Contains(state, fixtureUserID) || strings.Contains(state, fixtureToken) {
			t.Fatal("state lost its project UUID or contains raw credential or profile data")
		}
	}

	endpoint, token = first.URL+"/edge", "renewed-project-token"
	run(true, "apply", "-refresh=false", "-auto-approve", "-no-color")
}

func TestTerraformProjectEndpointOnlyWhenProfileIsForbidden(t *testing.T) {
	var requests atomic.Int64
	var maskProjectRead atomic.Bool
	fixture := &projectFixture{
		record: map[string]any{"id": fixtureID, "name": "Fixture", "slug": "fixture"},
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/auth/me":
			if r.Header.Get("Authorization") == "Bearer visible-profile-token" {
				writeProfile(w, fixtureUserID, "project:"+fixtureID)
				return
			}
			w.WriteHeader(http.StatusForbidden)
		case "/api/v1/projects/" + fixtureID:
			if r.Method == http.MethodGet && maskProjectRead.Load() {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"error":{"code":"not_found","message":"Project not found"}}`)
				return
			}
			fixture.handler(w, r)
		default:
			fixture.handler(w, r)
		}
	}))
	defer server.Close()
	endpoint, token := server.URL, fixtureToken
	run := terraformRunner(t, func() (string, string) { return endpoint, token }, server.Certificate())
	run(true, "configure-fixture", `resource "scion_project" "example" { name = "Renamed" }`)
	run(true, "import", "-no-color", "scion_project.example", fixtureID)
	run(true, "apply", "-auto-approve", "-no-color")
	endpoint = server.URL + "/other"
	before := requests.Load()
	if got := run(false, "plan", "-no-color"); !strings.Contains(got, "Hub API base differs") || requests.Load() != before {
		t.Fatal(got)
	}

	endpoint, token = server.URL, "visible-profile-token"
	run(true, "apply", "-refresh-only", "-auto-approve", "-no-color")
	token = fixtureToken
	if got := run(false, "plan", "-no-color"); !strings.Contains(got, "could not confirm the Hub principal") {
		t.Fatal(got)
	}

	token = "visible-profile-token"
	maskProjectRead.Store(true)
	if got := run(false, "apply", "-refresh-only", "-auto-approve", "-no-color"); !strings.Contains(got, "HTTP 404") {
		t.Fatal(got)
	}
	if state := run(true, "state", "pull"); !strings.Contains(state, fixtureID) {
		t.Fatal("Terraform lost project state after a masked 404")
	}

	maskProjectRead.Store(false)
	fixture.mu.Lock()
	fixture.record["deleted"] = true
	fixture.mu.Unlock()
	if got := run(false, "apply", "-refresh-only", "-auto-approve", "-no-color"); !strings.Contains(got, "HTTP 404") {
		t.Fatal(got)
	}
	if state := run(true, "state", "pull"); !strings.Contains(state, fixtureID) {
		t.Fatal("Terraform lost project state after an ambiguous 404")
	}
}

func writeProfile(w http.ResponseWriter, id, scope string) {
	fmt.Fprintf(w, `{"id":%q,"principalKind":"user","credentialKind":"uat","credentialScope":%q}`, id, scope)
}
