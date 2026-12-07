package startsettings_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/startsettings"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const (
	listType      = "scion_pre_start_hooks"
	itemType      = "scion_pre_start_hook"
	hookID        = "a0000000-0000-4000-8000-000000000001"
	secondHookID  = "a0000000-0000-4000-8000-000000000002"
	projectID     = "b0000000-0000-4000-8000-000000000001"
	fixtureBearer = "local-contract-fixture"
	hubHook       = `{"id":"` + hookID + `","scope":"hub","projectId":"","name":"Build","slug":"build","status":"active","script":""}`
	projectHook   = `{"id":"` + hookID + `","scope":"project","projectId":"` + projectID + `","name":"Local build","slug":"build","status":"archived","script":"fixture-script-content","description":"fixture-description","createdBy":"fixture-author","token":"` + fixtureBearer + `"}`
)

func TestPreStartHookMetadataSeparatesScopes(t *testing.T) {
	const hubPath = "/hub-prefix/api/v1/pre-start-hooks"
	const projectPath = "/hub-prefix/api/v1/projects/" + projectID + "/pre-start-hooks"
	for _, tt := range []struct {
		name, source, route, body, wantName, wantStatus string
		config                                          map[string]string
	}{
		{
			"hub list", listType, hubPath, `{"hooks":[` + hubHook + `]}`, "Build", "active",
			map[string]string{"scope": "hub"},
		},
		{
			"project list", listType, projectPath, `{"hooks":[` + projectHook + `]}`, "Local build", "archived",
			map[string]string{"scope": "project", "project_id": projectID},
		},
		{
			"hub item", itemType, hubPath + "/" + hookID, hubHook, "Build", "active",
			map[string]string{"scope": "hub", "id": hookID},
		},
		{
			"project item", itemType, projectPath + "/" + hookID, projectHook, "Local build", "archived",
			map[string]string{"scope": "project", "project_id": projectID, "id": hookID},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			server, schema := fixture(t, tt.source, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				checkRequest(t, r, tt.route)
				fmt.Fprint(w, tt.body)
			})
			state := readState(t, schema, read(t, server, tt.source, tt.config))
			assertString(t, state["scope"], tt.config["scope"])
			if id, project := tt.config["project_id"]; project {
				assertString(t, state["project_id"], id)
			} else if !state["project_id"].IsNull() {
				t.Fatal("Hub metadata must have no project ID")
			}
			if tt.source == listType {
				var hooks []tftypes.Value
				if err := state["hooks"].As(&hooks); err != nil || len(hooks) != 1 {
					t.Fatalf("expected one hook, got %d: %v", len(hooks), err)
				}
				state = attributes(t, hooks[0])
			}
			for key, want := range map[string]string{"id": hookID, "name": tt.wantName, "slug": "build", "status": tt.wantStatus} {
				assertString(t, state[key], want)
			}
			if calls.Load() != 1 {
				t.Fatalf("got %d requests, want one", calls.Load())
			}
		})
	}
}

func TestPreStartHookReadsFailClosed(t *testing.T) {
	const route = "/hub-prefix/api/v1/pre-start-hooks"
	secretError := `{"error":{"code":"not_found","message":"fixture-script-content","details":{"token":"` + fixtureBearer + `"}}}`
	for _, tt := range []struct {
		name, source, body, want string
		status                   int
	}{
		{"wrong scope in list", listType, `{"hooks":[` + projectHook + `]}`, "scope", http.StatusOK},
		{"wrong ID in item", itemType, strings.Replace(hubHook, hookID, secondHookID, 1), "identity", http.StatusOK},
		{"duplicate ID", listType, `{"hooks":[` + hubHook + `,` + hubHook + `]}`, "duplicate", http.StatusOK},
		{"missing list", listType, `{}`, "incomplete", http.StatusOK},
		{"incomplete list", listType, `{"hooks":[],"nextCursor":"fixture-script-content"}`, "incomplete", http.StatusOK},
		{"embedded error", itemType, strings.Replace(hubHook, "{", `{"error":{"message":"fixture-script-content"},`, 1), "incomplete", http.StatusOK},
		{"malformed response", itemType, `{"script":"fixture-script-content"`, "invalid", http.StatusOK},
		{"partial status", listType, `{"hooks":[]}`, "HTTP 206", http.StatusPartialContent},
		{"denied", listType, secretError, "HTTP 403", http.StatusForbidden},
		{"missing item", itemType, secretError, "HTTP 404", http.StatusNotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			config := map[string]string{"scope": "hub"}
			wantRoute := route
			if tt.source == itemType {
				config["id"] = hookID
				wantRoute += "/" + hookID
			}
			server, _ := fixture(t, tt.source, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				checkRequest(t, r, wantRoute)
				w.Header().Set("X-Request-ID", fixtureBearer)
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			})
			assertReadError(t, read(t, server, tt.source, config), tt.want)
			if calls.Load() != 1 {
				t.Fatalf("got %d requests, want one", calls.Load())
			}
		})
	}
}

