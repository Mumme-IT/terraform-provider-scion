package rbac

import (
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// These TLS fixtures model 8333e761f381d4baa0ea8019712aa76ec97ea03d.
const (
	fixtureUser   = "11111111-1111-4111-8111-111111111111"
	fixturePeer   = "22222222-2222-4222-8222-222222222222"
	fixtureRole   = "33333333-3333-4333-8333-333333333333"
	fixtureOther  = "44444444-4444-4444-8444-444444444444"
	fixtureScope  = "55555555-5555-4555-8555-555555555555"
	rolesPath     = "/api/v1/admin/roles"
	rolePath      = rolesPath + "/" + fixtureRole
	emptyCatalog  = `{"items":[],"totalCount":0}`
	fixtureSecret = "synthetic-omitted-api-error-message"
)

type exchange struct {
	method, target, request string
	status                  int
	response                string
}

func scriptedHub(t *testing.T, script ...exchange) *hub.Client {
	t.Helper()
	var mu sync.Mutex
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/api/v1/policies" || strings.HasPrefix(r.URL.Path, "/api/v1/policies/") {
			t.Error("Provider called retired /policies")
			w.WriteHeader(http.StatusGone)
			return
		}
		if len(script) == 0 {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.RequestURI())
			w.WriteHeader(http.StatusNotFound)
			return
		}
		want := script[0]
		script = script[1:]
		if r.Method != want.method || r.URL.RequestURI() != want.target {
			t.Errorf("request = %s %s; want %s %s", r.Method, r.URL.RequestURI(), want.method, want.target)
		}
		if r.Header.Get("Authorization") != "Bearer rbac-fixture" {
			t.Error("missing synthetic Bearer credential")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || !sameJSON(body, want.request) {
			t.Errorf("request body = %s; want %s", body, want.request)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(want.status)
		_, _ = io.WriteString(w, want.response)
	}))
	t.Cleanup(func() {
		server.Close()
		mu.Lock()
		defer mu.Unlock()
		if len(script) > 0 {
			t.Errorf("%d missing requests; next is %s %s", len(script), script[0].method, script[0].target)
		}
	})
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL, "rbac-fixture", roots)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func sameJSON(got []byte, want string) bool {
	if want == "" {
		return len(got) == 0
	}
	var actual, expected any
	return json.Unmarshal(got, &actual) == nil && json.Unmarshal([]byte(want), &expected) == nil &&
		reflect.DeepEqual(actual, expected)
}

func get(path, response string) exchange {
	return exchange{http.MethodGet, path, "", http.StatusOK, response}
}

func who(id, credential, scope string) exchange {
	return get("/api/v1/auth/me", fmt.Sprintf(`{"id":%q,"principalKind":"user","credentialKind":%q,"credentialScope":%q}`, id, credential, scope))
}

func caller() exchange { return who(fixtureUser, "uat", "hub") }

func failure(method, path, body string, status int, code string) exchange {
	return exchange{method, path, body, status, fmt.Sprintf(`{"error":{"code":%q,"message":%q}}`, code, fixtureSecret)}
}

func roles(items ...string) exchange {
	return get(rolesPath, fmt.Sprintf(`{"items":[%s],"totalCount":%d}`, strings.Join(items, ","), len(items)))
}

func roleJSON(id, scope, name, description, permissions string, builtIn bool) string {
	return fmt.Sprintf(`{"id":%q,"name":%q,"description":%q,"scopeType":%q,"permissions":%s,"system":%t}`,
		id, name, description, scope, permissions, builtIn)
}

func requireOK(t *testing.T, diagnostics diag.Diagnostics) {
	t.Helper()
	if diagnostics.HasError() {
		t.Fatalf("unexpected diagnostics: %+v", diagnostics)
	}
}

func requireError(t *testing.T, diagnostics diag.Diagnostics, text string) {
	t.Helper()
	if !diagnostics.HasError() {
		t.Fatal("expected error diagnostic")
	}
	got := fmt.Sprint(diagnostics)
	if !strings.Contains(got, text) || strings.Contains(got, fixtureSecret) {
		t.Fatalf("unexpected diagnostic: %s", got)
	}
}

