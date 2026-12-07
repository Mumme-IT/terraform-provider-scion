package experiments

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

const (
	limitedPath = "/api/v1/experiments"
	adminPath   = "/api/v1/admin/experiments"
	authPath    = "/api/v1/auth/me"
	testName    = "web.agent_edit"
	testID      = "hub/" + testName
	testUser    = "00495dc6-7dc1-4b35-a1d9-4ebe53c06abb"
	testDev     = "be67fbc9-c869-5d43-b15d-c28ca3e8d355"
	testToken   = "fixture-token"
)

func TestExperimentDataSourceViews(t *testing.T) {
	t.Run("restricted omits unavailable names", func(t *testing.T) {
		client := tlsFixture(t, exchange{http.MethodGet, limitedPath, "", http.StatusOK,
			`{"experiments":{"hub.triggers":false}}`})
		state, diagnostics := readDataSource(t, NewDataSource(), client, "scion_experiments")
		requireNoErrors(t, diagnostics)
		var got limitedModel
		requireNoErrors(t, state.Get(t.Context(), &got))
		want := limitedModel{Visibility: "restricted", Experiments: map[string]bool{"hub.triggers": false}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("restricted view = %#v; want %#v", got, want)
		}
	})

	t.Run("admin distinguishes null and false", func(t *testing.T) {
		client := tlsFixture(t, adminGet(adminDocument(5, false, "null")))
		state, diagnostics := readDataSource(t, NewAdminDataSource(), client, "scion_admin_experiments")
		requireNoErrors(t, diagnostics)
		var got adminModel
		requireNoErrors(t, state.Get(t.Context(), &got))
		entry := got.Experiments[testName]
		peer := got.Experiments["hub.mcp_server"]
		if got.Visibility != "admin" || got.Revision != 5 || got.Malformed ||
			len(got.Experiments) != 2 || !entry.Default || !entry.Enabled || entry.Override != nil ||
			peer.Override == nil || *peer.Override || !got.UnknownOverrides["hub.future_flag"] {
			t.Fatalf("unexpected admin view: %#v", got)
		}
	})

	t.Run("admin reports malformed", func(t *testing.T) {
		client := tlsFixture(t, adminGet(adminDocument(5, true, "null")))
		state, diagnostics := readDataSource(t, NewAdminDataSource(), client, "scion_admin_experiments")
		requireNoErrors(t, diagnostics)
		var got adminModel
		requireNoErrors(t, state.Get(t.Context(), &got))
		if !got.Malformed || got.Experiments["hub.mcp_server"].Enabled {
			t.Fatalf("unexpected malformed view: %#v", got)
		}
	})

	t.Run("admin denial does not fall back", func(t *testing.T) {
		client := tlsFixture(t, exchange{http.MethodGet, adminPath, "", http.StatusForbidden, serverError("forbidden")})
		_, diagnostics := readDataSource(t, NewAdminDataSource(), client, "scion_admin_experiments")
		requireError(t, diagnostics, "Cannot read admin", "403", "forbidden", "fixture-request")
	})

	t.Run("restricted denial does not use a named probe", func(t *testing.T) {
		client := tlsFixture(t, exchange{http.MethodGet, limitedPath, "", http.StatusForbidden, serverError("forbidden")})
		_, diagnostics := readDataSource(t, NewDataSource(), client, "scion_experiments")
		requireError(t, diagnostics, "Cannot read restricted", "403")
	})
}

