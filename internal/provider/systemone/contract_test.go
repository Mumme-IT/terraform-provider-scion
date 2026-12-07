package systemone

import (
	"context"
	"crypto/x509"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const (
	adminPath   = "/api/v1/admin/system-one"
	itemPath    = adminPath + "/instances/example"
	projectID   = "cbca20c2-02e4-4fd8-86a3-ad29ba6e5c4c"
	instanceID  = "c67a7bba-f3fc-47d7-af0f-e321c42d6421"
	bindingPath = "/api/v1/projects/" + projectID + "/system-one/instances"
	session     = `{"id":"hub-admin","principalKind":"user","credentialKind":"interactive","credentialScope":"hub"}`
	listEmpty   = `{"instances":[],"totalCount":0}`
	notFound    = `{"error":{"code":"not_found","message":"system_one_instance not found"}}`
	gateOff     = `{"error":{"code":"not_found","message":"route not found"}}`
	item        = `{"id":"` + instanceID + `","name":"example","adapter":"openai","endpoint":"https://provider.invalid","enabled":true,` +
		`"auth":{"kind":"api_key","secretName":"systemone.instance.` + instanceID + `"}}`
	catalogue = `{"adapters":[{"id":"openai","modelRequired":false,"supportsModelListing":true,` +
		`"defaultEndpoint":"https://provider.invalid","knownModels":[{"id":"model","source":"static"}],` +
		`"authModes":[{"mode":"owned_api_key","authKind":"api_key","customEndpointAllowed":true}]}]}`
)

type reply struct {
	method, target string
	status         int
	body           string
	check          func(string)
	token          string
}

func tlsContract(t *testing.T, replies ...reply) *hub.Client {
	t.Helper()
	return tlsClient(t, tlsContractServer(t, replies...), "local-fixture-session")
}

func tlsContractServer(t *testing.T, replies ...reply) *httptest.Server {
	t.Helper()
	var count atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		index := int(count.Add(1)) - 1
		if index >= len(replies) {
			t.Errorf("unexpected request %s %s", req.Method, req.URL.RequestURI())
			w.WriteHeader(500)
			return
		}
		want := replies[index]
		if req.Method != want.method || req.URL.RequestURI() != want.target {
			t.Errorf("request %d = %s %s; want %s %s", index, req.Method, req.URL.RequestURI(), want.method, want.target)
		}
		if want.token == "" {
			want.token = "local-fixture-session"
		}
		if req.Header.Get("Authorization") != "Bearer "+want.token {
			t.Error("unexpected authorization header")
		}
		input, err := io.ReadAll(req.Body)
		if err != nil {
			t.Error(err)
		}
		if want.check != nil {
			want.check(string(input))
		} else if len(input) != 0 {
			t.Error("unexpected request body")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-ID", "local-request-id")
		w.WriteHeader(want.status)
		_, _ = io.WriteString(w, want.body)
	}))
	t.Cleanup(func() {
		server.Close()
		if n := int(count.Load()); n != len(replies) {
			t.Errorf("got %d requests; want %d", n, len(replies))
		}
	})
	return server
}

func tlsClient(t *testing.T, server *httptest.Server, token string) *hub.Client {
	t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL, token, roots)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func authReply() reply {
	return reply{method: "GET", target: "/api/v1/auth/me", status: 200, body: session}
}

func fixtureCaller(client *hub.Client) string {
	return callerFingerprint(client.EndpointFingerprint(), "user", "hub-admin", "interactive", "hub")
}

func beforeCreate() []reply {
	return []reply{
		authReply(),
		{method: "GET", target: itemPath, status: 404, body: notFound},
		{method: "GET", target: adminPath + "/instances?limit=500", status: 200, body: listEmpty},
		{method: "GET", target: adminPath + "/adapters", status: 200, body: catalogue},
	}
}