func configuredRole(t *testing.T, client *hub.Client) (*roleResource, tfsdk.State) {
	t.Helper()
	r := NewRoleResource().(*roleResource)
	var metadata resource.MetadataResponse
	r.Metadata(t.Context(), resource.MetadataRequest{ProviderTypeName: "scion"}, &metadata)
	if metadata.TypeName != "scion_role" {
		t.Fatalf("resource name: %s", metadata.TypeName)
	}
	var configuration resource.ConfigureResponse
	r.Configure(t.Context(), resource.ConfigureRequest{ProviderData: client}, &configuration)
	requireOK(t, configuration.Diagnostics)
	var schema resource.SchemaResponse
	r.Schema(t.Context(), resource.SchemaRequest{}, &schema)
	requireOK(t, schema.Diagnostics)
	state := tfsdk.State{Schema: schema.Schema}
	state.RemoveResource(t.Context())
	return r, state
}

func roleImport(t *testing.T, r *roleResource, blank tfsdk.State, id string) resource.ImportStateResponse {
	t.Helper()
	response := resource.ImportStateResponse{State: blank}
	r.ImportState(t.Context(), resource.ImportStateRequest{ID: id}, &response)
	return response
}

func rolePlan(t *testing.T, prior tfsdk.State, description string, permissions ...string) tfsdk.Plan {
	t.Helper()
	var model roleState
	if !prior.Raw.IsNull() {
		requireOK(t, prior.Get(t.Context(), &model))
	}
	if permissions == nil {
		permissions = []string{}
	}
	model.Name, model.Description = types.StringValue("review"), types.StringValue(description)
	set, diagnostics := types.SetValueFrom(t.Context(), types.StringType, permissions)
	requireOK(t, diagnostics)
	model.Permissions = set
	plan := tfsdk.Plan{Schema: prior.Schema}
	requireOK(t, plan.Set(t.Context(), model))
	return plan
}

func TestRoleLifecyclePinnedTLS(t *testing.T) {
	sameNameSystem := roleJSON(fixtureOther, systemScope, "review", "", "[]", false)
	initial := roleJSON(fixtureRole, projectScope, "review", "first", `["project.read","group.addMember"]`, false)
	changed := roleJSON(fixtureRole, projectScope, "review", "external", `["group.addMember","project.read"]`, false)
	updated := roleJSON(fixtureRole, projectScope, "review", "", "null", false)
	client := scriptedHub(t,
		caller(), roles(sameNameSystem),
		exchange{http.MethodPost, rolesPath, `{"scopeType":"project","name":"review","description":"first","permissions":["group.addMember","project.read"]}`, http.StatusCreated, initial},
		get(rolePath, initial),
		caller(), roles(sameNameSystem, initial), get(rolePath, initial),
		caller(), roles(sameNameSystem, initial), get(rolePath, initial),
		caller(), roles(sameNameSystem, changed), get(rolePath, changed),
		caller(), roles(sameNameSystem, changed), get(rolePath, changed),
		exchange{http.MethodPut, rolePath, `{"name":"review","description":"","permissions":[]}`, http.StatusOK, updated},
		get(rolePath, updated),
		caller(), roles(sameNameSystem, updated), get(rolePath, updated),
		exchange{http.MethodDelete, rolePath, "", http.StatusNoContent, ""},
	)
	r, blank := configuredRole(t, client)
	created := resource.CreateResponse{State: blank}
	r.Create(t.Context(), resource.CreateRequest{Plan: rolePlan(t, blank, "first", "project.read", "group.addMember")}, &created)
	requireOK(t, created.Diagnostics)
	imported := roleImport(t, r, blank, fixtureRole)
	requireOK(t, imported.Diagnostics)
	refreshed := resource.ReadResponse{State: created.State}
	read := func() {
		t.Helper()
		r.Read(t.Context(), resource.ReadRequest{State: refreshed.State}, &refreshed)
		requireOK(t, refreshed.Diagnostics)
	}
	read()
	if !refreshed.State.Raw.Equal(created.State.Raw) || !imported.State.Raw.Equal(created.State.Raw) {
		t.Fatal("readback and import must preserve equivalent Terraform state")
	}
	read()
	var state roleState
	requireOK(t, refreshed.State.Get(t.Context(), &state))
	if state.Description.ValueString() != "external" || state.ID.ValueString() != fixtureRole {
		t.Fatalf("external change was not refreshed: %+v", state)
	}
	update := resource.UpdateResponse{State: refreshed.State}
	r.Update(t.Context(), resource.UpdateRequest{State: refreshed.State, Plan: rolePlan(t, refreshed.State, "")}, &update)
	requireOK(t, update.Diagnostics)
	want := rolePlan(t, update.State, "")
	if !update.State.Raw.Equal(want.Raw) {
		t.Fatal("server null permissions and desired empty set must produce stable state")
	}
	deleted := resource.DeleteResponse{State: update.State}
	r.Delete(t.Context(), resource.DeleteRequest{State: update.State}, &deleted)
	requireOK(t, deleted.Diagnostics)
}

