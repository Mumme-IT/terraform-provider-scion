package hub_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

func TestEntitlementIfMatchRejectsUnsupportedRequests(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unsupported precondition reached %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	client := fixtureClient(t, server, "")
	const id = "4f348b73-74df-4273-9c91-41da441d5407"
	at := time.Date(2026, 4, 4, 10, 0, 0, 123456000, time.UTC)
	item := []string{"admin", "entitlements", id}
	submicrosecond := at.Add(time.Nanosecond)
	for _, invalid := range []hub.Request{
		{Method: http.MethodDelete, Segments: item, EntitlementIfMatch: &at},
		{Method: http.MethodGet, Segments: item, EntitlementIfMatch: &at},
		{Method: http.MethodPut, Segments: item[:2], EntitlementIfMatch: &at},
		{Method: http.MethodPut, Segments: []string{"admin", "limits", id}, EntitlementIfMatch: &at},
		{Method: http.MethodPut, Segments: []string{"admin", "entitlements", "bad/id"}, EntitlementIfMatch: &at},
		{Method: http.MethodPut, Segments: item, Query: url.Values{"extra": {"value"}}, EntitlementIfMatch: &at},
		{Method: http.MethodPut, Segments: item, EntitlementIfMatch: &submicrosecond},
	} {
		if resp, err := client.Do(t.Context(), invalid, nil); err == nil || resp.StatusCode != 0 {
			t.Errorf("accepted unsupported %s precondition: response %+v, error %v", invalid.Method, resp, err)
		}
	}
}