func instanceInputs(t *testing.T, r *instanceResource) (tfsdk.Config, tfsdk.Plan, tfsdk.State) {
	t.Helper()
	ctx := context.Background()
	var schema resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &schema)
	state := tfsdk.State{Schema: schema.Schema}
	config := instanceModel{
		Name: types.StringValue("example"), Adapter: types.StringValue("openai"),
		AuthMode: types.StringValue(ownedKey), APIKey: types.StringValue("local-owned-api-key-fixture"),
		APIKeyVersion: types.Int64Value(1), Scopes: types.ListNull(types.StringType),
	}
	if diags := state.Set(ctx, config); diags.HasError() {
		t.Fatal(diags)
	}
	input := tfsdk.Config{Raw: state.Raw, Schema: state.Schema}
	config.APIKey, config.Enabled = types.StringNull(), types.BoolValue(true)
	config.Endpoint, config.SecretName, config.SecretScope = types.StringUnknown(), types.StringUnknown(), types.StringUnknown()
	if diags := state.Set(ctx, config); diags.HasError() {
		t.Fatal(diags)
	}
	plan := tfsdk.Plan{Raw: state.Raw, Schema: state.Schema}
	state.Raw = tftypes.NewValue(state.Raw.Type(), nil)
	return input, plan, state
}

func TestInstanceCreateWriteOnlyAndReadback(t *testing.T) {
	ctx := context.Background()
	check := func(body string) {
		if !strings.Contains(body, `"apiKey":"local-owned-api-key-fixture"`) ||
			!strings.Contains(body, `"endpoint":"https://provider.invalid"`) || strings.Contains(body, "version") {
			t.Error("POST did not use configured key and resolved adapter default")
		}
	}
	for _, status := range []int{201, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			body := item
			if status == 503 {
				body = `{"error":{"code":"unavailable","message":"local-owned-api-key-fixture"}}`
			}
			client := tlsContract(t, append(beforeCreate(),
				reply{method: "POST", target: adminPath + "/instances", status: status, body: body, check: check},
				reply{method: "GET", target: itemPath, status: 200, body: item})...)
			r := NewInstanceResource().(*instanceResource)
			var configured resource.ConfigureResponse
			r.Configure(ctx, resource.ConfigureRequest{ProviderData: client}, &configured)
			if configured.Diagnostics.HasError() {
				t.Fatal(configured.Diagnostics)
			}
			config, plan, empty := instanceInputs(t, r)
			planned := resource.ModifyPlanResponse{Plan: plan}
			r.ModifyPlan(ctx, resource.ModifyPlanRequest{Config: config, Plan: plan, State: empty}, &planned)
			if planned.Diagnostics.HasError() {
				t.Fatal(planned.Diagnostics)
			}
			result := resource.CreateResponse{State: empty}
			r.Create(ctx, resource.CreateRequest{Config: config, Plan: planned.Plan}, &result)
			if status != 201 {
				if !result.Diagnostics.HasError() || !result.State.Raw.IsNull() {
					t.Fatal("uncertain POST incorrectly acquired ownership", result.Diagnostics)
				}
				for _, d := range result.Diagnostics {
					if strings.Contains(d.Detail(), "local-owned-api-key-fixture") {
						t.Error("write-only credential escaped")
					}
				}
				return
			}
			var state instanceModel
			if diags := result.State.Get(ctx, &state); result.Diagnostics.HasError() || diags.HasError() {
				t.Fatal(result.Diagnostics, diags)
			}
			if state.ID.ValueString() != instanceID || !state.APIKey.IsNull() || state.APIKeyVersion.ValueInt64() != 1 {
				t.Fatal("unexpected instance identity or credential state")
			}
		})
	}
}

