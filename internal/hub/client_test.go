package hub_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

func TestTriggerRevisionThroughCompressingProxy(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		etag := `"1"`
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			etag = `W/"1-gz"`
		}
		w.Header().Set("ETag", etag)
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
		}
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	client := fixtureClient(t, server, "")
	for _, method := range []string{http.MethodPost, http.MethodGet} {
		response, err := client.Do(context.Background(), hub.Request{Method: method, Segments: []string{"triggers"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if response.ETag == nil || *response.ETag != 1 {
			t.Errorf("%s: expected canonical revision 1", method)
		}
	}
}

func TestJSONRequest(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got, want := r.URL.EscapedPath(), "/scion/api/v1/items/%C3%A4%2Fname%3F%23%25"; got != want {
			t.Errorf("escaped path = %q, want %q", got, want)
		}
		if got := r.URL.Query().Get("cursor"); got != "a+b/?" {
			t.Errorf("cursor = %q, want a+b/?", got)
		}
		if r.Header.Get("Authorization") != "Bearer fixture-token" || r.Header.Get("Accept") != "application/json" {
			t.Error("request lacks Bearer authorization or JSON Accept header")
		}
		w.Header().Set("X-Request-ID", "fixture-42")
		fmt.Fprint(w, `{"displayName":"Test Item","enabled":true}`)
	}))
	defer server.Close()

	for _, prefix := range []string{"/scion", "/scion/", "/scion/api/v1", "/scion/api/v1/"} {
		t.Run(prefix, func(t *testing.T) {
			client := fixtureClient(t, server, prefix)
			var result struct {
				DisplayName string `json:"displayName"`
				Enabled     bool   `json:"enabled"`
			}
			response, err := client.Do(context.Background(), hub.Request{
				Method:   http.MethodGet,
				Segments: []string{"items", "ä/name?#%"},
				Query:    url.Values{"cursor": {"a+b/?"}},
			}, &result)
			if err != nil {
				t.Fatal(err)
			}
			if result.DisplayName != "Test Item" || !result.Enabled || response.StatusCode != http.StatusOK || response.RequestID != "fixture-42" {
				t.Fatalf("unexpected result %+v, metadata %+v", result, response)
			}
		})
	}
}

func TestTLSVerification(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("client sent a request through an untrusted TLS connection")
	}))
	defer server.Close()

	client, err := hub.New(server.URL, "fixture-token")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Do(context.Background(), hub.Request{Method: http.MethodGet}, nil)
	if err == nil || !strings.Contains(err.Error(), "TLS certificate verification failed") || strings.Contains(err.Error(), server.URL) {
		t.Fatalf("unexpected TLS diagnostic: %v", err)
	}
}

func TestRejectsInvalidEndpointAndEscapingSegments(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("invalid input reached the Hub")
	}))
	defer server.Close()

	for _, endpoint := range []string{
		"/scion", "http://example.test", "https://fixture-token@example.test",
		server.URL + "?", server.URL + "#", server.URL + "/?token=fixture-token",
		server.URL + "/prefix/%2e%2e", server.URL + "/prefix%2fother",
		server.URL + "/api/v1/api/v1",
	} {
		_, err := hub.New(endpoint, "fixture-token")
		if !errors.Is(err, hub.ErrInvalidEndpoint) || strings.Contains(err.Error(), "fixture-token") {
			t.Errorf("unexpected endpoint diagnostic: %v", err)
		}
	}

	client := fixtureClient(t, server, "/scion")
	for _, segment := range []string{"", "..", ".", "../other", "x/../../other", `..\other`} {
		_, err := client.Do(context.Background(), hub.Request{
			Method:   http.MethodGet,
			Segments: []string{"items", segment},
		}, nil)
		if err == nil {
			t.Errorf("invalid segment %q was accepted", segment)
		}
	}
}

func TestRefusesAllRedirects(t *testing.T) {
	destination := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("client followed cross-host redirect")
	}))
	defer destination.Close()
	for _, location := range []string{"/outside-prefix?secret=fixture-secret", destination.URL + "/?secret=fixture-secret"} {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/items" || r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer fixture-token" {
				t.Error("client followed same-host redirect or altered the original request")
			}
			http.Redirect(w, r, location, http.StatusTemporaryRedirect)
		}))
		defer server.Close()

		client := fixtureClient(t, server, "")
		_, err := client.Do(context.Background(), hub.Request{
			Method:   http.MethodPost,
			Segments: []string{"items"},
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "redirect refused") || strings.Contains(err.Error(), "fixture-secret") {
			t.Fatalf("unexpected redirect diagnostic: %v", err)
		}
	}
}

func TestPOSTTimeoutDoesNotReplay(t *testing.T) {
	var requests atomic.Int32
	release := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var input struct{ Enabled bool }
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Error("expected a JSON POST")
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || !input.Enabled {
			t.Error("expected a true JSON boolean")
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)

	client := fixtureClient(t, server, "")
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	_, err := client.Do(ctx, hub.Request{
		Method:   http.MethodPost,
		Segments: []string{"items"},
		Body:     struct{ Enabled bool }{Enabled: true},
	}, nil)
	if !errors.Is(err, context.DeadlineExceeded) || requests.Load() != 1 {
		t.Fatalf("POST count = %d, error = %v; want one POST and a timeout", requests.Load(), err)
	}
}

func TestSanitizedHTTPError(t *testing.T) {
	cases := []struct {
		status     int
		code       string
		hint       string
		retryAfter string
	}{
		{http.StatusUnauthorized, "unauthorized", "check the Hub Bearer token", ""},
		{http.StatusForbidden, "forbidden", "check permissions", ""},
		{http.StatusTooManyRequests, "rate_limited", "retry after 23s", "23"},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", tc.retryAfter)
				w.WriteHeader(tc.status)
				fmt.Fprintf(w, `{"error":{"code":%q,"message":"fixture-token fixture-secret","details":{"secret":"fixture-secret"},"requestId":"error-42"}}`, tc.code)
			}))
			defer server.Close()
			client := fixtureClient(t, server, "")
			response, err := client.Do(context.Background(), hub.Request{
				Method:   http.MethodGet,
				Segments: []string{"items"},
				Query:    url.Values{"cursor": {"fixture-secret"}},
			}, nil)
			var apiError *hub.APIError
			if !errors.As(err, &apiError) {
				t.Fatalf("got %v, want a structured Hub error", err)
			}
			if response.StatusCode != tc.status || response.RequestID != "error-42" ||
				apiError.StatusCode != tc.status || apiError.Code != tc.code || apiError.RequestID != "error-42" {
				t.Fatalf("unexpected metadata %+v, error %v", response, apiError)
			}
			if tc.retryAfter == "" && apiError.RetryAfter != nil ||
				tc.retryAfter != "" && (apiError.RetryAfter == nil || *apiError.RetryAfter != 23*time.Second) {
				t.Fatalf("unexpected Retry-After in %v", apiError)
			}
			for _, secret := range []string{"fixture-token", "fixture-secret", server.URL} {
				if strings.Contains(fmt.Sprintf("%#v %v", apiError, err), secret) {
					t.Fatal("Hub error contains untrusted response data")
				}
			}
			if !strings.Contains(err.Error(), tc.hint) {
				t.Fatalf("missing hint %q in %v", tc.hint, err)
			}
		})
	}
}

func fixtureClient(t *testing.T, server *httptest.Server, prefix string) *hub.Client {
	t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL+prefix, "fixture-token", roots)
	if err != nil {
		t.Fatal(err)
	}
	return client
}