func TestRoleDisallowsUnconfirmedLifecycle(t *testing.T) {
	role := roleJSON(fixtureRole, projectScope, "review", "existing", `["project.read"]`, false)
	changed := roleJSON(fixtureRole, projectScope, "review", "external", `["project.read"]`, false)
	builtIn := roleJSON(fixtureRole, projectScope, "project-owner", "", "[]", true)
	system := roleJSON(fixtureRole, systemScope, "review", "", "[]", false)
	visitor := strings.TrimSuffix(builtIn, "}") + `,"confersMembership":false}`
	testRole := strings.TrimSuffix(role, "}") + `,"issuanceId":"test"}`
	masked := failure(http.MethodGet, rolePath, "", http.StatusNotFound, "not_found")
	for _, tc := range []struct {
		name      string
		followup  []exchange
		operation string
		want      string
		absent    bool
	}{
		{"gated catalog", []exchange{caller(), failure(http.MethodGet, rolesPath, "", 404, "not_found")}, "read", "404", false},
		{"unauthorized catalog", []exchange{caller(), failure(http.MethodGet, rolesPath, "", 403, "forbidden")}, "read", "403", false},
		{"incomplete catalog", []exchange{caller(), get(rolesPath, `{"items":[],"totalCount":1}`)}, "read", "vollständigen Rollenkatalog", false},
		{"continued catalog", []exchange{caller(), get(rolesPath, `{"items":[],"totalCount":0,"nextCursor":"more"}`)}, "read", "vollständigen Rollenkatalog", false},
		{"error envelope", []exchange{caller(), get(rolesPath, `{"items":[],"totalCount":0,"error":{"code":"incomplete"}}`)}, "read", "vollständigen Rollenkatalog", false},
		{"masked item", []exchange{caller(), roles(role), masked}, "read", "404", false},
		{"confirmed absence", []exchange{caller(), roles()}, "read", "", true},
		{"masked delete preflight", []exchange{caller(), roles(role), masked}, "delete", "404", false},
		{"masked delete response", []exchange{caller(), roles(role), get(rolePath, role), failure(http.MethodDelete, rolePath, "", 404, "not_found")}, "delete", "404", false},
		{"binding protects definition", []exchange{caller(), roles(role), get(rolePath, role), failure(http.MethodDelete, rolePath, "", 409, "conflict")}, "delete", "409", false},
		{"changed prior state", []exchange{caller(), roles(changed), get(rolePath, changed)}, "update", "seit dem Plan geändert", false},
		{"wrong principal", []exchange{who(fixturePeer, "uat", "hub")}, "delete", "Principal im State", false},
		{"project credential", []exchange{who(fixtureUser, "uat", "project")}, "update", "Hub-Credential", false},
		{"same UUID built-in", []exchange{caller(), roles(builtIn)}, "delete", "benutzerdefinierte Projektrollendefinition", false},
		{"same UUID system scope", []exchange{caller(), roles(system)}, "update", "benutzerdefinierte Projektrollendefinition", false},
		{"same UUID visitor", []exchange{caller(), roles(visitor)}, "delete", "benutzerdefinierte Projektrollendefinition", false},
		{"same UUID test issuance", []exchange{caller(), roles(testRole)}, "delete", "benutzerdefinierte Projektrollendefinition", false},
		{"wrong item UUID", []exchange{caller(), roles(role), get(rolePath, roleJSON(fixtureOther, projectScope, "review", "", "[]", false))}, "read", "mit dieser UUID", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := scriptedHub(t, append([]exchange{caller(), roles(role), get(rolePath, role)}, tc.followup...)...)
			r, blank := configuredRole(t, client)
			state := roleImport(t, r, blank, fixtureRole)
			requireOK(t, state.Diagnostics)
			original := state.State.Raw
			switch tc.operation {
			case "read":
				resp := resource.ReadResponse{State: state.State}
				r.Read(t.Context(), resource.ReadRequest{State: state.State}, &resp)
				if tc.absent {
					requireOK(t, resp.Diagnostics)
					if !resp.State.Raw.IsNull() {
						t.Fatal("confirmed absence did not remove state")
					}
					return
				}
				requireError(t, resp.Diagnostics, tc.want)
				if !resp.State.Raw.Equal(original) {
					t.Fatal("unconfirmed read removed or changed state")
				}
			case "update":
				resp := resource.UpdateResponse{State: state.State}
				r.Update(t.Context(), resource.UpdateRequest{State: state.State, Plan: rolePlan(t, state.State, "planned")}, &resp)
				requireError(t, resp.Diagnostics, tc.want)
			case "delete":
				resp := resource.DeleteResponse{State: state.State}
				r.Delete(t.Context(), resource.DeleteRequest{State: state.State}, &resp)
				requireError(t, resp.Diagnostics, tc.want)
			}
		})
	}
}