func TestImportedOwnedInstanceAndReplacement(t *testing.T) {
	ctx := context.Background()
	r := &instanceResource{connection{tlsContract(t, authReply(), reply{method: "GET", target: itemPath, status: 200, body: item})}}
	_, _, empty := instanceInputs(t, r)
	imported := resource.ImportStateResponse{State: empty}
	r.ImportState(ctx, resource.ImportStateRequest{ID: "example"}, &imported)
	var model instanceModel
	if diags := imported.State.Get(ctx, &model); imported.Diagnostics.HasError() || diags.HasError() {
		t.Fatal(imported.Diagnostics, diags)
	}
	if model.ID.ValueString() != instanceID || !model.APIKey.IsNull() || !model.APIKeyVersion.IsNull() {
		t.Fatal("unexpected imported state")
	}
	configState := empty
	config := model
	config.ID, config.Caller, config.Endpoint, config.Enabled = types.StringNull(), types.StringNull(), types.StringNull(), types.BoolNull()
	if diags := configState.Set(ctx, config); diags.HasError() {
		t.Fatal(diags)
	}
	input := tfsdk.Config{Raw: configState.Raw, Schema: empty.Schema}
	model.Endpoint, model.ID, model.Caller = types.StringUnknown(), types.StringUnknown(), types.StringUnknown()
	planState := empty
	if diags := planState.Set(ctx, model); diags.HasError() {
		t.Fatal(diags)
	}
	plan := tfsdk.Plan{Raw: planState.Raw, Schema: empty.Schema}
	result := resource.ModifyPlanResponse{Plan: plan}
	r.ModifyPlan(ctx, resource.ModifyPlanRequest{Config: input, Plan: plan, State: imported.State}, &result)
	if len(result.RequiresReplace) != 0 || result.Diagnostics.HasError() || !result.Plan.Raw.Equal(imported.State.Raw) {
		t.Fatal("import required a key or replacement", result.Diagnostics)
	}
	model.Model = types.StringValue("changed")
	if diags := planState.Set(ctx, model); diags.HasError() {
		t.Fatal(diags)
	}
	plan.Raw = planState.Raw
	result = resource.ModifyPlanResponse{Plan: plan}
	r.ModifyPlan(ctx, resource.ModifyPlanRequest{Config: input, Plan: plan, State: imported.State}, &result)
	if len(result.RequiresReplace) != 1 || !result.Diagnostics.HasError() {
		t.Fatal("owned-key replacement allowed without a key", result.Diagnostics)
	}
}

func TestInstanceCreateNamedSecretAndADC(t *testing.T) {
	const scope = "https://www.googleapis.com/auth/cloud-platform"
	const capabilities = `{"adapters":[{"id":"openai","modelRequired":true,"supportsModelListing":true,` +
		`"defaultEndpoint":"https://provider.invalid","allowedSecretNames":["GEMINI_API_KEY"],` +
		`"defaultSecretName":"GEMINI_API_KEY","allowedSecretScopes":["project_or_hub"],"defaultSecretScope":"project_or_hub",` +
		`"authModes":[{"mode":"secret_ref","authKind":"api_key","customEndpointAllowed":false},` +
		`{"mode":"google_access_token","authKind":"google_access_token","customEndpointAllowed":false,"scopesRequired":true}]}]}`
	ctx := context.Background()
	for _, mode := range []string{namedSecret, googleADC} {
		t.Run(mode, func(t *testing.T) {
			auth, options := `{"kind":"api_key","secretRef":{"name":"GEMINI_API_KEY","scope":"project_or_hub"}}`, ""
			if mode == googleADC {
				auth = `{"kind":"google_access_token","scopes":["` + scope + `"]}`
				options = `,"options":{"quota_project":"test-quota-project"}`
			}
			item := `{"id":"` + instanceID + `","name":"example","adapter":"openai","model":"test-model",` +
				`"endpoint":"https://provider.invalid","enabled":true,"auth":` + auth + options + `}`
			replies := beforeCreate()
			replies[3].body = capabilities
			r := &instanceResource{connection{tlsContract(t, append(replies,
				reply{method: "POST", target: adminPath + "/instances", status: 201, body: item, check: func(body string) {
					if !strings.Contains(body, `"auth":`+auth) || strings.Contains(body, `"apiKey"`) ||
						!strings.Contains(body, `"endpoint":"https://provider.invalid"`) || !strings.Contains(body, options) {
						t.Error("POST did not match the selected credential mode")
					}
				}},
				reply{method: "GET", target: itemPath, status: 200, body: item})...)}}
			_, _, empty := instanceInputs(t, r)
			model := instanceModel{
				Name: types.StringValue("example"), Adapter: types.StringValue("openai"),
				Model: types.StringValue("test-model"), Endpoint: types.StringValue("https://PROVIDER.invalid:443/"),
				AuthMode: types.StringValue(mode), Scopes: types.ListNull(types.StringType),
			}
			if mode == googleADC {
				scopes, diags := types.ListValueFrom(ctx, types.StringType, []string{scope})
				if diags.HasError() {
					t.Fatal(diags)
				}
				model.Scopes, model.QuotaProject = scopes, types.StringValue("test-quota-project")
			}
			state := empty
			if diags := state.Set(ctx, model); diags.HasError() {
				t.Fatal(diags)
			}
			config := tfsdk.Config{Raw: state.Raw, Schema: state.Schema}
			model.Enabled = types.BoolValue(true)
			model.SecretName, model.SecretScope = types.StringUnknown(), types.StringUnknown()
			if diags := state.Set(ctx, model); diags.HasError() {
				t.Fatal(diags)
			}
			result := resource.CreateResponse{State: empty}
			r.Create(ctx, resource.CreateRequest{Config: config, Plan: tfsdk.Plan{Raw: state.Raw, Schema: state.Schema}}, &result)
			var observed instanceModel
			if diags := result.State.Get(ctx, &observed); result.Diagnostics.HasError() || diags.HasError() {
				t.Fatal(result.Diagnostics, diags)
			}
			if observed.ID.ValueString() != instanceID || !observed.Endpoint.Equal(model.Endpoint) || !observed.APIKey.IsNull() {
				t.Fatal("instance identity, endpoint or key was not preserved correctly")
			}
		})
	}
}