func TestOverrideLifecycle(t *testing.T) {
	client := tlsFixture(t,
		authGet(),
		adminGet(adminDocument(5, false, "null")),
		adminPut(5, "true", http.StatusOK, adminDocument(6, false, "true")),
		authGet(),
		adminPut(6, "false", http.StatusOK, adminDocument(7, false, "false")),
		authGet(),
		adminGet(adminDocument(7, false, "false")),
		authGet(),
		adminGet(adminDocument(8, false, "true")),
		authGet(),
		adminPut(8, "null", http.StatusOK, adminDocument(9, false, "null")),
	)
	r, blank := configuredResource(t, client)
	ctx := t.Context()

	create := resource.CreateResponse{State: blank}
	r.Create(ctx, resource.CreateRequest{Plan: overrideCreatePlan(t, r, blank)}, &create)
	requireNoErrors(t, create.Diagnostics)
	assertOverride(t, create.State, client, 6, true, true)

	update := resource.UpdateResponse{State: create.State}
	r.Update(ctx, resource.UpdateRequest{State: create.State, Plan: overridePlan(t, blank, false)}, &update)
	requireNoErrors(t, update.Diagnostics)
	assertOverride(t, update.State, client, 7, false, false)

	imported := resource.ImportStateResponse{State: blank}
	r.(resource.ResourceWithImportState).ImportState(ctx, resource.ImportStateRequest{ID: testID}, &imported)
	requireNoErrors(t, imported.Diagnostics)
	assertOverride(t, imported.State, client, 7, false, false)

	read := resource.ReadResponse{State: imported.State}
	r.Read(ctx, resource.ReadRequest{State: imported.State}, &read)
	requireNoErrors(t, read.Diagnostics)
	assertOverride(t, read.State, client, 8, true, true)

	deleted := resource.DeleteResponse{State: read.State}
	r.Delete(ctx, resource.DeleteRequest{State: read.State}, &deleted)
	requireNoErrors(t, deleted.Diagnostics)
	if !deleted.State.Raw.IsNull() {
		t.Fatal("confirmed reset kept resource state")
	}
}

func TestOverrideCreateGuards(t *testing.T) {
	for _, tt := range []struct {
		name        string
		steps       []exchange
		wantError   string
		wantDetails string
	}{
		{"existing override equal to the default", []exchange{adminGet(adminDocument(7, false, "true"))}, "already exists", "Import " + testID},
		{"malformed", []exchange{adminGet(adminDocument(7, true, "null"))}, "before create", "malformed"},
		{"unregistered", []exchange{adminGet(unregisteredDocument)}, "before create", "not in the Hub's active"},
		{"section revision changed", []exchange{
			adminGet(adminDocument(0, false, "null")),
			adminPut(0, "true", http.StatusConflict, serverError("revision_conflict")),
		}, "Cannot create", "revision_conflict"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r, blank := configuredResource(t, tlsFixture(t, append([]exchange{authGet()}, tt.steps...)...))
			resp := resource.CreateResponse{State: blank}
			r.Create(t.Context(), resource.CreateRequest{Plan: overrideCreatePlan(t, r, blank)}, &resp)
			requireError(t, resp.Diagnostics, tt.wantError, tt.wantDetails)
			if !resp.State.Raw.Equal(blank.Raw) {
				t.Fatal("failed create set resource state")
			}
		})
	}
}

func TestOverrideCreateRequiresPlannedEndpoint(t *testing.T) {
	first, second := tlsFixture(t), tlsFixture(t)
	planner, blank := configuredResource(t, first)
	creator, _ := configuredResource(t, second)
	for _, tt := range []struct {
		name string
		plan tfsdk.Plan
		want string
	}{
		{"missing fingerprint", overridePlan(t, blank, true), "plan has no verified Hub endpoint"},
		{"different endpoint", overrideCreatePlan(t, planner, blank), "Hub endpoint differs"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resp := resource.CreateResponse{State: blank}
			creator.Create(t.Context(), resource.CreateRequest{Plan: tt.plan}, &resp)
			requireError(t, resp.Diagnostics, tt.want)
			if !resp.State.Raw.Equal(blank.Raw) {
				t.Fatal("failed create set resource state")
			}
		})
	}
}

func TestOverrideImportGuards(t *testing.T) {
	for _, tt := range []struct {
		name      string
		id        string
		steps     []exchange
		wantError string
	}{
		{"wrong scope", testName, nil, "Invalid experiment override import ID"},
		{"encoded name", "hub/web%2Eagent_edit", nil, "Invalid experiment override import ID"},
		{"effective default only", testID, []exchange{authGet(), adminGet(adminDocument(7, false, "null"))}, "No experiment override to import"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r, blank := configuredResource(t, tlsFixture(t, tt.steps...))
			resp := resource.ImportStateResponse{State: blank}
			r.(resource.ResourceWithImportState).ImportState(t.Context(), resource.ImportStateRequest{ID: tt.id}, &resp)
			requireError(t, resp.Diagnostics, tt.wantError)
			if !resp.State.Raw.Equal(blank.Raw) {
				t.Fatal("failed import set resource state")
			}
		})
	}
}

