package webhook_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/webhook"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const (
	projectID  = "f840081f-3a5b-4ee3-89d9-3331cbddd403"
	endpointID = "9be290bb-0c8b-49dd-acef-d777c9d4917f"
	collection = "/api/v1/projects/" + projectID + "/webhook-endpoints"
	item       = collection + "/" + endpointID
	typeName   = "scion_webhook_endpoint"
)

const endpointJSON = `{
  "id":"` + endpointID + `", "projectId":"` + projectID + `", "name":"events",
  "url":"https://unreachable.invalid/api/v1/hooks/` + endpointID + `",
  "auth":"hub_token","signatureMode":"scion_v1","maxBodyBytes":65536,
  "rateLimit":{"perSecond":4,"burst":12},"replayWindowSeconds":420,
  "status":"active","secretVersion":0,"configVersion":3,"receiveCount":5,"rejectCount":1,
  "createdAt":"2026-07-18T12:00:00Z","updatedAt":"2026-07-18T12:01:00Z"
}`

const callerJSON = `{"id":"05a443f3-4753-464c-934f-9f7d71248332","principalKind":"user","credentialKind":"uat","credentialScope":"project:` + projectID + `"}`

func TestEndpointCRUD(t *testing.T) {
	initial := strings.Replace(endpointJSON, `"name":"events"`, `"name":"events","description":"initial","allowProjectAgents":true,"routingHints":{"typePath":"/type","subjectPath":"/subject"}`, 1)
	updated := strings.ReplaceAll(initial, `"description":"initial","allowProjectAgents":true,"routingHints":{"typePath":"/type","subjectPath":"/subject"}`, `"routingHints":{"subjectPath":"/subject"}`)
	updated = strings.ReplaceAll(updated, `"rateLimit":{"perSecond":4,"burst":12},"replayWindowSeconds":420`, `"replayWindowSeconds":300`)
	updated = strings.ReplaceAll(updated, `"configVersion":3`, `"configVersion":4`)
	var phase atomic.Int32
	server, schema, _ := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/auth/me":
			_, _ = fmt.Fprint(w, callerJSON)
		case r.Method == http.MethodPost && r.URL.Path == collection && phase.CompareAndSwap(0, 1):
			requireJSONBody(t, r, `{
				"name":"events", "description":"initial", "auth":"hub_token", "allowProjectAgents":true,
				"signatureMode":"scion_v1", "maxBodyBytes":65536,
				"routingHints":{"typePath":"/type","subjectPath":"/subject"},
				"rateLimit":{"perSecond":4,"burst":12}, "replayWindowSeconds":420
			}`)
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprint(w, initial)
		case r.Method == http.MethodGet && r.URL.Path == item && phase.Load() == 1:
			_, _ = fmt.Fprint(w, initial)
		case r.Method == http.MethodPatch && r.URL.Path == item && phase.CompareAndSwap(1, 2):
			requireJSONBody(t, r, `{"description":"","allowProjectAgents":false,"routingHints":{"typePath":""},"rateLimit":{},"replayWindowSeconds":300}`)
			_, _ = fmt.Fprint(w, updated)
		case r.Method == http.MethodGet && r.URL.Path == item && phase.Load() == 2:
			_, _ = fmt.Fprint(w, updated)
		case r.Method == http.MethodDelete && r.URL.Path == item && phase.CompareAndSwap(2, 3):
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("Unexpected request at phase %d: %s %s", phase.Load(), r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	resourceSchema := schema.ResourceSchemas[typeName]
	empty := makeValue(t, resourceSchema, nil)
	fields := map[string]any{
		"project_id": projectID, "name": "events", "description": "initial",
		"allow_project_agents": true, "type_path": "/type", "subject_path": "/subject",
		"rate_per_second": 4, "rate_burst": 12, "replay_window_seconds": 420,
	}
	config := makeValue(t, resourceSchema, fields)
	created := planAndApply(t, server, empty, config, config, nil)
	refreshed, err := server.ReadResource(t.Context(), &tfprotov6.ReadResourceRequest{
		TypeName: typeName, CurrentState: created.NewState, Private: created.Private,
	})
	requireNoDiagnostics(t, err, refreshed.Diagnostics)
	fields = map[string]any{"project_id": projectID, "name": "events", "subject_path": "/subject"}
	config = makeValue(t, resourceSchema, fields)
	proposed := unpack(t, resourceSchema, refreshed.NewState)
	for _, field := range []string{"description", "allow_project_agents", "type_path", "rate_per_second", "rate_burst", "replay_window_seconds"} {
		proposed[field] = tftypes.NewValue(proposed[field].Type(), nil)
	}
	changed := planAndApply(t, server, refreshed.NewState, config, pack(t, resourceSchema, proposed), refreshed.Private)
	state := unpack(t, resourceSchema, changed.NewState)
	if !state["config_version"].Equal(tftypes.NewValue(tftypes.Number, 4)) {
		t.Errorf("Unexpected config version: %s", state["config_version"])
	}
	deleted := planAndApply(t, server, changed.NewState, config, empty, changed.Private)
	raw, err := deleted.NewState.Unmarshal(resourceSchema.ValueType())
	if err != nil || !raw.IsNull() || phase.Load() != 3 {
		t.Fatalf("Deletion did not clear state: %s, %v; phase %d", raw, err, phase.Load())
	}
}

func TestMissingEndpointRequiresCompleteProjectScope(t *testing.T) {
	for _, test := range []struct {
		name        string
		itemError   string
		list        string
		wantRemoval bool
	}{
		{"confirmed", "webhook endpoint not found", `{"endpoints":[],"totalCount":0}`, true},
		{"masked", "webhook endpoint not found", `{"scope":"caller","endpoints":[],"totalCount":0}`, false},
		{"incomplete", "webhook endpoint not found", `{"endpoints":[],"totalCount":1}`, false},
		{"gate", "route not found", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var missing atomic.Bool
			server, schema, _ := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("Unexpected mutation: %s %s", r.Method, r.URL.Path)
				}
				switch r.URL.Path {
				case item:
					if !missing.Load() {
						_, _ = fmt.Fprint(w, endpointJSON)
						return
					}
					w.WriteHeader(http.StatusNotFound)
					_, _ = fmt.Fprintf(w, `{"error":{"code":"not_found","message":%q}}`, test.itemError)
				case "/api/v1/auth/me":
					_, _ = fmt.Fprint(w, callerJSON)
				case strings.TrimSuffix(collection, "/webhook-endpoints"):
					_, _ = fmt.Fprintf(w, `{"id":%q}`, projectID)
				case collection:
					if test.list == "" {
						t.Error("Gate 404 must not be interpreted as item absence")
					}
					_, _ = fmt.Fprint(w, test.list)
				default:
					t.Errorf("Unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			imported, err := server.ImportResourceState(t.Context(), &tfprotov6.ImportResourceStateRequest{
				TypeName: typeName, ID: projectID + "/" + endpointID,
			})
			requireNoDiagnostics(t, err, imported.Diagnostics)
			prior := imported.ImportedResources[0]
			missing.Store(true)
			read, err := server.ReadResource(t.Context(), &tfprotov6.ReadResourceRequest{
				TypeName: typeName, CurrentState: prior.State, Private: prior.Private,
			})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := read.NewState.Unmarshal(schema.ResourceSchemas[typeName].ValueType())
			if err != nil {
				t.Fatal(err)
			}
			if test.wantRemoval {
				requireNoDiagnostics(t, nil, read.Diagnostics)
				if !raw.IsNull() {
					t.Fatal("Confirmed endpoint absence did not remove resource")
				}
				return
			}
			if raw.IsNull() || !hasError(read.Diagnostics) {
				t.Fatal("Ambiguous 404 must keep prior state and report an error")
			}
		})
	}
}