func TestInstanceRefreshAbsence(t *testing.T) {
	for _, scenario := range []struct {
		name string
		list reply
		gone bool
	}{
		{"closed gate", reply{status: 404, body: gateOff}, false},
		{"incomplete", reply{status: 200, body: `{"instances":[],"totalCount":1}`}, false},
		{"present", reply{status: 200, body: `{"instances":[` + item + `],"totalCount":1}`}, false},
		{"absent", reply{status: 200, body: listEmpty}, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx := context.Background()
			scenario.list.method, scenario.list.target = "GET", adminPath+"/instances?limit=500"
			r := &instanceResource{connection{tlsContract(t, authReply(),
				reply{method: "GET", target: itemPath, status: 404, body: notFound}, scenario.list)}}
			_, _, state := instanceInputs(t, r)
			model := instanceModel{
				ID: types.StringValue(instanceID), Name: types.StringValue("example"),
				Caller: types.StringValue(fixtureCaller(r.client)), Scopes: types.ListNull(types.StringType),
			}
			if diags := state.Set(ctx, model); diags.HasError() {
				t.Fatal(diags)
			}
			result := resource.ReadResponse{State: state}
			r.Read(ctx, resource.ReadRequest{State: state}, &result)
			if result.State.Raw.IsNull() != scenario.gone || result.Diagnostics.HasError() == scenario.gone {
				t.Fatal("unexpected refresh result", result.Diagnostics)
			}
		})
	}
}

func TestInstanceDeleteVerifiesAbsenceAfterUnknownOutcome(t *testing.T) {
	ctx := context.Background()
	for _, scenario := range []struct {
		name    string
		present bool
	}{{"absent", false}, {"present", true}} {
		t.Run(scenario.name, func(t *testing.T) {
			replies := []reply{authReply(),
				{method: "GET", target: itemPath, status: 200, body: item},
				{method: "GET", target: itemPath + "/projects", status: 200, body: `{"instance":"example","projects":[]}`},
				{method: "DELETE", target: itemPath, status: 503, body: `{"error":{"code":"unavailable"}}`},
			}
			if scenario.present {
				replies = append(replies, reply{method: "GET", target: itemPath, status: 200, body: item})
			} else {
				replies = append(replies, reply{method: "GET", target: itemPath, status: 404, body: notFound},
					reply{method: "GET", target: adminPath + "/instances?limit=500", status: 200, body: listEmpty})
			}
			r := &instanceResource{connection{tlsContract(t, replies...)}}
			_, _, state := instanceInputs(t, r)
			model := instanceModel{
				ID: types.StringValue(instanceID), Name: types.StringValue("example"),
				Caller: types.StringValue(fixtureCaller(r.client)), Scopes: types.ListNull(types.StringType),
			}
			if diags := state.Set(ctx, model); diags.HasError() {
				t.Fatal(diags)
			}
			result := resource.DeleteResponse{State: state}
			r.Delete(ctx, resource.DeleteRequest{State: state}, &result)
			if result.Diagnostics.HasError() != scenario.present || result.State.Raw.IsNull() == scenario.present {
				t.Fatal("unexpected delete state after readback", result.Diagnostics)
			}
		})
	}
}

