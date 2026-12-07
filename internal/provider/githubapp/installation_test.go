package githubapp_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/githubapp"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func TestInstallationRejectsNonpositiveIDsBeforeRequest(t *testing.T) {
	server := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request for invalid ID: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	client := fixtureClient(t, server, fixtureToken)
	for _, id := range []int64{0, -17} {
		result := readDataSource(t, client, githubapp.NewInstallationDataSource(), "scion_github_installation", map[string]any{"installation_id": id})
		errors := result.Diagnostics.Errors()
		if len(errors) != 1 || errors[0].Summary() != "Invalid GitHub installation ID" {
			t.Errorf("ID %d: unexpected diagnostics %v", id, result.Diagnostics)
		}
	}
}

func TestListInstallationsUsesOnlySupportedFiltersAndKeepsIDs(t *testing.T) {
	const route = "/api/v1/github-app/installations"
	var calls atomic.Int32
	server := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.RequestURI() != route+"?account_login=acme&status=suspended" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		fmt.Fprint(w, `{"installations":[{"installation_id":9007199254740993,"account_login":"acme","account_type":"Organization","app_id":19,"status":"suspended","created_at":"2026-10-01T10:00:00Z","updated_at":"2026-10-02T10:00:00Z"}],"total":1}`)
	})
	client := fixtureClient(t, server, fixtureToken)
	result := readDataSource(t, client, githubapp.NewInstallationsDataSource(), "scion_github_installations", map[string]any{
		"account_login": "acme", "status": "suspended",
	})
	if result.Diagnostics.HasError() || calls.Load() != 1 {
		t.Fatalf("unexpected result: diagnostics %v, request count %d", result.Diagnostics, calls.Load())
	}
	total := attribute(t, result.State.Raw, "total")
	var entries []tftypes.Value
	assertValue(t, result.State.Raw, "installations", &entries)
	if !total.Equal(tftypes.NewValue(tftypes.Number, 1)) || len(entries) != 1 {
		t.Fatalf("unexpected installation count: reported %s, entries %v", total, entries)
	}
	id := attribute(t, entries[0], "installation_id")
	var status string
	var repos []tftypes.Value
	assertValue(t, entries[0], "status", &status)
	assertValue(t, entries[0], "repositories", &repos)
	if !id.Equal(tftypes.NewValue(tftypes.Number, int64(9007199254740993))) ||
		status != "suspended" || len(repos) != 0 || attribute(t, entries[0], "repositories").IsNull() {
		t.Fatalf("unexpected installation: ID %s, status %q, repositories %v", id, status, repos)
	}
}

func TestListInstallationsReportsReadPermission(t *testing.T) {
	server := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/v1/github-app/installations" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"fixture-private-details"}`)
	})
	result := readDataSource(t, fixtureClient(t, server, fixtureToken), githubapp.NewInstallationsDataSource(), "scion_github_installations", nil)
	errors := result.Diagnostics.Errors()
	if len(errors) != 1 || !strings.Contains(errors[0].Detail(), "403") ||
		!strings.Contains(errors[0].Detail(), "hub.github_app.read") || strings.Contains(errors[0].Detail(), "fixture-private-details") {
		t.Fatalf("unexpected diagnostics: %v", result.Diagnostics)
	}
}