func TestOverrideRefreshRequiresConfirmedAbsence(t *testing.T) {
	for _, tt := range []struct {
		name      string
		reply     exchange
		wantError string
	}{
		{"explicit null", adminGet(adminDocument(8, false, "null")), ""},
		{"stale explicit null", adminGet(adminDocument(6, false, "null")), "older section revision"},
		{"unconfirmed null at prior revision", adminGet(adminDocument(7, false, "null")), "different stored override"},
		{"malformed", adminGet(adminDocument(8, true, "null")), "malformed"},
		{"unregistered", adminGet(unregisteredDocument), "absence cannot be confirmed"},
		{"missing override field", adminGet(strings.Replace(adminDocument(8, false, "null"), `,"override":null`, "", 1)), "incomplete"},
		{"route missing", exchange{http.MethodGet, adminPath, "", http.StatusNotFound, serverError("not_found")}, "404"},
		{"rights lost", exchange{http.MethodGet, adminPath, "", http.StatusForbidden, serverError("forbidden")}, "403"},
		{"unavailable", exchange{http.MethodGet, adminPath, "", http.StatusServiceUnavailable, serverError("settings_unavailable")}, "503"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := tlsFixture(t, authGet(), tt.reply)
			r, blank := configuredResource(t, client)
			prior := overrideState(t, blank, client, 7)
			resp := resource.ReadResponse{State: prior}
			r.Read(t.Context(), resource.ReadRequest{State: prior}, &resp)
			if tt.wantError == "" {
				requireNoErrors(t, resp.Diagnostics)
				if !resp.State.Raw.IsNull() {
					t.Fatal("confirmed absence kept state")
				}
				return
			}
			requireError(t, resp.Diagnostics, tt.wantError, "fixture-request")
			if !resp.State.Raw.Equal(prior.Raw) {
				t.Fatal("ambiguous response changed prior state")
			}
		})
	}
}

func TestOverrideWriteFailurePreservesPriorState(t *testing.T) {
	for _, tt := range []struct {
		name      string
		reset     bool
		reply     exchange
		wantError string
	}{
		{"update conflict", false, adminPut(7, "true", http.StatusConflict, serverError("revision_conflict")), "revision_conflict"},
		{"reset conflict", true, adminPut(7, "null", http.StatusConflict, serverError("revision_conflict")), "revision_conflict"},
		{"malformed settings", true, adminPut(7, "null", http.StatusConflict, serverError("experiments_malformed")), "experiments_malformed"},
		{"update reply at prior revision", false, adminPut(7, "true", http.StatusOK, adminDocument(7, false, "true")), "did not confirm"},
		{"reset reply still has override", true, adminPut(7, "null", http.StatusOK, adminDocument(8, false, "false")), "did not confirm"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := tlsFixture(t, authGet(), tt.reply)
			r, blank := configuredResource(t, client)
			prior := overrideState(t, blank, client, 7)
			ctx := t.Context()
			got := prior
			var diagnostics diag.Diagnostics
			if tt.reset {
				resp := resource.DeleteResponse{State: prior}
				r.Delete(ctx, resource.DeleteRequest{State: prior}, &resp)
				got, diagnostics = resp.State, resp.Diagnostics
			} else {
				resp := resource.UpdateResponse{State: prior}
				r.Update(ctx, resource.UpdateRequest{State: prior, Plan: overridePlan(t, blank, true)}, &resp)
				got, diagnostics = resp.State, resp.Diagnostics
			}
			requireError(t, diagnostics, tt.wantError, "fixture-request")
			if tt.wantError == "revision_conflict" {
				requireError(t, diagnostics, "create a new plan", "did not retry")
			}
			if !got.Raw.Equal(prior.Raw) {
				t.Fatal("failed write changed prior state")
			}
		})
	}
}

