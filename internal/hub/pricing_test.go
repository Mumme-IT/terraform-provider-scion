package hub_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

func TestPricingIfMatchIsLimitedToIndividualMutations(t *testing.T) {
	const id = "4f348b73-74df-4273-9c91-41da441d5407"
	at := time.Date(2026, 4, 4, 11, 0, 0, 123456000, time.FixedZone("one", 3600))
	item := []string{"admin", "pricing", "aliases", id}
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if got := r.Header.Get("If-Match"); got != `"2026-04-04T10:00:00.123456Z"` {
			t.Errorf("If-Match = %q", got)
		}
		w.Header().Set("ETag", `"2026-04-04T10:00:00.123457Z"`)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	client := fixtureClient(t, server, "")
	resp, err := client.Do(context.Background(), hub.Request{Method: http.MethodPut, Segments: item, PricingIfMatch: &at}, nil)
	if err != nil || resp.ETag != nil || resp.PricingETag == nil || !resp.PricingETag.Equal(at.Add(time.Microsecond)) {
		t.Fatalf("PUT: response %#v, error %v", resp, err)
	}
	submicrosecond := at.Add(time.Nanosecond)
	for _, invalid := range []hub.Request{
		{Method: http.MethodPost, Segments: item[:3], PricingIfMatch: &at},
		{Method: http.MethodPut, Segments: item[:3], PricingIfMatch: &at},
		{Method: http.MethodDelete, Segments: []string{"admin", "limits", id}, PricingIfMatch: &at},
		{Method: http.MethodGet, Segments: item, PricingIfMatch: &at},
		{Method: http.MethodDelete, Segments: item, PricingIfMatch: &submicrosecond},
		{Method: http.MethodDelete, Segments: []string{"admin", "pricing", "aliases", "bad/id"}, PricingIfMatch: &at},
	} {
		if _, err := client.Do(context.Background(), invalid, nil); err == nil {
			t.Errorf("accepted invalid %s request", invalid.Method)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("HTTP calls = %d, want 1", got)
	}
}

func TestPricingNotFoundClassificationUsesOnlyExactPinnedSignatures(t *testing.T) {
	id := "4f348b73-74df-4273-9c91-41da441d5407"
	for _, test := range []struct {
		kind, message string
		match         bool
	}{
		{"aliases", "Pricing Alias not found", true},
		{"overrides", "Pricing Override not found", true},
		{"aliases", "Pricing Override not found", false},
		{"overrides", "route not found", false},
	} {
		t.Run(test.message+"/"+test.kind, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"` + test.message + `","details":"must not escape"}}`))
			}))
			defer server.Close()
			client := fixtureClient(t, server, "")
			_, err := client.Do(context.Background(), hub.Request{Method: http.MethodGet, Segments: []string{"admin", "pricing", test.kind, id}}, nil)
			var apiErr *hub.APIError
			if !errors.As(err, &apiErr) || apiErr.PricingItemNotFound != test.match || err.Error() != "Hub GET request failed: HTTP 404 (not_found)" {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
