// The HTTP fixtures model Scion v0.4.0-preview.6 at 8333e761.
package agent

import (
	"crypto/x509"
	"encoding/json"
	"maps"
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
	lastCAS  int64
	drop     bool
	override func(http.ResponseWriter, *http.Request) bool
}

func newFixture(t *testing.T) *fixtureHub {
	t.Helper()
	f := &fixtureHub{t: t}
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
		writeJSON(w, http.StatusOK, map[string]any{
			"id": fixtureProject, "gitRemote": "https://example.invalid/repository",
			"labels": map[string]string{"scion.dev/workspace-mode": "worktree-per-agent"},
		})
	case "GET /api/v1/templates/" + fixtureTemplate:
		writeJSON(w, http.StatusOK, map[string]string{
			"id": fixtureTemplate, "scope": "project", "scopeId": fixtureProject, "status": "active",
		})
	case "GET " + collectionPath:
		if r.URL.RawQuery != "view=compact" {
			f.t.Errorf("unexpected list query: %s", r.URL.RawQuery)
		}
		rows := []agentRow{}
		if f.row.ID != "" {
			rows = append(rows, f.row)
		}
		writeJSON(w, http.StatusOK, map[string]any{"agents": rows, "totalCount": len(rows)})
	case "POST " + collectionPath:
		f.provision(w, r)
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
	case "PATCH " + itemPath + "/labels":
		f.patch(w, r)
	case "POST " + itemPath + "/start", "POST " + itemPath + "/stop", "POST " + itemPath + "/restart":
		if r.ContentLength != 0 || r.URL.RawQuery != "" {
			f.t.Error("lifecycle request sent an unexpected body or query")
		}
		f.row.Phase = "running"
		if strings.HasSuffix(r.URL.Path, "/stop") {
			f.row.Phase = "stopped"
		}
		f.row.StateVersion++
		f.row.ProvisionedOnly = false
		writeJSON(w, http.StatusOK, f.row)
	default:
		f.t.Errorf("unexpected fixture request: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fixtureHub) provision(w http.ResponseWriter, r *http.Request) {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var body provisionRequest
	if err := decoder.Decode(&body); err != nil || body.ProjectID != fixtureProject || !body.ProvisionOnly || !validName(body.Name) {
		f.t.Errorf("invalid provision-only request: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if f.row.ID != "" {
		w.WriteHeader(http.StatusConflict)
		return
	}
	f.row = agentRow{
		ID: fixtureAgent, ProjectID: fixtureProject, Name: body.Name, Slug: body.Name, Phase: "created",
		ProvisionedOnly: true, StateVersion: 1, RuntimeBrokerID: fixtureBroker, Labels: map[string]string{"scion.dev/internal": secretMarker},
	}
	f.row.AppliedConfig.TemplateID = body.Template
	if f.row.AppliedConfig.TemplateID == "" {
		f.row.AppliedConfig.TemplateID = fixtureTemplate
	}
	maps.Copy(f.row.Labels, body.Labels)
	if f.drop {
		// Commit the row, then lose the HTTP response before the client can adopt it.
		connection, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			f.t.Error(err)
			return
		}
		_ = connection.Close()
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"agent": f.row, "provisioned": true})
}

func (f *fixtureHub) patch(w http.ResponseWriter, r *http.Request) {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var body labelPatch
	if err := decoder.Decode(&body); err != nil || body.StateVersion != f.row.StateVersion || body.StateVersion == 0 {
		f.t.Errorf("unexpected conditional label patch: %v", err)
		w.WriteHeader(http.StatusConflict)
		return
	}
	f.lastCAS = body.StateVersion
	for key, value := range body.Set {
		if !userLabel(key) {
			f.t.Error("label patch includes a reserved key")
		}
		f.row.Labels[key] = value
	}
	for _, key := range body.Remove {
		if !userLabel(key) {
			f.t.Error("label patch removes a reserved key")
		}
		delete(f.row.Labels, key)
	}
	f.row.StateVersion++
	writeJSON(w, http.StatusOK, f.row)
}