func TestHMACMetadataWithoutManagement(t *testing.T) {
	const extra = "unmodeled-fixture-value"
	hmac := strings.Replace(endpointJSON, `"auth":"hub_token","signatureMode":"scion_v1"`,
		`"auth":"hmac","signatureMode":"body_only","secret":"`+extra+`","defaultTrigger":{"token":"`+extra+`"}`, 1)
	hmac = strings.Replace(hmac, `"secretVersion":0`, `"secretVersion":2,"secretRotatedAt":"2026-07-18T12:01:00Z"`, 1)
	server, schema, _ := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == item:
			_, _ = fmt.Fprint(w, hmac)
		case r.Method == http.MethodGet && r.URL.Path == collection && r.URL.RawQuery == "":
			_, _ = fmt.Fprintf(w, `{"endpoints":[%s],"totalCount":2,"nextCursor":"page+/="}`, hmac)
		case r.Method == http.MethodGet && r.URL.Path == collection && r.URL.Query().Get("cursor") == "page+/=":
			_, _ = fmt.Fprintf(w, `{"endpoints":[%s],"totalCount":2}`, strings.ReplaceAll(endpointJSON, endpointID, "13729787-30aa-450c-96ad-fad4100ecc53"))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/auth/me":
			_, _ = fmt.Fprint(w, callerJSON)
		default:
			t.Errorf("Unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	for _, name := range []string{typeName, "scion_webhook_endpoints"} {
		dsSchema := schema.DataSourceSchemas[name]
		values := map[string]any{"project_id": projectID}
		if name == typeName {
			values["id"] = endpointID
		}
		response, err := server.ReadDataSource(t.Context(), &tfprotov6.ReadDataSourceRequest{
			TypeName: name, Config: makeValue(t, dsSchema, values),
		})
		requireNoDiagnostics(t, err, response.Diagnostics)
		state := unpack(t, dsSchema, response.State)
		if name != typeName {
			var rows []tftypes.Value
			if err := state["endpoints"].As(&rows); err != nil || len(rows) != 2 {
				t.Fatalf("Expected two rows across both pages, got %d: %v", len(rows), err)
			}
			if err := rows[1].As(&state); err != nil {
				t.Fatal(err)
			}
			if !state["id"].Equal(tftypes.NewValue(tftypes.String, endpointID)) {
				t.Fatal("Unexpected list ordering or missing HMAC endpoint")
			}
		}
		if !state["auth"].Equal(tftypes.NewValue(tftypes.String, "hmac")) ||
			!state["secret_version"].Equal(tftypes.NewValue(tftypes.Number, 2)) {
			t.Fatalf("Expected HMAC metadata for %s", name)
		}
		if state["secret"].Type() != nil || state["default_trigger"].Type() != nil ||
			strings.Contains(string(response.State.MsgPack), extra) || strings.Contains(string(response.State.JSON), extra) {
			t.Fatalf("%s exposed unmodeled sensitive response data", name)
		}
	}
	imported, err := server.ImportResourceState(t.Context(), &tfprotov6.ImportResourceStateRequest{
		TypeName: typeName, ID: projectID + "/" + endpointID,
	})
	if err != nil || !hasError(imported.Diagnostics) {
		t.Fatal("Import did not forbid HMAC endpoint ownership")
	}
	config := makeValue(t, schema.ResourceSchemas[typeName], map[string]any{"project_id": projectID, "name": "events", "auth": "hmac"})
	checked, err := server.ValidateResourceConfig(t.Context(), &tfprotov6.ValidateResourceConfigRequest{TypeName: typeName, Config: config})
	if err != nil || !hasError(checked.Diagnostics) {
		t.Fatal("Validation did not forbid HMAC creation")
	}
}

