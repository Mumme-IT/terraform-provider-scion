package gitssh

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

const (
	projectID   = "00000000-0000-4000-8000-000000000001"
	principalID = "00000000-0000-4000-8000-000000000002"
	keyRoute    = "/api/v1/projects/" + projectID + "/git/ssh-key"
	hostsRoute  = "/api/v1/projects/" + projectID + "/git/ssh-known-hosts"
	publicKey   = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	fingerprint = "SHA256:kmYcvdi2GkPeWxB6XLjrZB8JHsy2Hm8luHMFp9GMvqk"
)

func TestServerCASDoesNotAdoptExistingKey(t *testing.T) {
	var calls atomic.Int32
	client := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPut || r.URL.Path != keyRoute || r.URL.RawQuery != "" {
			t.Errorf("Unexpected request: %s %s", r.Method, r.URL)
		}
		body, _ := io.ReadAll(r.Body)
		if string(body) != `{"generate":true,"expected_version":0}` {
			t.Error("Create did not send the exact no-adoption CAS request")
		}
		w.Header().Set("X-Request-ID", "fictional_key_marker")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":{"code":"fictional_key_marker","message":"fictional_key_marker"}}`)
	})
	var result keyMetadata
	err := exchange(context.Background(), client, projectRoute(projectID, "ssh-key", http.MethodPut, keyWrite{Generate: true}), http.StatusCreated, &result)
	if err == nil || err.Error() != "The Hub returned HTTP 409. Verify the current version and ownership, then create a new plan." {
		t.Fatal("Conflict was not reported with a redacted diagnostic")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("Requests = %d, want 1", got)
	}
}

func TestScopeRejectsDifferentHubAndCredentialBoundary(t *testing.T) {
	tests := []struct {
		name        string
		prior       projectScope
		actorKind   string
		actorScope  string
		wantedCalls int32
	}{
		{name: "another Hub", prior: projectScope{endpoint: "different"}, wantedCalls: 0},
		{name: "another user", prior: projectScope{principal: projectID}, actorKind: "uat", actorScope: "hub", wantedCalls: 1},
		{name: "another project", actorKind: "uat", actorScope: "project:" + principalID, wantedCalls: 1},
		{name: "visitor", actorKind: "federation", wantedCalls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			client := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/auth/me" {
					t.Errorf("Unverified caller reached %s %s", r.Method, r.URL.Path)
				}
				writeJSON(w, http.StatusOK, map[string]string{
					"id": principalID, "principalKind": "user", "credentialKind": tt.actorKind, "credentialScope": tt.actorScope,
				})
			})
			if _, err := checkScope(context.Background(), client, projectID, tt.prior); err == nil {
				t.Fatal("Unverified scope was accepted")
			}
			if got := calls.Load(); got != tt.wantedCalls {
				t.Fatalf("Requests = %d, want %d", got, tt.wantedCalls)
			}
		})
	}
}

func fixtureClient(t *testing.T, handler http.HandlerFunc) *hub.Client {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL, "fabricated-fixture-bearer", roots)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
