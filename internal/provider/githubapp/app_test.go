package githubapp_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/githubapp"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func TestAppMetadataContainsStatusWithoutCredentials(t *testing.T) {
	server := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/v1/github-app" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"app_id":19,"configured":true,"webhooks_enabled":true,"has_private_key":true,"private_key_source":"secret","has_webhook_secret":true,"private_key":"key-material","webhook_secret":"secret-material","api_base_url":"https://operator:password-material@example.test/api/v3?token=query-material","installation_url":"https://example.test/apps/example/installations/new","rate_limit":{"limit":5000,"remaining":4000,"used":1000,"reset":"2026-10-02T10:00:00Z"},"triggers":{"ready":false,"webhooks_enabled":true,"has_webhook_secret":true,"app_slug":"example","missing_events":["issues"],"missing_permissions":["pull_requests"],"checked_at":"2026-10-02T09:00:00Z","error":"upstream-material"}}`)
	})
	result := readDataSource(t, fixtureClient(t, server, fixtureToken), githubapp.NewAppDataSource(), "scion_github_app", nil)
	if result.Diagnostics.HasError() {
		t.Fatalf("read app metadata: %v", result.Diagnostics)
	}
	state := result.State.Raw
	if !attribute(t, state, "has_private_key").Equal(tftypes.NewValue(tftypes.Bool, true)) ||
		!attribute(t, state, "has_webhook_secret").Equal(tftypes.NewValue(tftypes.Bool, true)) ||
		!attribute(t, state, "private_key_source").Equal(tftypes.NewValue(tftypes.String, "secret")) ||
		!attribute(t, state, "api_base_url").Equal(tftypes.NewValue(tftypes.String, "https://example.test/api/v3")) ||
		!attribute(t, attribute(t, state, "triggers"), "ready").Equal(tftypes.NewValue(tftypes.Bool, false)) ||
		!attribute(t, attribute(t, state, "rate_limit"), "remaining").Equal(tftypes.NewValue(tftypes.Number, 4000)) {
		t.Fatal("app status does not match Hub metadata")
	}
	if strings.Contains(state.String(), "-material") || strings.Contains(fmt.Sprint(result.Diagnostics), "-material") {
		t.Fatal("app read returned credential material")
	}
}

func TestAppMetadataWhenUnconfigured(t *testing.T) {
	server := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/v1/github-app" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		fmt.Fprint(w, `{"app_id":0,"configured":false,"webhooks_enabled":false,"has_private_key":false,"has_webhook_secret":false}`)
	})
	result := readDataSource(t, fixtureClient(t, server, fixtureToken), githubapp.NewAppDataSource(), "scion_github_app", nil)
	if len(result.Diagnostics) != 0 {
		t.Fatalf("read unconfigured app metadata: %v", result.Diagnostics)
	}
	state := result.State.Raw
	if !attribute(t, state, "app_id").Equal(tftypes.NewValue(tftypes.Number, 0)) ||
		!attribute(t, state, "configured").Equal(tftypes.NewValue(tftypes.Bool, false)) ||
		!attribute(t, state, "triggers").IsNull() ||
		!attribute(t, state, "rate_limit").IsNull() {
		t.Fatalf("unexpected unconfigured app status: %s", state)
	}
}