func planAndApply(t *testing.T, server tfprotov6.ProviderServer, prior, config, proposed *tfprotov6.DynamicValue, private []byte) *tfprotov6.ApplyResourceChangeResponse {
	t.Helper()
	plan, err := server.PlanResourceChange(t.Context(), &tfprotov6.PlanResourceChangeRequest{
		TypeName: typeName, PriorState: prior, ProposedNewState: proposed, Config: config, PriorPrivate: private,
	})
	requireNoDiagnostics(t, err, plan.Diagnostics)
	applied, err := server.ApplyResourceChange(t.Context(), &tfprotov6.ApplyResourceChangeRequest{
		TypeName: typeName, PriorState: prior, PlannedState: plan.PlannedState, Config: config, PlannedPrivate: plan.PlannedPrivate,
	})
	requireNoDiagnostics(t, err, applied.Diagnostics)
	return applied
}

func makeValue(t *testing.T, schema *tfprotov6.Schema, fields map[string]any) *tfprotov6.DynamicValue {
	t.Helper()
	if fields == nil {
		return pack(t, schema, nil)
	}
	values := make(map[string]tftypes.Value)
	for name, typ := range schema.ValueType().(tftypes.Object).AttributeTypes {
		values[name] = tftypes.NewValue(typ, fields[name])
	}
	return pack(t, schema, values)
}

func pack(t *testing.T, schema *tfprotov6.Schema, fields map[string]tftypes.Value) *tfprotov6.DynamicValue {
	t.Helper()
	var raw tftypes.Value
	if fields == nil {
		raw = tftypes.NewValue(schema.ValueType(), nil)
	} else {
		raw = tftypes.NewValue(schema.ValueType(), fields)
	}
	result, err := tfprotov6.NewDynamicValue(schema.ValueType(), raw)
	if err != nil {
		t.Fatal(err)
	}
	return &result
}

