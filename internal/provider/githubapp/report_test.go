package githubapp_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/githubapp"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func TestAssociationReportDisclosesTruncationAndRateLimit(t *testing.T) {
	var calls atomic.Int32
	server := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/v1/github-app/installations/association-report" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if calls.Add(1) == 1 {
			fmt.Fprint(w, `{"associations":[{"project_id":"project-1","project_name":"review","git_remote":"https://operator:remote-secret@github.com/acme/demo.git?token=query-secret","installation_id":42,"authorized":false,"write_allowed":false,"extra_repos_count":1,"error_code":"association_check_failed","reason":"upstream-secret"}],"total":1,"unauthorized":1,"generated_at":"2026-10-02T10:00:00Z","truncated":true}`)
			return
		}
		w.Header().Set("Retry-After", "17")
		w.Header().Set("X-Request-ID", "report-test")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"code":"rate_limited","message":"error-secret"}}`)
	})
	client := fixtureClient(t, server, fixtureToken)
	read := func() (bool, string) {
		t.Helper()
		result := readDataSource(t, client, githubapp.NewInstallationReportDataSource(), "scion_github_installation_report", nil)
		var details strings.Builder
		for _, diagnostic := range result.Diagnostics {
			fmt.Fprintln(&details, diagnostic.Summary(), diagnostic.Detail())
		}
		if !result.Diagnostics.HasError() {
			if !attribute(t, result.State.Raw, "truncated").Equal(tftypes.NewValue(tftypes.Bool, true)) {
				t.Fatal("truncated report presented as complete")
			}
			var entries []tftypes.Value
			assertValue(t, result.State.Raw, "associations", &entries)
			if len(entries) != 1 || !attribute(t, entries[0], "git_remote").Equal(tftypes.NewValue(tftypes.String, "https://github.com/acme/demo.git")) ||
				!attribute(t, entries[0], "error_code").Equal(tftypes.NewValue(tftypes.String, "association_check_failed")) {
				t.Fatal("missing sanitized association")
			}
			if strings.Contains(result.State.Raw.String(), "-secret") {
				t.Fatal("report persisted secret material")
			}
		}
		return result.Diagnostics.HasError(), details.String()
	}
	if failed, diagnostics := read(); failed || !strings.Contains(diagnostics, "truncated") {
		t.Fatalf("want truncation warning: %q", diagnostics)
	}
	if failed, diagnostics := read(); !failed || !strings.Contains(diagnostics, "HTTP 429 (rate_limited)") ||
		!strings.Contains(diagnostics, "retry after 17s") || !strings.Contains(diagnostics, "report-test") || strings.Contains(diagnostics, "error-secret") {
		t.Fatalf("want sanitized rate limit with Retry-After: %q", diagnostics)
	}
	if calls.Load() != 2 {
		t.Fatalf("got %d requests; want two GETs", calls.Load())
	}
}