func TestInstanceDeleteDoesNotPruneBindings(t *testing.T) {
	ctx := context.Background()
	client := tlsContract(t, authReply(),
		reply{method: "GET", target: itemPath, status: 200, body: item},
		reply{method: "GET", target: itemPath + "/projects", status: 200, body: `{"instance":"example","projects":[{"id":"` + projectID + `","name":"project"}]}`})
	r := &instanceResource{connection{client}}
	_, _, state := instanceInputs(t, r)
	model := instanceModel{
		ID: types.StringValue(instanceID), Name: types.StringValue("example"),
		Caller: types.StringValue(fixtureCaller(client)), Scopes: types.ListNull(types.StringType),
	}
	if diags := state.Set(ctx, model); diags.HasError() {
		t.Fatal(diags)
	}
	result := resource.DeleteResponse{State: state}
	r.Delete(ctx, resource.DeleteRequest{State: state}, &result)
	if !result.Diagnostics.HasError() || result.State.Raw.IsNull() {
		t.Fatal("instance with project bindings deleted")
	}
}

func TestBindingLifecycleTouchesOnlyOneEntry(t *testing.T) {
	ctx := context.Background()
	before := `{"projectId":"` + projectID + `","instances":["foreign"]}`
	after := `{"projectId":"` + projectID + `","instances":["example","foreign"]}`
	uat := authReply()
	uat.body = `{"id":"project-owner","principalKind":"user","credentialKind":"uat","credentialScope":"project:` + projectID + `"}`
	client := tlsContract(t,
		uat, reply{method: "GET", target: bindingPath, status: 200, body: before},
		reply{method: "PUT", target: bindingPath + "/example", status: 200, body: after},
		reply{method: "GET", target: bindingPath, status: 200, body: after},
		uat, reply{method: "GET", target: bindingPath, status: 200, body: after},
		uat, reply{method: "GET", target: bindingPath, status: 200, body: after},
		reply{method: "DELETE", target: bindingPath + "/example", status: 503, body: `{"error":{"code":"unavailable"}}`},
		reply{method: "GET", target: bindingPath, status: 200, body: before})
	r := NewProjectBindingResource().(*bindingResource)
	r.client = client
	var schema resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &schema)
	state := tfsdk.State{Schema: schema.Schema}
	if diags := state.Set(ctx, bindingModel{ProjectID: types.StringValue(projectID), Name: types.StringValue("example")}); diags.HasError() {
		t.Fatal(diags)
	}
	result := resource.CreateResponse{State: tfsdk.State{Schema: schema.Schema}}
	r.Create(ctx, resource.CreateRequest{Plan: tfsdk.Plan{Raw: state.Raw, Schema: state.Schema}}, &result)
	if result.Diagnostics.HasError() {
		t.Fatal(result.Diagnostics)
	}
	imported := resource.ImportStateResponse{State: tfsdk.State{Schema: state.Schema}}
	r.ImportState(ctx, resource.ImportStateRequest{ID: projectID + "/example"}, &imported)
	if imported.Diagnostics.HasError() || !result.State.Raw.Equal(imported.State.Raw) {
		t.Fatal("binding import did not produce identical identity/state", imported.Diagnostics)
	}
	deleted := resource.DeleteResponse{State: imported.State}
	r.Delete(ctx, resource.DeleteRequest{State: imported.State}, &deleted)
	if deleted.Diagnostics.HasError() || !deleted.State.Raw.IsNull() {
		t.Fatal("binding delete not verified", deleted.Diagnostics)
	}
}

