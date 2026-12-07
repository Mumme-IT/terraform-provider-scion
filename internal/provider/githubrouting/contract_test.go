package githubrouting

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/githubproject"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestCanonicalRouteImportID(t *testing.T) {
	for _, bad := range []string{
		"0/testorg/shared", "-1/testorg/shared", "+1/testorg/shared", "01/testorg/shared",
		"9223372036854775808/testorg/shared", "101/TestOrg/shared", "101/testorg/Shared",
		"101/testorg/..", "101/testorg/%2e%2e", "101/testorg/shared/", "101/testorg/shared?installation=202",
		"101/https://testorg/shared", "101/testorg/shared#ref", "101//shared",
	} {
		if key, err := parseRouteID(bad); err == nil {
			t.Errorf("parsed invalid import %q as %+v", bad, key)
		}
	}
	id := "9223372036854775807/testorg/shared"
	if got, err := parseRouteID(id); err != nil || got.id() != id {
		t.Fatalf("canonical ID round trip: %+v, %v", got, err)
	}
}

func TestRoutingReadRejectsInconsistentSuccess(t *testing.T) {
	h := newFixtureHub()
	client := fixtureClient(t, h.start(t))
	for _, tt := range []struct {
		name  string
		entry func() any
	}{
		{"wrong installation", func() any { return []any{h.route(202)} }},
		{"duplicate repo", func() any { return []any{h.route(101), h.route(101)} }},
		{"missing primary field", func() any {
			row := h.route(101)
			delete(row, "primary_project_id")
			return []any{row}
		}},
		{"contradictory status", func() any {
			row := h.route(101)
			row["status"] = "ok"
			return []any{row}
		}},
		{"success envelope", func() any { return map[string]any{"error": rawError} }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h.change(func() { h.listOverride = tt.entry() })
			_, err := listRoutes(t.Context(), client, 101)
			if err == nil || strings.Contains(err.Error(), rawError) {
				t.Fatalf("want safe error, got %v", err)
			}
		})
	}
	h.assertMutations(t)
}

func TestRouteStateRejectsDifferentHubBeforeReading(t *testing.T) {
	h := newFixtureHub()
	h.overrides[101] = projectA
	original := repoRouting{client: fixtureClient(t, h.start(t))}
	key := routeKey{installation: 101, repo: repository}
	prior, found, err := original.observe(t.Context(), key, nil)
	if err != nil || !found {
		t.Fatalf("want confirmed original route: found %t, error %v", found, err)
	}
	other := newFixtureHub()
	wrongHub := repoRouting{client: fixtureClient(t, other.start(t))}
	_, _, err = wrongHub.observe(t.Context(), key, &prior)
	if err == nil || !strings.Contains(err.Error(), "configured Hub differs") {
		t.Fatalf("want Hub identity error, got %v", err)
	}
	other.change(func() {
		if len(other.calls) != 0 {
			t.Errorf("contacted another Hub while evaluating state: %v", other.calls)
		}
	})
}

func TestProjectScopeStopsBeforeUnconfirmedGitHubLookups(t *testing.T) {
	tests := []struct {
		name        string
		key         routeKey
		denied      bool
		hideProject bool
		errorText   string
	}{
		{"wrong repository", routeKey{101, "testorg/another"}, false, false, "did not confirm the requested project"},
		{"wrong installation", routeKey{202, repository}, false, false, "did not confirm the requested project"},
		{"hidden project", routeKey{101, repository}, false, true, "HTTP 404"},
		{"unverified access", routeKey{101, repository}, true, false, "did not report verified authorization"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newFixtureHub()
			h.unauthorized[projectA] = tt.denied
			if tt.hideProject {
				h.statusByPath[projectPath+projectA+"/github"] = http.StatusNotFound
			}
			client := fixtureClient(t, h.start(t))
			scope := projectScope{project: projectA, route: tt.key}
			_, _, err := scope.readOptions(t.Context(), client, "labels")
			if err == nil || !strings.Contains(err.Error(), tt.errorText) || strings.Contains(err.Error(), rawError) {
				t.Fatalf("want safe scope diagnostic %q, got %v", tt.errorText, err)
			}
			if !tt.denied {
				_, err := scope.readSettings(t.Context(), client)
				if err == nil || !strings.Contains(err.Error(), tt.errorText) {
					t.Fatalf("want settings scope diagnostic %q, got %v", tt.errorText, err)
				}
			}
			h.change(func() {
				for _, call := range h.calls {
					if call != "GET "+projectPath+projectA+"/github" {
						t.Errorf("contacted another route while scope was unconfirmed: %s", call)
					}
				}
			})
			h.assertMutations(t)
		})
	}
}

func TestSettingsActionWaitsForProjectWriteLock(t *testing.T) {
	h := newFixtureHub()
	a := settingsSet{client: fixtureClient(t, h.start(t))}
	ctx := t.Context()
	var schema action.SchemaResponse
	a.Schema(ctx, action.SchemaRequest{}, &schema)
	config := tfsdk.State{Schema: schema.Schema}
	if diags := config.Set(ctx, settingsConfig{
		projectInput: projectInput{
			ProjectID:    types.StringValue(projectA),
			Installation: types.Int64Value(101),
			Repository:   types.StringValue(repository),
		},
		Reply: types.BoolValue(true),
		Text:  types.StringValue("Public reply"),
	}); diags.HasError() {
		t.Fatal(diags)
	}
	req := action.InvokeRequest{Config: tfsdk.Config{Schema: config.Schema, Raw: config.Raw}}
	started := make(chan struct{})
	done := make(chan action.InvokeResponse, 1)

	unlock := githubproject.LockProjectWrites(projectA)
	go func() {
		close(started)
		var resp action.InvokeResponse
		a.Invoke(ctx, req, &resp)
		done <- resp
	}()
	<-started
	select {
	case resp := <-done:
		unlock()
		t.Fatalf("action returned with the project lock held: %v", resp.Diagnostics)
	case <-time.After(100 * time.Millisecond):
		h.change(func() {
			if len(h.calls) != 0 {
				t.Errorf("action contacted the Hub with the project lock held: %v", h.calls)
			}
		})
	}
	unlock()

	if resp := <-done; resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	h.assertMutations(t, "PUT "+projectPath+projectA+"/trigger-sources/github")
}
