package health_test

import (
	"crypto/x509"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/health"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const (
	fixtureToken = "fixture-token"
	marker       = "fixture-private-marker"
)

type reply struct {
	path, authorization string
	status              int
	body                string
	location            string
}

func TestHubReadinessSeparatesLivenessFromReadiness(t *testing.T) {
	runRead(t, health.NewHubReadinessDataSource(), "scion_hub_readiness", []reply{
		{path: "/scion%20test/healthz", status: 200, body: `{"status":"unhealthy","hub_id":"` + marker + `","checks":{"database":"unhealthy"}}`},
		{path: "/scion%20test/readyz", status: 503, body: `{"status":"not_ready","reason":"database not available"}`},
	}, map[string]any{
		"live": true, "health_status": "unhealthy",
		"ready": false, "readiness_status": "not_ready", "readiness_reason": "database_unavailable", "readiness_degraded": false,
	}, "")
}

func TestHubReadinessReportsDegradedReadinessWithoutCheckNames(t *testing.T) {
	runRead(t, health.NewHubReadinessDataSource(), "scion_hub_readiness", []reply{
		{path: "/scion%20test/healthz", status: 200, body: `{"status":"healthy"}`},
		{path: "/scion%20test/readyz", status: 200, body: `{"status":"ready","degraded":["message_policy_gate_unavailable"]}`},
	}, map[string]any{
		"live": true, "health_status": "healthy",
		"ready": true, "readiness_status": "ready", "readiness_reason": nil, "readiness_degraded": true,
	}, "")
}

func TestHubReadinessDoesNotExposeUnknownReasons(t *testing.T) {
	runRead(t, health.NewHubReadinessDataSource(), "scion_hub_readiness", []reply{
		{path: "/scion%20test/healthz", status: 200, body: `{"status":"degraded"}`},
		{path: "/scion%20test/readyz", status: 503, body: `{"status":"not_ready","reason":"` + marker + `"}`},
	}, map[string]any{
		"live": true, "health_status": "degraded",
		"ready": false, "readiness_status": "not_ready", "readiness_reason": "unknown", "readiness_degraded": false,
	}, "")
}

func TestHubReadinessDoesNotTreatProxyErrorsAsNotReady(t *testing.T) {
	runRead(t, health.NewHubReadinessDataSource(), "scion_hub_readiness", []reply{
		{path: "/scion%20test/healthz", status: 200, body: `{"status":"healthy"}`},
		{path: "/scion%20test/readyz", status: 503, body: "<html>" + marker + "</html>"},
	}, nil, "readiness: Hub returned an invalid")
}

func TestOIDCDiscoveryMissingWithNoKeyManager(t *testing.T) {
	runRead(t, health.NewOIDCDiscoveryDataSource(), "scion_oidc_discovery", []reply{
		{path: "/scion%20test/.well-known/openid-configuration", status: 404, body: "404 page not found"},
	}, map[string]any{"available": false, "rs256_supported": nil}, "")
}

func TestOIDCDiscoveryDoesNotFollowDocumentLinks(t *testing.T) {
	runRead(t, health.NewOIDCDiscoveryDataSource(), "scion_oidc_discovery", []reply{
		{path: "/scion%20test/.well-known/openid-configuration", status: 200, body: `{
			"issuer":"https://unused.invalid/` + marker + `",
			"jwks_uri":"/.well-known/jwks.json",
			"token_endpoint":"/api/v1/agent/identity-token",
			"id_token_signing_alg_values_supported":["RS256","` + marker + `"]
		}`},
	}, map[string]any{"available": true, "rs256_supported": true}, "")
}

func TestOIDCDiscoveryRejectsNonDiscoveryJSON(t *testing.T) {
	runRead(t, health.NewOIDCDiscoveryDataSource(), "scion_oidc_discovery", []reply{
		{path: "/scion%20test/.well-known/openid-configuration", status: 200, body: `{"status":"` + marker + `"}`},
	}, nil, "the OIDC discovery response does not report signing algorithms")
}