func TestRoleDoesNotAdoptAfterUncertainCreate(t *testing.T) {
	created := roleJSON(fixtureRole, projectScope, "review", "", "null", false)
	body := `{"scopeType":"project","name":"review","description":"","permissions":[]}`
	for _, tc := range []struct {
		name   string
		script []exchange
		want   string
	}{
		{"existing name requires import", []exchange{caller(), roles(created)}, fixtureRole},
		{"unclear POST", []exchange{caller(), roles(), failure(http.MethodPost, rolesPath, body, 502, "internal_error"), roles(created)}, fixtureRole},
		{"delegation refused", []exchange{caller(), roles(), failure(http.MethodPost, rolesPath, body, 403, "forbidden")}, "403"},
		{"readback refused", []exchange{caller(), roles(), {http.MethodPost, rolesPath, body, http.StatusCreated, created}, failure(http.MethodGet, rolePath, "", 403, "forbidden")}, fixtureRole},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, blank := configuredRole(t, scriptedHub(t, tc.script...))
			resp := resource.CreateResponse{State: blank}
			r.Create(t.Context(), resource.CreateRequest{Plan: rolePlan(t, blank, "")}, &resp)
			requireError(t, resp.Diagnostics, tc.want)
			if !resp.State.Raw.IsNull() {
				t.Fatal("failed create adopted an unverified role")
			}
		})
	}
}

func TestRoleHubSwitchAndInvalidImport(t *testing.T) {
	role := roleJSON(fixtureRole, projectScope, "review", "", "[]", false)
	r, blank := configuredRole(t, scriptedHub(t, caller(), roles(role), get(rolePath, role)))
	imported := roleImport(t, r, blank, fixtureRole)
	requireOK(t, imported.Diagnostics)
	other, otherBlank := configuredRole(t, scriptedHub(t))
	resp := resource.ReadResponse{State: imported.State}
	other.Read(t.Context(), resource.ReadRequest{State: imported.State}, &resp)
	requireError(t, resp.Diagnostics, "konfigurierte Hub")
	for _, input := range []string{"review", "project/" + fixtureRole, "00000000-0000-0000-0000-000000000000"} {
		rejected := roleImport(t, other, otherBlank, input)
		requireError(t, rejected.Diagnostics, "kanonische UUID")
	}
}

