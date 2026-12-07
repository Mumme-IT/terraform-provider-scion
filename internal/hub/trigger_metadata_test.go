package hub_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

func TestResponseETag(t *testing.T) {
	tests := []struct {
		name    string
		headers []string
		present bool
		want    int64
	}{
		{name: "positive", headers: []string{`"42"`}, present: true, want: 42},
		{name: "zero", headers: []string{`"0"`}, present: true},
		{name: "missing"},
		{name: "unquoted", headers: []string{"42"}},
		{name: "weak", headers: []string{`W/"42"`}},
		{name: "negative", headers: []string{`"-1"`}},
		{name: "leading zero", headers: []string{`"042"`}},
		{name: "leading plus", headers: []string{`"+42"`}},
		{name: "overflow", headers: []string{`"9223372036854775808"`}},
		{name: "opaque", headers: []string{`"fixture-header-secret"`}},
		{name: "combined", headers: []string{`"42", "43"`}},
		{name: "repeated", headers: []string{`"42"`, `"42"`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for _, value := range tt.headers {
					w.Header().Add("ETag", value)
				}
				fmt.Fprint(w, `{"authorizationRevision":99}`)
			}))
			defer server.Close()

			client := fixtureClient(t, server, "")
			response, err := client.Do(context.Background(), hub.Request{Method: http.MethodGet}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tt.present {
				if response.ETag == nil || *response.ETag != tt.want {
					t.Fatalf("want ETag %d, got %+v", tt.want, response)
				}
			} else if response.ETag != nil {
				t.Fatalf("want no parsed ETag, got %d", *response.ETag)
			}
			if strings.Contains(fmt.Sprintf("%+v", response), "fixture-header-secret") {
				t.Fatal("response contains a raw ETag")
			}
		})
	}
}

func TestTriggerNotFoundClassification(t *testing.T) {
	const notFound = `{"error":{"code":"not_found","message":"Trigger not found","details":{"secret":"fixture-body-secret"}}}`
	tests := []struct {
		name      string
		status    int
		body      string
		wantMatch bool
	}{
		{"trigger item", http.StatusNotFound, notFound, true},
		{"gate", http.StatusNotFound, `{"error":{"code":"not_found","message":"route not found"}}`, false},
		{"parent", http.StatusNotFound, `{"error":{"code":"not_found","message":"Project not found"}}`, false},
		{"wrong status", http.StatusForbidden, notFound, false},
		{"wrong code", http.StatusNotFound, `{"error":{"code":"forbidden","message":"Trigger not found"}}`, false},
		{"wrong case", http.StatusNotFound, `{"error":{"code":"not_found","message":"trigger not found"}}`, false},
		{"message suffix", http.StatusNotFound, `{"error":{"code":"not_found","message":"Trigger not found "}}`, false},
		{"untrusted message", http.StatusNotFound, `{"error":{"code":"not_found","message":"Trigger not found: fixture-body-secret"}}`, false},
		{"missing message", http.StatusNotFound, `{"error":{"code":"not_found"}}`, false},
		{"non-string message", http.StatusNotFound, `{"error":{"code":"not_found","message":42}}`, false},
		{"missing envelope", http.StatusNotFound, `{"code":"not_found","message":"Trigger not found"}`, false},
		{"plain text", http.StatusNotFound, "Trigger not found", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("ETag", `"fixture-header-secret"`)
				w.Header().Set("X-Request-ID", "fixture-token")
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			}))
			defer server.Close()

			client := fixtureClient(t, server, "")
			response, err := client.Do(context.Background(), hub.Request{
				Method:   http.MethodGet,
				Segments: []string{"projects", "fixture-project", "triggers", "fixture-trigger"},
			}, nil)
			var apiError *hub.APIError
			if !errors.As(err, &apiError) {
				t.Fatalf("want a structured Hub error, got %v", err)
			}
			if apiError.TriggerNotFound != tt.wantMatch {
				t.Fatalf("TriggerNotFound = %t, want %t", apiError.TriggerNotFound, tt.wantMatch)
			}
			if tt.name == "non-string message" && apiError.Code != "not_found" {
				t.Fatal("an unrecognized message must not discard the error code")
			}
			printed := fmt.Sprintf("%+v %#v %v", response, apiError, err)
			for _, secret := range []string{"fixture-header-secret", "fixture-body-secret", "fixture-token", "Trigger not found"} {
				if strings.Contains(printed, secret) {
					t.Fatal("response metadata or diagnostic contains a raw Hub value")
				}
			}
		})
	}
}