func TestPreStartHookRejectsAnotherProjectsHook(t *testing.T) {
	server, _ := fixture(t, itemType, func(w http.ResponseWriter, r *http.Request) {
		checkRequest(t, r, "/hub-prefix/api/v1/projects/"+projectID+"/pre-start-hooks/"+hookID)
		const otherProjectID = "b0000000-0000-4000-8000-000000000002"
		fmt.Fprint(w, strings.Replace(projectHook, projectID, otherProjectID, 1))
	})
	assertReadError(t, read(t, server, itemType, map[string]string{
		"scope": "project", "project_id": projectID, "id": hookID,
	}), "scope")
}

func TestPreStartHookDoesNotForwardBearerOnRedirect(t *testing.T) {
	const route = "/hub-prefix/api/v1/pre-start-hooks"
	server, _ := fixture(t, listType, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != route {
			t.Error("followed the Hub redirect")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		checkRequest(t, r, route)
		http.Redirect(w, r, "/untrusted-path", http.StatusTemporaryRedirect)
	})
	assertReadError(t, read(t, server, listType, map[string]string{"scope": "hub"}), "HTTP 307")
}

func TestPreStartHookInvalidScopeAndIdentityNeverReachHub(t *testing.T) {
	server, _ := fixture(t, itemType, func(w http.ResponseWriter, r *http.Request) {
		t.Error("invalid hook selector reached the Hub")
		w.WriteHeader(http.StatusBadRequest)
	})
	for _, tt := range []struct {
		config map[string]string
		want   string
	}{
		{map[string]string{"scope": "user", "id": hookID}, "scope"},
		{map[string]string{"scope": "hub", "project_id": projectID, "id": hookID}, "project_id"},
		{map[string]string{"scope": "project", "id": hookID}, "project_id"},
		{map[string]string{"scope": "project", "project_id": projectID + "__slug", "id": hookID}, "project_id"},
		{map[string]string{"scope": "hub", "id": "../activate"}, "UUID"},
	} {
		assertReadError(t, read(t, server, itemType, tt.config), tt.want)
	}
}

func TestPreStartHookEmptyProjectListDoesNotFallBackToHub(t *testing.T) {
	var calls atomic.Int32
	server, schema := fixture(t, listType, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		checkRequest(t, r, "/hub-prefix/api/v1/projects/"+projectID+"/pre-start-hooks")
		fmt.Fprint(w, `{"hooks":[]}`)
	})
	state := readState(t, schema, read(t, server, listType, map[string]string{"scope": "project", "project_id": projectID}))
	var hooks []tftypes.Value
	if err := state["hooks"].As(&hooks); state["hooks"].IsNull() || err != nil || len(hooks) != 0 {
		t.Fatalf("expected an empty hook list, got %d entries: %v", len(hooks), err)
	}
	if calls.Load() != 1 {
		t.Fatalf("got %d requests, want one", calls.Load())
	}
}

type fixtureProvider struct{ client *hub.Client }

func (fixtureProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
}

func (fixtureProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}

func (p fixtureProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	resp.DataSourceData = p.client
	resp.ResourceData = p.client
}

func (fixtureProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		startsettings.NewPreStartHooksDataSource,
		startsettings.NewPreStartHookDataSource,
		startsettings.NewInjectedSkillDataSource,
		startsettings.NewInjectedSkillsDataSource,
		startsettings.NewHubInjectedSkillsDataSource,
	}
}

