package provider

import (
	"context"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func TestProviderSchema(t *testing.T) {
	ctx := context.Background()
	p := New("fixture")()

	var metadata provider.MetadataResponse
	p.Metadata(ctx, provider.MetadataRequest{}, &metadata)
	if metadata.TypeName != "scion" || metadata.Version != "fixture" {
		t.Fatalf("unexpected metadata: %+v", metadata)
	}

	var schema provider.SchemaResponse
	p.Schema(ctx, provider.SchemaRequest{}, &schema)
	endpoint, token := schema.Schema.Attributes["endpoint"], schema.Schema.Attributes["token"]
	if schema.Diagnostics.HasError() || len(schema.Schema.Attributes) != 2 || endpoint == nil || token == nil ||
		!endpoint.IsOptional() || endpoint.IsSensitive() || !token.IsOptional() || !token.IsSensitive() {
		t.Fatalf("unexpected provider schema: %+v", schema)
	}
	if _, ok := p.(provider.ProviderWithActions); !ok {
		t.Fatal("provider does not support Actions registration")
	}
}

func TestConfigure(t *testing.T) {
	for _, mode := range []string{"environment", "explicit"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("SCION_ENDPOINT", "http://invalid-env.invalid")
			t.Setenv("SCION_TOKEN", "wrong-env-token")

			var requests atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.URL.Path != "/prefix/api/v1/items" || r.Header.Get("Authorization") != "Bearer configure-test-token" {
					t.Error("configured request has the wrong path or token")
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()
			roots := x509.NewCertPool()
			roots.AddCert(server.Certificate())
			p := &scionProvider{newClient: func(endpoint, token string) (*hub.Client, error) {
				return hub.NewWithRootCAs(endpoint, token, roots)
			}}

			endpoint := server.URL + "/prefix/api/v1"
			var req provider.ConfigureRequest
			if mode == "explicit" {
				req = configureRequest(t, p, endpoint, "configure-test-token")
			} else {
				t.Setenv("SCION_ENDPOINT", endpoint)
				t.Setenv("SCION_TOKEN", "configure-test-token")
				req = configureRequest(t, p, nil, nil)
			}
			var resp provider.ConfigureResponse
			p.Configure(context.Background(), req, &resp)
			if resp.Diagnostics.HasError() {
				t.Fatal(resp.Diagnostics)
			}
			client, ok := resp.DataSourceData.(*hub.Client)
			if !ok || resp.ResourceData != client || resp.ActionData != client {
				t.Fatal("data sources, resources and actions need the configured Hub client")
			}
			if requests.Load() != 0 {
				t.Fatal("Configure probed the Hub")
			}
			_, err := client.Do(context.Background(), hub.Request{Method: http.MethodGet, Segments: []string{"items"}}, nil)
			if err != nil || requests.Load() != 1 {
				t.Fatalf("configured client did not make one successful request: %v", err)
			}
		})
	}
}

func TestConfigureDiagnostics(t *testing.T) {
	t.Setenv("SCION_ENDPOINT", "https://example.test")
	t.Setenv("SCION_TOKEN", "env-test-token")
	p := New("fixture")()
	for _, tc := range []struct {
		name        string
		endpoint    any
		token       any
		tokenEnv    string
		wantMessage string
	}{
		{"missing token", nil, nil, "", "SCION_TOKEN"},
		{"invalid endpoint", "https://fixture-secret@example.test", nil, "env-test-token", "absolute HTTPS"},
		{"invalid token", nil, "Bearer fixture-secret", "env-test-token", "without the Bearer prefix"},
		{"unknown endpoint", tftypes.UnknownValue, nil, "env-test-token", "known"},
		{"unknown token", nil, tftypes.UnknownValue, "env-test-token", "known"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SCION_TOKEN", tc.tokenEnv)
			req := configureRequest(t, p, tc.endpoint, tc.token)
			var resp provider.ConfigureResponse
			p.Configure(context.Background(), req, &resp)
			if len(resp.Diagnostics) != 1 || !resp.Diagnostics.HasError() || resp.DataSourceData != nil {
				t.Fatal("expected a configuration error and no client")
			}
			message := resp.Diagnostics[0].Detail()
			if !strings.Contains(message, tc.wantMessage) || strings.Contains(message, "fixture-secret") {
				t.Fatal("configuration error lacks guidance or contains a credential")
			}
		})
	}
}

func configureRequest(t *testing.T, p provider.Provider, endpoint, token any) provider.ConfigureRequest {
	t.Helper()
	ctx := context.Background()
	var schema provider.SchemaResponse
	p.Schema(ctx, provider.SchemaRequest{}, &schema)
	return provider.ConfigureRequest{
		Config: tfsdk.Config{
			Schema: schema.Schema,
			Raw: tftypes.NewValue(schema.Schema.Type().TerraformType(ctx), map[string]tftypes.Value{
				"endpoint": tftypes.NewValue(tftypes.String, endpoint),
				"token":    tftypes.NewValue(tftypes.String, token),
			}),
		},
	}
}
