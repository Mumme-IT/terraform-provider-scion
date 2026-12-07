package broker_test

import (
	"crypto/x509"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/broker"
)

const (
	fixtureToken = "scion-broker-fixture-token"
	brokerID     = "00000000-0000-0000-0000-000000000001"
	projectID    = "00000000-0000-0000-0000-000000000002"
	otherProject = "00000000-0000-0000-0000-000000000003"
)

func TestLookupRuntimeBrokerFollowsCursorThroughHiddenPage(t *testing.T) {
	client := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/runtime-brokers" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Query().Get("cursor") {
		case "":
			fmt.Fprint(w, `{"brokers":[],"nextCursor":"opaque+/=","totalCount":0}`)
		case "opaque+/=":
			fmt.Fprintf(w, `{"brokers":[{"id":%q,"name":"builder","status":"offline","policyEligible":true}],"totalCount":1}`, brokerID)
		default:
			t.Errorf("unexpected cursor: %s", r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	b, err := broker.LookupRuntimeBroker(t.Context(), client, brokerID)
	if err != nil || b == nil || b.ID != brokerID || b.Status != "offline" {
		t.Fatalf("lookup = %#v, %v; want offline broker %s", b, err, brokerID)
	}
}

func TestLookupRuntimeBrokerCannotInferAbsenceOrIgnoreIncompleteResults(t *testing.T) {
	for _, test := range []struct{ name, response, want string }{
		{"masked", `{"brokers":[]}`, "absent or inaccessible"},
		{"partial", `{"brokers":[],"partial":true}`, "incomplete runtime broker list"},
		{"repeated cursor", `{"brokers":[],"nextCursor":"repeat"}`, "repeated a runtime broker cursor"},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/runtime-brokers" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				fmt.Fprint(w, test.response)
			})
			result, err := broker.LookupRuntimeBroker(t.Context(), client, brokerID)
			if result != nil || err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("lookup = %#v, %v; want diagnostic %q", result, err, test.want)
			}
		})
	}
}

func TestLookupProjectProviderRequiresCompleteAuthorizedList(t *testing.T) {
	for _, test := range []struct {
		name     string
		response string
		status   int
		want     string
	}{
		{"absent", `{"providers":[]}`, http.StatusOK, ""},
		{"wrong project", fmt.Sprintf(`{"providers":[{"projectId":%q,"brokerId":%q}]}`, otherProject, brokerID), http.StatusOK, "out-of-scope"},
		{"null", `{"providers":null}`, http.StatusOK, "incomplete"},
		{"warnings", `{"providers":[],"warnings":["partial result"]}`, http.StatusOK, "incomplete"},
		{"cursor", `{"providers":[],"nextCursor":"unexpected"}`, http.StatusOK, "incomplete"},
		{"denied", `{"error":{"code":"forbidden"}}`, http.StatusForbidden, "HTTP 403"},
		{"parent or gate", `{"error":{"code":"not_found"}}`, http.StatusNotFound, "HTTP 404"},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/v1/projects/"+projectID+"/providers" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.WriteHeader(test.status)
				fmt.Fprint(w, test.response)
			})
			link, err := broker.LookupProjectProvider(t.Context(), client, projectID, brokerID)
			if link != nil || (test.want == "" && err != nil) || (test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want))) {
				t.Fatalf("lookup = %#v, %v; want nil link and diagnostic %q", link, err, test.want)
			}
		})
	}
}

func startFixture(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+fixtureToken {
			t.Error("missing fixture credential")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

func fixtureClient(t *testing.T, handler http.HandlerFunc) *hub.Client {
	t.Helper()
	server := startFixture(t, handler)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL, fixtureToken, roots)
	if err != nil {
		t.Fatal(err)
	}
	return client
}