func TestBindingRetainsStateOnScopeAndGateErrors(t *testing.T) {
	ctx := context.Background()
	for _, scenario := range []struct {
		name    string
		replies []reply
	}{
		{"wrong caller", []reply{{method: "GET", target: "/api/v1/auth/me", status: 200, body: strings.Replace(session, "hub-admin", "other-admin", 1)}}},
		{"gate closed", []reply{authReply(), {method: "GET", target: bindingPath, status: 404, body: gateOff}}},
		{"wrong project", []reply{authReply(), {method: "GET", target: bindingPath, status: 200, body: `{"projectId":"` + instanceID + `","instances":[]}`}}},
		{"error in success response", []reply{authReply(), {method: "GET", target: bindingPath, status: 200, body: `{"projectId":"` + projectID + `","instances":[],"error":{"code":"forbidden"}}`}}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			r := &bindingResource{connection{tlsContract(t, scenario.replies...)}}
			var schema resource.SchemaResponse
			r.Schema(ctx, resource.SchemaRequest{}, &schema)
			state := tfsdk.State{Schema: schema.Schema}
			model := newBindingState(projectID, "example", fixtureCaller(r.client))
			if diags := state.Set(ctx, model); diags.HasError() {
				t.Fatal(diags)
			}
			result := resource.ReadResponse{State: state}
			r.Read(ctx, resource.ReadRequest{State: state}, &result)
			if !result.Diagnostics.HasError() || !result.State.Raw.Equal(state.Raw) {
				t.Fatal("binding lost state")
			}
		})
	}
}

func TestStoredCallerIsBoundToHubEndpoint(t *testing.T) {
	ctx := context.Background()
	const renewedToken = "renewed-fixture-session"
	renewedAuth := authReply()
	renewedAuth.token = renewedToken
	instanceRead := reply{method: "GET", target: itemPath, status: 200, body: item}
	bindingRead := reply{method: "GET", target: bindingPath, status: 200,
		body: `{"projectId":"` + projectID + `","instances":["example"]}`}
	renewedInstanceRead, renewedBindingRead := instanceRead, bindingRead
	renewedInstanceRead.token, renewedBindingRead.token = renewedToken, renewedToken

	original := tlsContractServer(t,
		authReply(), instanceRead, renewedAuth, renewedInstanceRead,
		authReply(), bindingRead, renewedAuth, renewedBindingRead)
	oldClient := tlsClient(t, original, "local-fixture-session")
	renewedClient := tlsClient(t, original, renewedToken)
	// The other Hub returns the same principal and credential boundary. It
	// must receive no System One requests during refresh or delete.
	otherClient := tlsContract(t, authReply(), authReply(), authReply(), authReply())

	for _, target := range []struct {
		name     string
		resource resource.Resource
		importID string
	}{
		{"instance", NewInstanceResource(), "example"},
		{"binding", NewProjectBindingResource(), projectID + "/example"},
	} {
		t.Run(target.name, func(t *testing.T) {
			configure := func(client *hub.Client) {
				t.Helper()
				var response resource.ConfigureResponse
				target.resource.(resource.ResourceWithConfigure).Configure(ctx, resource.ConfigureRequest{ProviderData: client}, &response)
				if response.Diagnostics.HasError() {
					t.Fatal(response.Diagnostics)
				}
			}
			var schema resource.SchemaResponse
			target.resource.Schema(ctx, resource.SchemaRequest{}, &schema)
			configure(oldClient)
			imported := resource.ImportStateResponse{State: tfsdk.State{Schema: schema.Schema}}
			target.resource.(resource.ResourceWithImportState).ImportState(ctx, resource.ImportStateRequest{ID: target.importID}, &imported)
			if imported.Diagnostics.HasError() {
				t.Fatal(imported.Diagnostics)
			}
			var caller types.String
			if diags := imported.State.GetAttribute(ctx, path.Root("caller"), &caller); diags.HasError() {
				t.Fatal(diags)
			}
			if caller.ValueString() != fixtureCaller(oldClient) || len(caller.ValueString()) != 64 {
				t.Fatal("state does not contain the caller fingerprint")
			}

			configure(renewedClient)
			read := resource.ReadResponse{State: imported.State}
			target.resource.Read(ctx, resource.ReadRequest{State: imported.State}, &read)
			if read.Diagnostics.HasError() || !read.State.Raw.Equal(imported.State.Raw) {
				t.Fatal("renewing the token changed or invalidated state", read.Diagnostics)
			}

			configure(otherClient)
			read = resource.ReadResponse{State: imported.State}
			target.resource.Read(ctx, resource.ReadRequest{State: imported.State}, &read)
			if !read.Diagnostics.HasError() || !read.State.Raw.Equal(imported.State.Raw) {
				t.Fatal("refresh did not refuse the new endpoint and retain state", read.Diagnostics)
			}
			deleted := resource.DeleteResponse{State: imported.State}
			target.resource.Delete(ctx, resource.DeleteRequest{State: imported.State}, &deleted)
			if !deleted.Diagnostics.HasError() || !deleted.State.Raw.Equal(imported.State.Raw) {
				t.Fatal("delete did not refuse the new endpoint and retain state", deleted.Diagnostics)
			}
		})
	}
}