func TestParallelOverridesShareARevision(t *testing.T) {
	const peerName = "hub.mcp_server"
	const prior int64 = 7
	var mu sync.Mutex
	revision := prior
	requested := make(map[string]int)
	client := tlsClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var request struct {
			Overrides        map[string]bool `json:"overrides"`
			ExpectedRevision *int64          `json:"expected_revision"`
		}
		if r.Method != http.MethodPut || r.URL.RequestURI() != adminPath ||
			json.NewDecoder(r.Body).Decode(&request) != nil || len(request.Overrides) != 1 ||
			!(request.Overrides[testName] || request.Overrides[peerName]) ||
			request.ExpectedRevision == nil || *request.ExpectedRevision != prior {
			t.Errorf("unexpected compare-and-set request: %s %s %#v", r.Method, r.URL, request)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for name := range request.Overrides {
			requested[name]++
		}
		if *request.ExpectedRevision != revision {
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, serverError("revision_conflict"))
			return
		}
		revision++
		report := experimentDocument(revision, false, request.Overrides[testName], request.Overrides[peerName])
		_, _ = io.WriteString(w, report)
	})

	results := make(chan error, 2)
	for _, name := range []string{testName, peerName} {
		go func() {
			value := true
			_, err := writeOverride(t.Context(), client, name, &value, prior)
			results <- err
		}()
	}
	first, second := <-results, <-results
	if first == nil {
		first, second = second, first
	}
	if first == nil || !strings.Contains(first.Error(), "revision_conflict") || second != nil {
		t.Fatalf("want exactly one revision conflict, got %v and %v", first, second)
	}
	mu.Lock()
	defer mu.Unlock()
	if requested[testName] != 1 || requested[peerName] != 1 || revision != prior+1 {
		t.Fatalf("got requests %v and revision %d; want one request per name and one write", requested, revision)
	}
}

func TestOverrideRequiresProofOfPrincipal(t *testing.T) {
	for _, tt := range []struct {
		name  string
		reply string
	}{
		{"missing identity", `{}`},
		{"invalid ID", authDocument("dev", "dev", "hub", "dev-user")},
		{"project UAT", authDocument("user", "uat", "project:"+testUser, testUser)},
		{"agent", authDocument("agent", "agent_jwt", "project:"+testUser, testUser)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			step := exchange{http.MethodGet, authPath, "", http.StatusOK, tt.reply}
			r, blank := configuredResource(t, tlsFixture(t, step, step))
			create := resource.CreateResponse{State: blank}
			r.Create(t.Context(), resource.CreateRequest{Plan: overrideCreatePlan(t, r, blank)}, &create)
			requireError(t, create.Diagnostics, "did not identify", "fixture-request")
			imported := resource.ImportStateResponse{State: blank}
			r.(resource.ResourceWithImportState).ImportState(t.Context(), resource.ImportStateRequest{ID: testID}, &imported)
			requireError(t, imported.Diagnostics, "did not identify", "fixture-request")
		})
	}

	t.Run("Hub refuses self identification", func(t *testing.T) {
		client := tlsFixture(t, exchange{http.MethodGet, authPath, "", http.StatusForbidden, serverError("forbidden")})
		r, blank := configuredResource(t, client)
		prior := overrideState(t, blank, client, 7)
		resp := resource.ReadResponse{State: prior}
		r.Read(t.Context(), resource.ReadRequest{State: prior}, &resp)
		requireError(t, resp.Diagnostics, "Cannot verify", "403", "fixture-request")
		if !resp.State.Raw.Equal(prior.Raw) {
			t.Fatal("failed self identification changed prior state")
		}
	})

	t.Run("development principal", func(t *testing.T) {
		step := exchange{http.MethodGet, authPath, "", http.StatusOK, authDocument("dev", "dev", "hub", testDev)}
		r, blank := configuredResource(t, tlsFixture(t, step, adminGet(adminDocument(7, false, "false")),
			step, adminPut(7, "null", http.StatusOK, adminDocument(8, false, "null"))))
		imported := resource.ImportStateResponse{State: blank}
		r.(resource.ResourceWithImportState).ImportState(t.Context(), resource.ImportStateRequest{ID: testID}, &imported)
		requireNoErrors(t, imported.Diagnostics)
		deleted := resource.DeleteResponse{State: imported.State}
		r.Delete(t.Context(), resource.DeleteRequest{State: imported.State}, &deleted)
		requireNoErrors(t, deleted.Diagnostics)
		if !deleted.State.Raw.IsNull() {
			t.Fatal("confirmed reset kept resource state")
		}
	})
}

func experimentDocument(revision int64, malformed, target, peer bool) string {
	return fmt.Sprintf(`{
		"revision":%d,"malformed":%t,"experiments":[
			{"name":"%s","default":true,"override":%t,"enabled":%t},
			{"name":"hub.mcp_server","default":false,"override":%t,"enabled":%t}
		],"unknown_overrides":{}
	}`, revision, malformed, testName, target, target, peer, peer)
}