func requireJSONBody(t *testing.T, r *http.Request, literal string) {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Error(err)
		return
	}
	canonical := func(raw []byte) string {
		var decoded map[string]any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Error(err)
		}
		encoded, err := json.Marshal(decoded)
		if err != nil {
			t.Error(err)
		}
		return string(encoded)
	}
	if canonical(body) != canonical([]byte(literal)) {
		t.Errorf("%s request body = %s; want %s", r.Method, body, literal)
	}
}

func hasError(diagnostics []*tfprotov6.Diagnostic) bool {
	for _, diagnostic := range diagnostics {
		if diagnostic.Severity == tfprotov6.DiagnosticSeverityError {
			return true
		}
	}
	return false
}

func TestScopeImportReadsEndpointConfiguration(t *testing.T) {
	server, schema, _ := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == item:
			_, _ = fmt.Fprint(w, endpointJSON)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/auth/me":
			_, _ = fmt.Fprint(w, callerJSON)
		default:
			t.Errorf("Unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	resp, err := server.ImportResourceState(t.Context(), &tfprotov6.ImportResourceStateRequest{
		TypeName: typeName, ID: projectID + "/" + endpointID,
	})
	requireNoDiagnostics(t, err, resp.Diagnostics)
	if len(resp.ImportedResources) != 1 {
		t.Fatal("Import did not return one resource")
	}
	state := unpack(t, schema.ResourceSchemas[typeName], resp.ImportedResources[0].State)
	for field, want := range map[string]int64{
		"config_version": 3, "replay_window_seconds": 420, "rate_per_second": 4,
		"rate_burst": 12, "receive_count": 5,
	} {
		if !state[field].Equal(tftypes.NewValue(tftypes.Number, want)) {
			t.Errorf("%s = %s; want %d", field, state[field], want)
		}
	}
}

func unpack(t *testing.T, schema *tfprotov6.Schema, value *tfprotov6.DynamicValue) map[string]tftypes.Value {
	t.Helper()
	raw, err := value.Unmarshal(schema.ValueType())
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]tftypes.Value
	if err := raw.As(&fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

func requireNoDiagnostics(t *testing.T, err error, diagnostics []*tfprotov6.Diagnostic) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	for _, diagnostic := range diagnostics {
		if diagnostic.Severity == tfprotov6.DiagnosticSeverityError {
			t.Fatalf("%s: %s", diagnostic.Summary, diagnostic.Detail)
		}
	}
}

func newFixture(t *testing.T, handler http.HandlerFunc) (tfprotov6.ProviderServer, *tfprotov6.GetProviderSchemaResponse, *hub.Client) {
	t.Helper()
	fixture := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer local-fixture-value" || strings.Contains(r.URL.Path, "/hooks/") {
			t.Errorf("Invalid request to fixture: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		handler(w, r)
	}))
	t.Cleanup(fixture.Close)
	roots := x509.NewCertPool()
	roots.AddCert(fixture.Certificate())
	client, err := hub.NewWithRootCAs(fixture.URL, "local-fixture-value", roots)
	if err != nil {
		t.Fatal(err)
	}
	server := providerserver.NewProtocol6(fixtureProvider{client: client})()
	schema, err := server.GetProviderSchema(t.Context(), &tfprotov6.GetProviderSchemaRequest{})
	requireNoDiagnostics(t, err, schema.Diagnostics)
	config, err := tfprotov6.NewDynamicValue(schema.Provider.ValueType(), tftypes.NewValue(schema.Provider.ValueType(), map[string]tftypes.Value{}))
	if err != nil {
		t.Fatal(err)
	}
	configured, err := server.ConfigureProvider(t.Context(), &tfprotov6.ConfigureProviderRequest{Config: &config})
	requireNoDiagnostics(t, err, configured.Diagnostics)
	return server, schema, client
}

type fixtureProvider struct {
	client *hub.Client
}

func (fixtureProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
}

func (fixtureProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}

func (p fixtureProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	resp.ResourceData = p.client
	resp.DataSourceData = p.client
}

func (fixtureProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{webhook.NewResource}
}

func (fixtureProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{webhook.NewDataSource, webhook.NewListDataSource}
}