func TestAdapterAndProjectsDataSources(t *testing.T) {
	ctx := context.Background()
	client := tlsContract(t,
		reply{method: "GET", target: adminPath + "/adapters", status: 200, body: catalogue},
		reply{method: "GET", target: itemPath + "/projects", status: 200, body: `{"instance":"example","projects":[{"id":"` + projectID + `","name":"project"}]}`})
	for _, ds := range []datasource.DataSourceWithConfigure{NewAdaptersDataSource().(*adaptersDataSource), NewInstanceProjectsDataSource().(*instanceProjectsDataSource)} {
		var schema datasource.SchemaResponse
		ds.Schema(ctx, datasource.SchemaRequest{}, &schema)
		var configure datasource.ConfigureResponse
		ds.Configure(ctx, datasource.ConfigureRequest{ProviderData: client}, &configure)
		if configure.Diagnostics.HasError() {
			t.Fatal(configure.Diagnostics)
		}
		state := tfsdk.State{Schema: schema.Schema}
		if _, ok := ds.(*instanceProjectsDataSource); ok {
			if diags := state.Set(ctx, instanceProjectsModel{Name: "example"}); diags.HasError() {
				t.Fatal(diags)
			}
		}
		result := datasource.ReadResponse{State: state}
		ds.Read(ctx, datasource.ReadRequest{Config: tfsdk.Config{Raw: state.Raw, Schema: state.Schema}}, &result)
		if result.Diagnostics.HasError() || result.State.Raw.IsNull() {
			t.Fatal(result.Diagnostics)
		}
	}
}

func TestProbeRunsOnlyOnInvokeAndRedactsProviderResult(t *testing.T) {
	ctx := context.Background()
	client := tlsContract(t, reply{method: "POST", target: itemPath + "/probe", status: 200,
		body: `{"class":"uncertain","reason":"PRIVATE_REMOTE_RESULT","evaluation":{"text":"PRIVATE_REMOTE_RESULT"}}`,
		check: func(body string) {
			if !strings.Contains(body, `"probeText":"synthetic text"`) || !strings.Contains(body, `"spec":{`) {
				t.Error("expected a single inline probe request")
			}
		}})
	a := NewProbeAction().(*probeAction)
	a.client = client
	var schema action.SchemaResponse
	a.Schema(ctx, action.SchemaRequest{}, &schema)
	state := tfsdk.State{Schema: schema.Schema}
	model := probeConfig{
		Name: types.StringValue("example"), Confirm: types.BoolValue(true),
		Spec: types.StringValue(`{"version":1}`), Text: types.StringValue("synthetic text"),
		Params: types.MapNull(types.StringType),
	}
	if diags := state.Set(ctx, model); diags.HasError() {
		t.Fatal(diags)
	}
	config := tfsdk.Config{Raw: state.Raw, Schema: state.Schema}
	validation := action.ValidateConfigResponse{}
	a.ValidateConfig(ctx, action.ValidateConfigRequest{Config: config}, &validation)
	if validation.Diagnostics.HasError() {
		t.Fatal(validation.Diagnostics)
	}
	result := action.InvokeResponse{}
	a.Invoke(ctx, action.InvokeRequest{Config: config}, &result)
	if !result.Diagnostics.HasError() {
		t.Fatal("uncertain probe was reported as successful")
	}
	for _, d := range result.Diagnostics {
		if strings.Contains(d.Detail(), "PRIVATE_REMOTE_RESULT") || !strings.Contains(d.Detail(), "local-request-id") {
			t.Fatal("unsafe or incomplete probe diagnostic")
		}
	}
}