func (fixtureProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{startsettings.NewInjectedSkillResource}
}

func fixture(t *testing.T, source string, handler http.HandlerFunc) (tfprotov6.ProviderServer, *tfprotov6.Schema) {
	t.Helper()
	server, schemas := protocolFixture(t, handler)
	schema := schemas.DataSourceSchemas[source]
	if schema == nil {
		t.Fatalf("missing schema for %s", source)
	}
	return server, schema
}

func protocolFixture(t *testing.T, handler http.HandlerFunc) (tfprotov6.ProviderServer, *tfprotov6.GetProviderSchemaResponse) {
	t.Helper()
	hubServer := httptest.NewTLSServer(handler)
	t.Cleanup(hubServer.Close)
	pool := x509.NewCertPool()
	pool.AddCert(hubServer.Certificate())
	client, err := hub.NewWithRootCAs(hubServer.URL+"/hub-prefix", fixtureBearer, pool)
	if err != nil {
		t.Fatal(err)
	}
	server := providerserver.NewProtocol6(fixtureProvider{client: client})()
	schemas, err := server.GetProviderSchema(t.Context(), &tfprotov6.GetProviderSchemaRequest{})
	if err != nil || len(schemas.Diagnostics) != 0 {
		t.Fatalf("get provider schema: %v, %+v", err, schemas)
	}
	configured, err := server.ConfigureProvider(t.Context(), &tfprotov6.ConfigureProviderRequest{
		Config: &tfprotov6.DynamicValue{JSON: []byte(`{}`)},
	})
	if err != nil || len(configured.Diagnostics) != 0 {
		t.Fatalf("configure provider: %v, %+v", err, configured)
	}
	return server, schemas
}

func read(t *testing.T, server tfprotov6.ProviderServer, source string, config map[string]string) *tfprotov6.ReadDataSourceResponse {
	t.Helper()
	body, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.ReadDataSource(t.Context(), &tfprotov6.ReadDataSourceRequest{
		TypeName: source,
		Config:   &tfprotov6.DynamicValue{JSON: body},
	})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func readState(t *testing.T, schema *tfprotov6.Schema, resp *tfprotov6.ReadDataSourceResponse) map[string]tftypes.Value {
	t.Helper()
	if len(resp.Diagnostics) != 0 {
		t.Fatalf("unexpected read diagnostic: %s", resp.Diagnostics[0].Summary)
	}
	state, err := resp.State.Unmarshal(schema.ValueType())
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"script", "fixture-description", "fixture-author", fixtureBearer, "token"} {
		if strings.Contains(state.String(), value) {
			t.Fatal("unexpected sensitive field or value in hook metadata state")
		}
	}
	return attributes(t, state)
}

func assertReadError(t *testing.T, resp *tfprotov6.ReadDataSourceResponse, detail string) {
	t.Helper()
	if len(resp.Diagnostics) != 1 || resp.Diagnostics[0].Severity != tfprotov6.DiagnosticSeverityError {
		t.Fatal("expected one read error")
	}
	diag := resp.Diagnostics[0]
	if !strings.Contains(diag.Detail, detail) {
		t.Errorf("error did not contain %q", detail)
	}
	for _, value := range []string{"fixture-script-content", fixtureBearer} {
		if strings.Contains(diag.Summary+" "+diag.Detail, value) {
			t.Error("diagnostic exposes sensitive response content")
		}
	}
}

func checkRequest(t *testing.T, r *http.Request, route string) {
	t.Helper()
	if r.Method != http.MethodGet || r.URL.EscapedPath() != route || r.URL.RawQuery != "" || r.ContentLength != 0 {
		t.Error("unexpected hook request method, path, query, or body")
	}
	if r.Header.Get("Authorization") != "Bearer "+fixtureBearer {
		t.Error("missing fixture Authorization header")
	}
}

func attributes(t *testing.T, value tftypes.Value) map[string]tftypes.Value {
	t.Helper()
	var got map[string]tftypes.Value
	if err := value.As(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

func assertString(t *testing.T, value tftypes.Value, want string) {
	t.Helper()
	var got string
	if err := value.As(&got); err != nil || got != want {
		t.Fatalf("expected metadata %q, got %q: %v", want, got, err)
	}
}