func TestPublicSettingsDoesNotExposeContentOrDefaults(t *testing.T) {
	runRead(t, health.NewPublicSettingsDataSource(), "scion_public_settings", []reply{
		{path: "/scion%20test/api/v1/settings/public", status: 200, body: `{
			"telemetryEnabled":true, "autoExposePortsEnabled":false, "agentSecretsUserScopeOnly":true,
			"nativeChatEnabled":true, "uploads":{"maxAttachmentSize":1024},
			"defaultRuntimeBroker":"` + marker + `", "branding":{"name":"` + marker + `"}
		}`},
	}, map[string]any{
		"telemetry_enabled": true, "auto_expose_ports_enabled": false, "agent_secrets_user_scope_only": true,
	}, "")
}

func TestAdminHealthUsesProtectedSummary(t *testing.T) {
	runRead(t, health.NewAdminHealthDataSource(), "scion_admin_health", []reply{
		{path: "/scion%20test/api/v1/admin/health/summary", authorization: "Bearer " + fixtureToken, status: 200, body: `{
			"status":"degraded", "hub":{"status":"unknown","instance_id":"` + marker + `"},
			"attention":[{"detail":"` + marker + `"}],
			"runtime_brokers":{"brokers":[{"id":"` + marker + `"}]},
			"integrations":[{"name":"` + marker + `"}],
			"links":{"monitoring_dashboard":"https://unused.invalid/` + marker + `"}
		}`},
	}, map[string]any{"status": "degraded", "hub_status": "unknown"}, "")
}

func TestAdminHealthDoesNotFallBackOnDeniedAccess(t *testing.T) {
	runRead(t, health.NewAdminHealthDataSource(), "scion_admin_health", []reply{
		{path: "/scion%20test/api/v1/admin/health/summary", authorization: "Bearer " + fixtureToken, status: 403, body: `{
			"error":{"code":"fixture_private_code","message":"` + marker + `","requestId":"` + marker + `"}
		}`},
	}, nil, "HTTP 403")
}

func TestAdminHealthDoesNotInterpretServiceUnavailableAsReadiness(t *testing.T) {
	runRead(t, health.NewAdminHealthDataSource(), "scion_admin_health", []reply{
		{
			path:          "/scion%20test/api/v1/admin/health/summary",
			authorization: "Bearer " + fixtureToken,
			status:        503,
			body:          `{"status":"not_ready","reason":"database not available"}`,
		},
	}, nil, "HTTP 503")
}

func TestDiagnosticReadNeverRequestsExcludedRoutes(t *testing.T) {
	for _, path := range []string{
		"/api/v1/chat/conversations/fixture",
		"/api/v1/chat/attachments/fixture",
		"/events",
		"/api/v1/system/identity",
		"/api/v1/conduit",
		"/api/v1/conduit/grant-keys",
		"/api/v1/artifacts/view/fixture",
		"/github-app/setup",
		"/api/v1/webhooks/github",
		"/api/v1/agent/identity-token",
		"/api/v1/agent/gcp-token",
		"/api/v1/hooks/fixture",
	} {
		t.Run(strings.TrimPrefix(path, "/"), func(t *testing.T) {
			runRead(t, health.NewAdminHealthDataSource(), "scion_admin_health", []reply{
				{
					path:          "/scion%20test/api/v1/admin/health/summary",
					authorization: "Bearer " + fixtureToken,
					status:        http.StatusTemporaryRedirect,
					location:      "/scion%20test" + path,
				},
			}, nil, "HTTP 307: redirect refused")
		})
	}
}