type exchange struct {
	method, path, body string
	status             int
	reply              string
}

func tlsFixture(t *testing.T, steps ...exchange) *hub.Client {
	t.Helper()
	var mu sync.Mutex
	client := tlsClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if len(steps) == 0 {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		step := steps[0]
		steps = steps[1:]
		if r.Method != step.method || r.URL.RequestURI() != step.path || r.Header.Get("Authorization") != "Bearer "+testToken {
			t.Errorf("request = %s %s (with authorization %t); want %s %s with fixture bearer",
				r.Method, r.URL, r.Header.Get("Authorization") != "", step.method, step.path)
		}
		if step.body != "" && r.Header.Get("Content-Type") != "application/json" {
			t.Error("write request did not send JSON content type")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read fixture request body: %v", err)
		}
		if !sameJSON(string(body), step.body) {
			t.Errorf("request body = %s; want %s", body, step.body)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-ID", "fixture-request")
		w.WriteHeader(step.status)
		_, _ = io.WriteString(w, step.reply)
	})
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		if len(steps) != 0 {
			t.Errorf("%d expected request(s) missing; next is %s %s", len(steps), steps[0].method, steps[0].path)
		}
	})
	return client
}

func tlsClient(t *testing.T, handler http.HandlerFunc) *hub.Client {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL, testToken, roots)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func sameJSON(got, want string) bool {
	if want == "" {
		return got == ""
	}
	var actual, expected map[string]json.RawMessage
	return json.Unmarshal([]byte(got), &actual) == nil &&
		json.Unmarshal([]byte(want), &expected) == nil && reflect.DeepEqual(actual, expected)
}

func adminGet(reply string) exchange {
	return exchange{http.MethodGet, adminPath, "", http.StatusOK, reply}
}

func authGet() exchange {
	return exchange{http.MethodGet, authPath, "", http.StatusOK, authDocument("user", "uat", "hub", testUser)}
}

func authDocument(principal, credential, scope, id string) string {
	return fmt.Sprintf(`{"id":%q,"principalKind":%q,"credentialKind":%q,"credentialScope":%q,"role":"member"}`,
		id, principal, credential, scope)
}

func adminPut(revision int64, override string, status int, reply string) exchange {
	body := fmt.Sprintf(`{"overrides":{"%s":%s},"expected_revision":%d}`, testName, override, revision)
	return exchange{http.MethodPut, adminPath, body, status, reply}
}

func adminDocument(revision int64, malformed bool, override string) string {
	peerOverride, unknown := "false", `{"hub.future_flag":true}`
	if malformed || revision == 0 {
		peerOverride, unknown = "null", "{}"
	}
	return fmt.Sprintf(`{
		"revision":%d,"malformed":%t,"experiments":[
			{"name":"%s","default":true,"override":%s,"enabled":%t,"layers":["web"]},
			{"name":"hub.mcp_server","default":false,"override":%s,"enabled":false,"layers":["server"]}
		],"unknown_overrides":%s,"updated_at":null,"updated_by":null
	}`, revision, malformed, testName, override, override != "false", peerOverride, unknown)
}

const unregisteredDocument = `{"revision":8,"malformed":false,"experiments":[],"unknown_overrides":{"` + testName + `":false}}`

func serverError(code string) string {
	return fmt.Sprintf(`{"error":{"code":%q,"message":"fixture server details"}}`, code)
}

func configuredResource(t *testing.T, client *hub.Client) (resource.Resource, tfsdk.State) {
	t.Helper()
	ctx := t.Context()
	r := NewOverrideResource()
	var name resource.MetadataResponse
	r.Metadata(ctx, resource.MetadataRequest{ProviderTypeName: "scion"}, &name)
	if name.TypeName != "scion_experiment_override" {
		t.Fatalf("resource type = %s", name.TypeName)
	}
	var configuration resource.ConfigureResponse
	r.(resource.ResourceWithConfigure).Configure(ctx, resource.ConfigureRequest{ProviderData: client}, &configuration)
	requireNoErrors(t, configuration.Diagnostics)
	var schema resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &schema)
	requireNoErrors(t, schema.Diagnostics)
	state := tfsdk.State{Schema: schema.Schema}
	state.RemoveResource(ctx)
	return r, state
}

