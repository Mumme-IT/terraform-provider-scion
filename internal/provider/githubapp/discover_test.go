package githubapp_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/githubapp"
)

func TestDiscoverInstallationsIsExplicitAndReportsFailures(t *testing.T) {
	const route = "/api/v1/github-app/installations/discover"
	for _, test := range []struct {
		name        string
		status      int
		payload     string
		wantDetails []string
	}{
		{
			name:    "success",
			status:  http.StatusOK,
			payload: `{"installations":[{"installation_id":42,"account":"acme","repositories":["acme/repo"],"matched_projects":1}],"total":1}`,
		},
		{
			name:        "missing permission",
			status:      http.StatusForbidden,
			payload:     `{"message":"fixture-private-details"}`,
			wantDetails: []string{"403", "hub.github_app.update"},
		},
		{
			name:        "rate limited",
			status:      http.StatusTooManyRequests,
			payload:     `{"message":"fixture-private-details"}`,
			wantDetails: []string{"429", "retry after 12s"},
		},
		{
			name:        "potential partial update",
			status:      http.StatusBadGateway,
			payload:     `{"message":"fixture-private-details"}`,
			wantDetails: []string{"502", "may have made changes"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			server := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				assertActionRequest(t, r, route)
				w.Header().Set("Retry-After", "12")
				w.WriteHeader(test.status)
				fmt.Fprint(w, test.payload)
			})
			operation := configureAction(t, fixtureClient(t, server, fixtureToken), githubapp.NewDiscoverInstallationsAction(), "scion_github_installations_discover")
			if got := calls.Load(); got != 0 {
				t.Fatalf("configuration triggered %d requests", got)
			}
			response, progress := invokeAction(t, operation)
			if got := calls.Load(); got != 1 {
				t.Fatalf("invocation sent %d requests; want 1", got)
			}
			if len(test.wantDetails) == 0 {
				if len(response.Diagnostics) != 0 || len(progress) != 1 || !strings.Contains(progress[0], "1 installation") {
					t.Fatalf("unexpected result: diagnostics %v, progress %v", response.Diagnostics, progress)
				}
				return
			}
			if errors := response.Diagnostics.Errors(); len(errors) != 1 || len(progress) != 0 {
				t.Fatalf("expected one error and no progress: diagnostics %v, progress %v", response.Diagnostics, progress)
			}
			detail := response.Diagnostics.Errors()[0].Detail()
			for _, text := range test.wantDetails {
				if !strings.Contains(detail, text) {
					t.Errorf("error %q did not contain %q", detail, text)
				}
			}
			if strings.Contains(detail, "fixture-private-details") {
				t.Errorf("error exposed the raw Hub message: %q", detail)
			}
		})
	}
}