func runRead(t *testing.T, ds datasource.DataSource, typeName string, replies []reply, want map[string]any, errorDetail string) {
	t.Helper()
	ctx := t.Context()
	var count atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		index := int(count.Add(1)) - 1
		if index >= len(replies) {
			t.Error("unexpected request outside the fixture allowlist")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		expected := replies[index]
		if r.Method != http.MethodGet || r.RequestURI != expected.path || r.ContentLength != 0 ||
			r.Header.Get("Authorization") != expected.authorization || r.Header.Get("Accept") != "application/json" {
			t.Errorf("request %d differs from fixture allowlist", index+1)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-ID", marker)
		if expected.location != "" {
			w.Header().Set("Location", expected.location)
		}
		w.WriteHeader(expected.status)
		fmt.Fprint(w, expected.body)
	}))
	defer server.Close()

	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL+"/scion%20test/api/v1/", fixtureToken, roots)
	if err != nil {
		t.Fatal(err)
	}
	var metadata datasource.MetadataResponse
	ds.Metadata(ctx, datasource.MetadataRequest{ProviderTypeName: "scion"}, &metadata)
	if metadata.TypeName != typeName {
		t.Fatalf("data source type = %q, want %q", metadata.TypeName, typeName)
	}
	var config datasource.ConfigureResponse
	ds.(datasource.DataSourceWithConfigure).Configure(ctx, datasource.ConfigureRequest{ProviderData: client}, &config)
	if config.Diagnostics.HasError() || count.Load() != 0 {
		t.Fatal("data source configuration failed or made a request")
	}
	var schema datasource.SchemaResponse
	ds.Schema(ctx, datasource.SchemaRequest{}, &schema)
	if schema.Diagnostics.HasError() {
		t.Fatal("data source schema failed")
	}
	resp := datasource.ReadResponse{State: tfsdk.State{Schema: schema.Schema}}
	ds.Read(ctx, datasource.ReadRequest{}, &resp)
	if got := int(count.Load()); got != len(replies) {
		t.Errorf("request count = %d, want %d", got, len(replies))
	}
	if errorDetail != "" {
		if len(resp.Diagnostics) != 1 || !resp.Diagnostics.HasError() ||
			!strings.Contains(resp.Diagnostics[0].Detail(), errorDetail) ||
			strings.Contains(resp.Diagnostics[0].Detail(), marker) ||
			strings.Contains(resp.Diagnostics[0].Detail(), "fixture_private_code") ||
			strings.Contains(resp.Diagnostics[0].Detail(), fixtureToken) ||
			!resp.State.Raw.IsNull() {
			t.Fatal("expected a safe read error and no state")
		}
		return
	}
	if resp.Diagnostics.HasError() {
		t.Fatalf("unexpected read diagnostics: %v", resp.Diagnostics)
	}
	if len(schema.Schema.Attributes) != len(want) || len(schema.Schema.Blocks) != 0 {
		t.Fatal("schema contains fields outside the allowlist")
	}
	fields := make(map[string]tftypes.Value, len(want))
	for name, value := range want {
		attribute := schema.Schema.Attributes[name]
		if attribute == nil || !attribute.IsComputed() || attribute.IsRequired() || attribute.IsOptional() {
			t.Fatalf("attribute %s is missing or configurable", name)
		}
		kind := attribute.GetType().TerraformType(ctx)
		if kind.Equal(tftypes.List{ElementType: tftypes.String}) {
			list, ok := value.([]string)
			if !ok {
				t.Fatalf("attribute %s unexpectedly contains a list", name)
			}
			elements := make([]tftypes.Value, len(list))
			for index, element := range list {
				elements[index] = tftypes.NewValue(tftypes.String, element)
			}
			value = elements
		} else if !kind.Equal(tftypes.String) && !kind.Equal(tftypes.Bool) {
			t.Fatalf("attribute %s has an unexpected type", name)
		}
		fields[name] = tftypes.NewValue(kind, value)
	}
	if !resp.State.Raw.Equal(tftypes.NewValue(schema.Schema.Type().TerraformType(ctx), fields)) {
		t.Fatal("state differs from the allowlisted values")
	}
}