func readDataSource(t *testing.T, d datasource.DataSource, client *hub.Client, wantType string) (tfsdk.State, diag.Diagnostics) {
	t.Helper()
	ctx := t.Context()
	var name datasource.MetadataResponse
	d.Metadata(ctx, datasource.MetadataRequest{ProviderTypeName: "scion"}, &name)
	if name.TypeName != wantType {
		t.Fatalf("data source type = %s; want %s", name.TypeName, wantType)
	}
	var configuration datasource.ConfigureResponse
	d.(datasource.DataSourceWithConfigure).Configure(ctx, datasource.ConfigureRequest{ProviderData: client}, &configuration)
	requireNoErrors(t, configuration.Diagnostics)
	var schema datasource.SchemaResponse
	d.Schema(ctx, datasource.SchemaRequest{}, &schema)
	requireNoErrors(t, schema.Diagnostics)
	resp := datasource.ReadResponse{State: tfsdk.State{Schema: schema.Schema}}
	d.Read(ctx, datasource.ReadRequest{}, &resp)
	return resp.State, resp.Diagnostics
}

func overridePlan(t *testing.T, blank tfsdk.State, value bool) tfsdk.Plan {
	t.Helper()
	plan := tfsdk.Plan{Schema: blank.Schema}
	requireNoErrors(t, plan.Set(t.Context(), overrideModel{
		overrideBinding: overrideBinding{HubFingerprint: types.StringUnknown(), PrincipalFingerprint: types.StringUnknown()},
		ID:              types.StringUnknown(), Name: types.StringValue(testName), Override: types.BoolValue(value),
		Default: types.BoolUnknown(), Enabled: types.BoolUnknown(), Revision: types.Int64Unknown(),
	}))
	return plan
}

func overrideCreatePlan(t *testing.T, r resource.Resource, blank tfsdk.State) tfsdk.Plan {
	t.Helper()
	plan := overridePlan(t, blank, true)
	resp := resource.ModifyPlanResponse{Plan: plan}
	r.(resource.ResourceWithModifyPlan).ModifyPlan(t.Context(), resource.ModifyPlanRequest{Plan: plan, State: blank}, &resp)
	requireNoErrors(t, resp.Diagnostics)
	return resp.Plan
}

func overrideState(t *testing.T, blank tfsdk.State, client *hub.Client, revision int64) tfsdk.State {
	t.Helper()
	requireNoErrors(t, blank.Set(t.Context(), overrideModel{
		overrideBinding: fixtureBinding(client),
		ID:              types.StringValue(testID), Name: types.StringValue(testName), Override: types.BoolValue(false),
		Default: types.BoolValue(true), Enabled: types.BoolValue(false), Revision: types.Int64Value(revision),
	}))
	return blank
}

func assertOverride(t *testing.T, state tfsdk.State, client *hub.Client, revision int64, override, enabled bool) {
	t.Helper()
	var got overrideModel
	requireNoErrors(t, state.Get(t.Context(), &got))
	want := overrideModel{
		overrideBinding: fixtureBinding(client),
		ID:              types.StringValue(testID), Name: types.StringValue(testName), Override: types.BoolValue(override),
		Default: types.BoolValue(true), Enabled: types.BoolValue(enabled), Revision: types.Int64Value(revision),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("override = %#v; want %#v", got, want)
	}
}

func fixtureBinding(client *hub.Client) overrideBinding {
	return overrideBinding{
		HubFingerprint:       types.StringValue(client.EndpointFingerprint()),
		PrincipalFingerprint: types.StringValue("09923957e225cc5baeef8ba33a39aeb93b3d767a134b6a38e479374a935f262e"),
	}
}

func requireNoErrors(t *testing.T, diagnostics diag.Diagnostics) {
	t.Helper()
	if diagnostics.HasError() {
		t.Fatalf("unexpected diagnostics: %v", diagnostics)
	}
}

func requireError(t *testing.T, diagnostics diag.Diagnostics, fragments ...string) {
	t.Helper()
	if !diagnostics.HasError() {
		t.Fatal("expected an error diagnostic")
	}
	var messages strings.Builder
	for _, diagnostic := range diagnostics.Errors() {
		fmt.Fprintln(&messages, diagnostic.Summary(), diagnostic.Detail())
	}
	for _, fragment := range fragments {
		if !strings.Contains(messages.String(), fragment) {
			t.Errorf("diagnostics %q do not contain %q", messages.String(), fragment)
		}
	}
}
