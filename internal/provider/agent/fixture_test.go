// The HTTP fixtures model Scion v0.4.0-preview.6 at 8333e761.
package agent

import (
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

const (
	fixtureUser     = "00000000-0000-0000-0000-000000000001"
	fixtureProject  = "00000000-0000-0000-0000-000000000002"
	fixtureAgent    = "00000000-0000-0000-0000-000000000003"
	fixtureBroker   = "00000000-0000-0000-0000-000000000004"
	fixtureTemplate = "00000000-0000-0000-0000-000000000005"
	otherProject    = "00000000-0000-0000-0000-000000000006"
	projectPath     = "/api/v1/projects/" + fixtureProject
	collectionPath  = projectPath + "/agents"
	itemPath        = "/api/v1/agents/" + fixtureAgent
	secretMarker    = "fixture-secret-never-in-state-or-diagnostics"
)

type fixtureHub struct {
	t        *testing.T
	server   *httptest.Server
	mu       sync.Mutex
	row      agentRow
	writes   []string
	override func(http.ResponseWriter, *http.Request) bool
}

func newFixture(t *testing.T) *fixtureHub {
	t.Helper()
	f := &fixtureHub{
		t: t,
		row: agentRow{
			ID: fixtureAgent, ProjectID: fixtureProject, Name: "worker", Slug: "worker",
			Phase: "created", RuntimeBrokerID: fixtureBroker,
			Labels: map[string]string{"owner": "one", "scion.dev/internal": secretMarker},
		},
	}
	f.row.AppliedConfig.TemplateID = fixtureTemplate
	f.server = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fixtureHub) client() *hub.Client {
	f.t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(f.server.Certificate())
	client, err := hub.NewWithRootCAs(f.server.URL, "fixture-token", roots)
	if err != nil {
		f.t.Fatal(err)
	}
	return client
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (f *fixtureHub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer fixture-token" {
		f.t.Error("missing the fixture Bearer token")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodGet {
		f.writes = append(f.writes, r.Method+" "+r.URL.Path)
	}
	if f.override != nil && f.override(w, r) {
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v1/auth/me":
		writeJSON(w, http.StatusOK, map[string]string{
			"id": fixtureUser, "principalKind": "user", "credentialKind": "uat", "credentialScope": "project:" + fixtureProject,
		})
	case "GET " + projectPath:
		writeJSON(w, http.StatusOK, map[string]string{"id": fixtureProject})
	case "GET " + collectionPath:
		if r.URL.RawQuery != "view=compact" {
			f.t.Errorf("unexpected list query: %s", r.URL.RawQuery)
		}
		rows := []agentRow{}
		if f.row.ID != "" {
			rows = append(rows, f.row)
		}
		writeJSON(w, http.StatusOK, map[string]any{"agents": rows, "totalCount": len(rows)})
	case "GET " + itemPath:
		if f.row.ID == "" {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]string{"message": secretMarker}})
			return
		}
		writeJSON(w, http.StatusOK, struct {
			agentRow
			Env      map[string]string `json:"env"`
			Message  string            `json:"message"`
			Task     string            `json:"task"`
			Token    string            `json:"token"`
			Worktree string            `json:"workspacePath"`
		}{f.row, map[string]string{"SECRET": secretMarker}, secretMarker, secretMarker, secretMarker, secretMarker})
	case "POST " + itemPath + "/start", "POST " + itemPath + "/stop", "POST " + itemPath + "/restart":
		if r.ContentLength != 0 || r.URL.RawQuery != "" {
			f.t.Error("lifecycle request sent an unexpected body or query")
		}
		f.row.Phase = "running"
		if strings.HasSuffix(r.URL.Path, "/stop") {
			f.row.Phase = "stopped"
		}
		writeJSON(w, http.StatusOK, f.row)
	default:
		f.t.Errorf("unexpected fixture request: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}
