package githubapp_test

import (
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/githubapp"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const fixtureToken = "scion-github-app-fixture-token"

func TestExistingInstallationRemainsOperatorManaged(t *testing.T) {
	const route = "/api/v1/github-app/installations"
	// Scion 8333e761 returns HTTP 201 and echoes the operator's input even
	// when the store's ON CONFLICT DO NOTHING leaves the existing row intact.
	const stored = `{"installation_id":42,"account_login":"acme","account_type":"Organization","app_id":19,"repositories":["acme/existing"],"status":"suspended","created_at":"2026-10-01T10:00:00Z","updated_at":"2026-10-02T10:00:00Z"}`
	server := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.RequestURI() == route+"/42" && r.Header.Get("Authorization") == "Bearer "+fixtureToken:
			fmt.Fprint(w, stored)
		case r.Method == http.MethodPost && r.URL.RequestURI() == route && r.Header.Get("Authorization") == "Bearer operator":
			var submitted json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&submitted); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			w.Write(submitted)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	client := fixtureClient(t, server, fixtureToken)
	input := map[string]any{"installation_id": int64(42)}
	read := func() tfsdk.State {
		t.Helper()
		result := readDataSource(t, client, githubapp.NewInstallationDataSource(), "scion_github_installation", input)
		if result.Diagnostics.HasError() {
			t.Fatalf("read installation: %v", result.Diagnostics)
		}
		if !attribute(t, result.State.Raw, "installation_id").Equal(tftypes.NewValue(tftypes.Number, 42)) {
			t.Fatal("installation_id is not 42")
		}
		var status string
		assertValue(t, result.State.Raw, "status", &status)
		var repos []tftypes.Value
		assertValue(t, result.State.Raw, "repositories", &repos)
		if status != "suspended" || len(repos) != 1 || !repos[0].Equal(tftypes.NewValue(tftypes.String, "acme/existing")) {
			t.Fatalf("unexpected installation: %q %v", status, repos)
		}
		return result.State
	}
	before := read()

	// This is an operator request against the fixture, not a provider operation.
	operator := fixtureClient(t, server, "operator")
	var echo struct {
		Status string `json:"status"`
	}
	response, err := operator.Do(t.Context(), hub.Request{
		Method:   http.MethodPost,
		Segments: []string{"github-app", "installations"},
		Body:     json.RawMessage(`{"installation_id":42,"account_login":"acme","status":"active","repositories":["acme/other"]}`),
	}, &echo)
	if err != nil || response.StatusCode != http.StatusCreated || echo.Status != "active" {
		t.Fatalf("operator POST: HTTP %d, status %q, error %v", response.StatusCode, echo.Status, err)
	}
	if after := read(); !before.Raw.Equal(after.Raw) {
		t.Fatalf("existing installation changed: %s", after.Raw)
	}
}

func fixture(t *testing.T, handler func(http.ResponseWriter, *http.Request)) *httptest.Server {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(handler))
	t.Cleanup(server.Close)
	return server
}

func fixtureClient(t *testing.T, server *httptest.Server, token string) *hub.Client {
	t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL, token, roots)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func readDataSource(t *testing.T, client *hub.Client, source datasource.DataSource, name string, input map[string]any) datasource.ReadResponse {
	t.Helper()
	ctx := t.Context()
	var metadata datasource.MetadataResponse
	source.Metadata(ctx, datasource.MetadataRequest{ProviderTypeName: "scion"}, &metadata)
	if metadata.TypeName != name {
		t.Fatalf("data source name = %q; want %q", metadata.TypeName, name)
	}
	var configured datasource.ConfigureResponse
	source.(datasource.DataSourceWithConfigure).Configure(ctx, datasource.ConfigureRequest{ProviderData: client}, &configured)
	if configured.Diagnostics.HasError() {
		t.Fatalf("configure data source: %v", configured.Diagnostics)
	}
	var schema datasource.SchemaResponse
	source.Schema(ctx, datasource.SchemaRequest{}, &schema)
	typ := schema.Schema.Type().TerraformType(ctx).(tftypes.Object)
	values := make(map[string]tftypes.Value, len(typ.AttributeTypes))
	for key, elementType := range typ.AttributeTypes {
		values[key] = tftypes.NewValue(elementType, input[key])
	}
	req := datasource.ReadRequest{Config: tfsdk.Config{Schema: schema.Schema, Raw: tftypes.NewValue(typ, values)}}
	resp := datasource.ReadResponse{State: tfsdk.State{Schema: schema.Schema}}
	source.Read(ctx, req, &resp)
	return resp
}

func assertValue(t *testing.T, state tftypes.Value, key string, target any) {
	t.Helper()
	if err := attribute(t, state, key).As(target); err != nil {
		t.Fatalf("attribute %s: %v", key, err)
	}
}

func attribute(t *testing.T, state tftypes.Value, key string) tftypes.Value {
	t.Helper()
	var fields map[string]tftypes.Value
	if err := state.As(&fields); err != nil {
		t.Fatal(err)
	}
	value, ok := fields[key]
	if !ok {
		t.Fatalf("missing attribute %s", key)
	}
	return value
}