func readData(t *testing.T, d datasource.DataSource, client *hub.Client, suffix string, model any) datasource.ReadResponse {
	t.Helper()
	ctx := t.Context()
	var name datasource.MetadataResponse
	d.Metadata(ctx, datasource.MetadataRequest{ProviderTypeName: "scion"}, &name)
	if name.TypeName != "scion_"+suffix {
		t.Fatalf("data source name: %s", name.TypeName)
	}
	var config datasource.ConfigureResponse
	d.(datasource.DataSourceWithConfigure).Configure(ctx, datasource.ConfigureRequest{ProviderData: client}, &config)
	requireOK(t, config.Diagnostics)
	var schema datasource.SchemaResponse
	d.Schema(ctx, datasource.SchemaRequest{}, &schema)
	requireOK(t, schema.Diagnostics)
	state := tfsdk.State{Schema: schema.Schema}
	req := datasource.ReadRequest{}
	if model != nil {
		requireOK(t, state.Set(ctx, model))
		req.Config = tfsdk.Config{Schema: schema.Schema, Raw: state.Raw}
	}
	resp := datasource.ReadResponse{State: tfsdk.State{Schema: schema.Schema}}
	d.Read(ctx, req, &resp)
	return resp
}

func TestReadOnlyCatalogsAndRetiredPolicies(t *testing.T) {
	t.Run("same name across scopes", func(t *testing.T) {
		system := roleJSON(fixtureOther, systemScope, "review", "", "[]", true)
		custom := roleJSON(fixtureRole, projectScope, "review", "", "null", false)
		resp := readData(t, NewRolesDataSource(), scriptedHub(t, roles(system, custom)), "roles", nil)
		requireOK(t, resp.Diagnostics)
		var model struct {
			Roles map[string]roleCatalogEntry `tfsdk:"roles"`
		}
		requireOK(t, resp.State.Get(t.Context(), &model))
		if len(model.Roles) != 2 || !model.Roles[fixtureOther].System ||
			!model.Roles[fixtureRole].ConfersMembership || len(model.Roles[fixtureRole].Permissions) != 0 {
			t.Fatalf("wrong role catalog: %+v", model)
		}
	})
	t.Run("visitor gate on", func(t *testing.T) {
		row := strings.TrimSuffix(roleJSON(fixtureOther, projectScope, "project-visitor", "", `["project.read"]`, true), "}") + `,"confersMembership":false}`
		resp := readData(t, NewRolesDataSource(), scriptedHub(t, roles(row)), "roles", nil)
		requireOK(t, resp.Diagnostics)
		var model struct {
			Roles map[string]roleCatalogEntry `tfsdk:"roles"`
		}
		requireOK(t, resp.State.Get(t.Context(), &model))
		if model.Roles[fixtureOther].ConfersMembership || !model.Roles[fixtureOther].System {
			t.Fatalf("wrong visitor classification: %+v", model)
		}
	})
	const permissionsPath = "/api/v1/admin/permissions"
	t.Run("permission registry wire names", func(t *testing.T) {
		doc := `{"items":[{"ID":"group.addMember","Resource":"group","Action":"addMember","CapabilityKind":"scope","UATScope":"group:write","AgentScopes":null,"Description":"Add member","Reserved":"Fixture reason"}],"totalCount":1}`
		resp := readData(t, NewPermissionsDataSource(), scriptedHub(t, get(permissionsPath, doc)), "permissions", nil)
		requireOK(t, resp.Diagnostics)
		var model struct {
			Permissions map[string]permissionCatalogEntry `tfsdk:"permissions"`
		}
		requireOK(t, resp.State.Get(t.Context(), &model))
		if model.Permissions["group.addMember"].Reserved != "Fixture reason" {
			t.Fatalf("wrong permission catalog: %+v", model)
		}
	})
	t.Run("empty catalog stays empty", func(t *testing.T) {
		resp := readData(t, NewPermissionsDataSource(), scriptedHub(t, get(permissionsPath, emptyCatalog)), "permissions", nil)
		requireOK(t, resp.Diagnostics)
	})
	t.Run("no policies fallback", func(t *testing.T) {
		resp := readData(t, NewRolesDataSource(), scriptedHub(t, failure(http.MethodGet, rolesPath, "", http.StatusGone, "gone")), "roles", nil)
		requireError(t, resp.Diagnostics, "410")
	})
}
