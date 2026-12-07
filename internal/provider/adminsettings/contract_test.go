package adminsettings

import (
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	operatorID = "7aeccf41-a18b-45d0-858a-ec9851d1b3c2"
	itemID     = "a18d4d11-e65a-44bb-8dff-a7fabbaaef18"
	peerID     = "72e9b71d-c2b6-44c9-b5e9-16a4a27b68fb"
	marker     = "secret-that-must-not-leak"
	email      = "member+scion@example.org"
	configPath = "/api/v1/admin/server-config"
	allowPath  = "/api/v1/admin/allow-list"
	hookPath   = "/api/v1/admin/lifecycle-hooks"
	localToken = "local-fixture-token"
)

type step struct {
	method, target string
	status         int
	response       string
	request        string
}

func get(target, response string) step { return step{http.MethodGet, target, 200, response, ""} }

func operatorStep() step {
	return get("/api/v1/auth/me", `{"id":"`+operatorID+`","role":"super_admin","credentialScope":"hub","email":"`+marker+`"}`)
}

func contractClient(t *testing.T, steps ...step) *hub.Client {
	t.Helper()
	server := contractServer(t, steps, func(int) string { return localToken })
	return clientForServer(t, server, localToken)
}

func contractServer(t *testing.T, steps []step, tokenForRequest func(int) string) *httptest.Server {
	t.Helper()
	var lock sync.Mutex
	position := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lock.Lock()
		defer lock.Unlock()
		if position >= len(steps) {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(500)
			return
		}
		want := steps[position]
		wantToken := tokenForRequest(position)
		position++
		target := r.URL.Path
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		if r.Method != want.method || target != want.target || r.Header.Get("Authorization") != "Bearer "+wantToken {
			t.Errorf("step %d: unexpected request %s %s", position, r.Method, r.URL)
			w.WriteHeader(500)
			return
		}
		payload, err := io.ReadAll(r.Body)
		if err != nil || string(payload) != want.request {
			t.Errorf("step %d: request body %s; want %s", position, payload, want.request)
			w.WriteHeader(500)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-ID", "local-contract-request")
		w.WriteHeader(want.status)
		_, _ = io.WriteString(w, want.response)
	}))
	t.Cleanup(func() {
		server.Close()
		lock.Lock()
		defer lock.Unlock()
		if position != len(steps) {
			t.Errorf("used %d of %d expected requests", position, len(steps))
		}
	})
	return server
}

func clientForServer(t *testing.T, server *httptest.Server, token string) *hub.Client {
	t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL, token, roots)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func noErrors(t *testing.T, diagnostics diag.Diagnostics) {
	t.Helper()
	if diagnostics.HasError() {
		t.Fatalf("unexpected diagnostics: %v", diagnostics)
	}
}

func cleanFailure(t *testing.T, diagnostics diag.Diagnostics, contains string) {
	t.Helper()
	text := fmt.Sprint(diagnostics)
	if !diagnostics.HasError() || !strings.Contains(text, contains) || strings.Contains(text, marker) {
		t.Fatalf("unexpected diagnostics: %s", text)
	}
}

func configureResource(t *testing.T, r resource.Resource, client *hub.Client, suffix string) tfsdk.State {
	t.Helper()
	var metadata resource.MetadataResponse
	r.Metadata(t.Context(), resource.MetadataRequest{ProviderTypeName: "scion"}, &metadata)
	if metadata.TypeName != "scion_"+suffix {
		t.Fatalf("resource type: %s", metadata.TypeName)
	}
	var response resource.ConfigureResponse
	r.(resource.ResourceWithConfigure).Configure(t.Context(), resource.ConfigureRequest{ProviderData: client}, &response)
	noErrors(t, response.Diagnostics)
	var schema resource.SchemaResponse
	r.Schema(t.Context(), resource.SchemaRequest{}, &schema)
	blank := tfsdk.State{Schema: schema.Schema}
	blank.RemoveResource(t.Context())
	return blank
}

func readData(t *testing.T, d datasource.DataSource, config any, client *hub.Client, suffix string) string {
	t.Helper()
	var metadata datasource.MetadataResponse
	d.Metadata(t.Context(), datasource.MetadataRequest{ProviderTypeName: "scion"}, &metadata)
	if metadata.TypeName != "scion_"+suffix {
		t.Fatalf("data source type: %s", metadata.TypeName)
	}
	var schema datasource.SchemaResponse
	d.Schema(t.Context(), datasource.SchemaRequest{}, &schema)
	var configured datasource.ConfigureResponse
	d.(datasource.DataSourceWithConfigure).Configure(t.Context(), datasource.ConfigureRequest{ProviderData: client}, &configured)
	noErrors(t, configured.Diagnostics)
	state := tfsdk.State{Schema: schema.Schema}
	state.RemoveResource(t.Context())
	if config != nil {
		noErrors(t, state.Set(t.Context(), config))
	}
	resp := datasource.ReadResponse{State: state}
	d.Read(t.Context(), datasource.ReadRequest{Config: tfsdk.Config{Schema: state.Schema, Raw: state.Raw}}, &resp)
	noErrors(t, resp.Diagnostics)
	text := resp.State.Raw.String()
	if strings.Contains(text, marker) || strings.Contains(text, "local-fixture-token") {
		t.Fatal("data source saved sensitive content")
	}
	return text
}

func planFor(t *testing.T, state tfsdk.State, model any) tfsdk.Plan {
	t.Helper()
	plan := tfsdk.Plan{Schema: state.Schema}
	noErrors(t, plan.Set(t.Context(), model))
	return plan
}

func importItem(t *testing.T, r resource.Resource, blank tfsdk.State, id string) tfsdk.State {
	t.Helper()
	resp := resource.ImportStateResponse{State: blank}
	r.(resource.ResourceWithImportState).ImportState(t.Context(), resource.ImportStateRequest{ID: id}, &resp)
	noErrors(t, resp.Diagnostics)
	if resp.State.Raw.IsNull() || strings.Contains(resp.State.Raw.String(), marker) {
		t.Fatal("import produced missing or unsafe state")
	}
	return resp.State
}

const quotaSchema = `{"sections":{"quotas":{"schema":{"type":"object","properties":{"enforce_broker_quotas":{"type":"boolean","description":"` + marker + `"}},"additionalProperties":false},"koanf_paths":["quotas.enforce_broker_quotas"]}}}`

func quotaView(source, origin string, revision int, value string) string {
	return fmt.Sprintf(`{"settings_tier":"db","schema_version":"1","section_metadata":{"quotas":{"source":%q,"origin":%q,"revision":%d,"updated_at":"2026-01-02T03:04:05Z","updated_by":%q},"experiments":{"source":"db","origin":"managed","revision":19,"updated_by":%q}},"quotas":{"enforce_broker_quotas":%s},"experiments":{"cedar":%q},"env_values":{"hidden":%q}}`,
		source, origin, revision, marker, marker, value, marker, marker)
}

func TestQuotaImportUpdateAndSelectiveReset(t *testing.T) {
	before := quotaView("db", "managed", 7, "false")
	after := quotaView("db", "managed", 8, "true")
	fallback := quotaView("file", "", 0, "false")
	client := contractClient(t,
		operatorStep(), get(configPath+"/schema", quotaSchema), get(configPath, before),
		operatorStep(), get(configPath+"/schema", quotaSchema), get(configPath, before),
		step{http.MethodPut, configPath, 200, `{"status":"saved","reload":{"applied":["quotas"],"requires_restart":[]},"warnings":["` + marker + `"]}`,
			`{"quotas":{"enforce_broker_quotas":true},"expected_revisions":{"quotas":7}}`},
		get(configPath, after),
		operatorStep(), get(configPath+"/schema", quotaSchema), get(configPath, after),
		step{http.MethodDelete, configPath + "/sections/quotas", 200, `{"reset":true,"section":"quotas"}`, ""},
		get(configPath, fallback), get(configPath, fallback),
	)
	r := NewServerConfigSectionResource()
	blank := configureResource(t, r, client, "server_config_section")
	prior := importItem(t, r, blank, "hub/quotas")
	var model quotaModel
	noErrors(t, prior.Get(t.Context(), &model))
	if model.Enforce.ValueBool() || model.Revision.ValueInt64() != 7 {
		t.Fatalf("unexpected imported quota: %#v", model)
	}
	model.Enforce = types.BoolValue(true)
	resp := resource.UpdateResponse{State: prior}
	r.Update(t.Context(), resource.UpdateRequest{State: prior, Plan: planFor(t, prior, model)}, &resp)
	noErrors(t, resp.Diagnostics)
	noErrors(t, resp.State.Get(t.Context(), &model))
	if !model.Enforce.ValueBool() || model.Revision.ValueInt64() != 8 {
		t.Fatalf("unexpected updated quota: %#v", model)
	}
	deleted := resource.DeleteResponse{State: resp.State}
	r.Delete(t.Context(), resource.DeleteRequest{State: resp.State}, &deleted)
	noErrors(t, deleted.Diagnostics)
	data := readData(t, NewServerConfigSectionDataSource(), configSectionModel{Name: types.StringValue("experiments")}, client, "server_config_section")
	if !strings.Contains(data, `"revision":tftypes.Number<"19">`) || strings.Contains(data, `cedar`) {
		t.Fatalf("unexpected neighboring section state: %s", data)
	}
}

func TestQuotaCreateAndRead(t *testing.T) {
	stored := quotaView("db", "managed", 1, "false")
	client := contractClient(t,
		operatorStep(), get(configPath+"/schema", quotaSchema), get(configPath, quotaView("default", "", 0, "null")),
		step{http.MethodPut, configPath, 200, `{"status":"saved","reload":{"applied":["quotas"],"applied_keys":["quotas.enforce_broker_quotas"],"requires_restart":[],"pending_restart":[],"skipped":[]}}`,
			`{"quotas":{"enforce_broker_quotas":false},"expected_revisions":{"quotas":0}}`},
		get(configPath, stored), operatorStep(), get(configPath, stored),
	)
	r := NewServerConfigSectionResource()
	blank := configureResource(t, r, client, "server_config_section")
	resp := resource.CreateResponse{State: blank}
	r.Create(t.Context(), resource.CreateRequest{Plan: planFor(t, blank, quotaModel{
		Name: types.StringValue(quotaName), Enforce: types.BoolValue(false),
	})}, &resp)
	noErrors(t, resp.Diagnostics)
	read := resource.ReadResponse{State: resp.State}
	r.Read(t.Context(), resource.ReadRequest{State: resp.State}, &read)
	noErrors(t, read.Diagnostics)
	if !resp.State.Raw.Equal(read.State.Raw) || strings.Contains(read.State.Raw.String(), marker) {
		t.Fatal("refresh changed quota state or leaked unrelated settings")
	}
}

func TestQuotaRefusesForeignSectionsAndAmbiguousWrites(t *testing.T) {
	t.Run("experiments is read-only", func(t *testing.T) {
		r := NewServerConfigSectionResource()
		state := configureResource(t, r, contractClient(t), "server_config_section")
		resp := resource.CreateResponse{State: state}
		r.Create(t.Context(), resource.CreateRequest{Plan: planFor(t, state, quotaModel{
			Name: types.StringValue("experiments"), Enforce: types.BoolValue(false),
		})}, &resp)
		cleanFailure(t, resp.Diagnostics, "Set name to quotas")
		imported := resource.ImportStateResponse{State: state}
		r.(resource.ResourceWithImportState).ImportState(t.Context(), resource.ImportStateRequest{ID: "hub/experiments"}, &imported)
		cleanFailure(t, imported.Diagnostics, "Other sections are read-only")
	})
	t.Run("create does not replay", func(t *testing.T) {
		client := contractClient(t, operatorStep(), get(configPath+"/schema", quotaSchema), get(configPath, quotaView("default", "", 0, "null")),
			step{http.MethodPut, configPath, 500, `{"error":{"code":"internal_error","message":"` + marker + `"}}`,
				`{"quotas":{"enforce_broker_quotas":false},"expected_revisions":{"quotas":0}}`})
		r := NewServerConfigSectionResource()
		state := configureResource(t, r, client, "server_config_section")
		resp := resource.CreateResponse{State: state}
		r.Create(t.Context(), resource.CreateRequest{Plan: planFor(t, state, quotaModel{
			Name: types.StringValue("quotas"), Enforce: types.BoolValue(false),
		})}, &resp)
		cleanFailure(t, resp.Diagnostics, "HTTP 500")
		if !resp.State.Raw.IsNull() {
			t.Fatal("unconfirmed create produced state")
		}
	})
	t.Run("reset refuses newer revision", func(t *testing.T) {
		client := contractClient(t, operatorStep(), get(configPath+"/schema", quotaSchema), get(configPath, quotaView("db", "managed", 7, "false")),
			operatorStep(), get(configPath+"/schema", quotaSchema), get(configPath, quotaView("db", "managed", 8, "false")))
		r := NewServerConfigSectionResource()
		blank := configureResource(t, r, client, "server_config_section")
		prior := importItem(t, r, blank, "hub/quotas")
		resp := resource.DeleteResponse{State: prior}
		r.Delete(t.Context(), resource.DeleteRequest{State: prior}, &resp)
		cleanFailure(t, resp.Diagnostics, "changed since the prior state")
	})
	t.Run("reset refuses reused revision", func(t *testing.T) {
		before := quotaView("db", "managed", 1, "false")
		replacement := strings.Replace(before, "2026-01-02T03:04:05Z", "2026-02-02T03:04:05Z", 1)
		client := contractClient(t, operatorStep(), get(configPath+"/schema", quotaSchema), get(configPath, before),
			operatorStep(), get(configPath+"/schema", quotaSchema), get(configPath, replacement))
		r := NewServerConfigSectionResource()
		prior := importItem(t, r, configureResource(t, r, client, "server_config_section"), "hub/quotas")
		resp := resource.DeleteResponse{State: prior}
		r.Delete(t.Context(), resource.DeleteRequest{State: prior}, &resp)
		cleanFailure(t, resp.Diagnostics, "changed since the prior state")
	})
}

func TestQuotaImportRefusesNonExplicitAndRedactedRows(t *testing.T) {
	for _, test := range []struct {
		name, response, diagnostic string
	}{
		{"fallback", quotaView("file", "", 0, "true"), "No managed quota section to import"},
		{"file backend", `{"settings_tier":"file","schema_version":"1","quotas":{"enforce_broker_quotas":true}}`, "verified DB-backed quota"},
		{"seeded", quotaView("db", "seeded", 1, "true"), "seeded or has no verifiable managed value"},
		{"unset value", quotaView("db", "managed", 1, "null"), "seeded or has no verifiable managed value"},
		{"env override", strings.Replace(quotaView("db", "managed", 1, "true"), `"env_values"`, `"env_overrides":["quotas.enforce_broker_quotas"],"env_values"`, 1), "environment override"},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := contractClient(t, operatorStep(), get(configPath+"/schema", quotaSchema), get(configPath, test.response))
			r := NewServerConfigSectionResource()
			blank := configureResource(t, r, client, "server_config_section")
			resp := resource.ImportStateResponse{State: blank}
			r.(resource.ResourceWithImportState).ImportState(t.Context(), resource.ImportStateRequest{ID: quotaID}, &resp)
			cleanFailure(t, resp.Diagnostics, test.diagnostic)
			if !resp.State.Raw.IsNull() {
				t.Fatal("unverified quota produced state")
			}
		})
	}
}

func TestOperationalDataSourcesOnlyUseSafeGETs(t *testing.T) {
	client := contractClient(t,
		get(configPath+"/schema", quotaSchema),
		get("/api/v1/admin/maintenance", `{"enabled":true,"break_glass":true,"message":"`+marker+`"}`),
		get("/api/v1/admin/project-defaults", `{"default_scratchpad":false,"revision":0,"other":"`+marker+`"}`),
		get("/api/v1/admin/integrations", `[{"name":"slack","platform":"slack","self_managed":false,"deployment_mode":"plugin","status":{"connected":true,"health":"degraded","message":"`+marker+`","details":{"token":"`+marker+`"}}},{"name":"`+marker+`"}]`),
	)
	for _, test := range []struct {
		source datasource.DataSource
		suffix string
		field  string
	}{
		{NewServerConfigSchemaDataSource(), "server_config_schema", "enforce_broker_quotas"},
		{NewMaintenanceStatusDataSource(), "maintenance_status", "break_glass"},
		{NewProjectDefaultsDataSource(), "project_defaults", "default_scratchpad"},
		{NewAdminIntegrationsDataSource(), "admin_integrations", "degraded"},
	} {
		if state := readData(t, test.source, nil, client, test.suffix); !strings.Contains(state, test.field) {
			t.Fatalf("expected %s in %s", test.field, state)
		}
	}
}

func TestRedactedSectionOnlyProjectsAllowListedFields(t *testing.T) {
	client := contractClient(t, get(configPath, `{"settings_tier":"db","schema_version":"1","section_metadata":{"agent_secrets":{"source":"db","origin":"managed","revision":4,"updated_by":"`+marker+`"}},"agent_secrets":{"user_scope_only":true,"secret":"`+marker+`"}}`))
	state := readData(t, NewServerConfigSectionDataSource(), configSectionModel{Name: types.StringValue("agent_secrets")}, client, "server_config_section")
	if !strings.Contains(state, `"agent_secrets_user_scope_only":tftypes.Bool<"true">`) {
		t.Fatalf("missing allowed boolean in %s", state)
	}
}

const emptyInvited = `{"items":[],"totalCount":0}`

func invite(id string) string {
	return fmt.Sprintf(`{"id":%q,"email":%q,"note":%q,"addedBy":%q}`, id, email, marker, marker)
}

func inviteList(id string) string { return `{"items":[` + invite(id) + `],"totalCount":1}` }

func TestAllowListEntryCreateImportAndDelete(t *testing.T) {
	client := contractClient(t,
		operatorStep(), get(allowPath, emptyInvited),
		step{http.MethodPost, allowPath, 201, invite(itemID), `{"email":"` + email + `"}`},
		operatorStep(), get(allowPath, inviteList(itemID)),
		operatorStep(), get(allowPath, inviteList(itemID)),
		operatorStep(), get(allowPath, inviteList(itemID)),
		step{http.MethodDelete, allowPath + "/" + email, 200, `{"status":"removed"}`, ""},
		operatorStep(), get(allowPath, emptyInvited),
	)
	r := NewAllowListEntryResource()
	blank := configureResource(t, r, client, "allow_list_entry")
	resp := resource.CreateResponse{State: blank}
	r.Create(t.Context(), resource.CreateRequest{Plan: planFor(t, blank, allowListModel{Email: types.StringValue(email)})}, &resp)
	noErrors(t, resp.Diagnostics)
	imported := importItem(t, r, blank, itemID)
	if !resp.State.Raw.Equal(imported.Raw) {
		t.Fatal("created and imported entries differ")
	}
	deleted := resource.DeleteResponse{State: imported}
	r.Delete(t.Context(), resource.DeleteRequest{State: imported}, &deleted)
	noErrors(t, deleted.Diagnostics)
}

func TestAllowListPaginationAndNoAdoption(t *testing.T) {
	items := make([]allowListEntry, 50)
	for i := range items {
		items[i] = allowListEntry{ID: fmt.Sprintf("74e9b71d-c2b6-44c9-b5e9-%012x", i), Email: fmt.Sprintf("peer%d@example.org", i)}
	}
	first, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	client := contractClient(t,
		operatorStep(), get(allowPath, `{"items":`+string(first)+`,"totalCount":51,"nextCursor":"offset+opaque"}`),
		get(allowPath+"?cursor=offset%2Bopaque", `{"items":[`+invite(itemID)+`],"totalCount":51}`),
		operatorStep(), get(allowPath, inviteList(peerID)),
	)
	r := NewAllowListEntryResource()
	prior := importItem(t, r, configureResource(t, r, client, "allow_list_entry"), itemID)
	deleted := resource.DeleteResponse{State: prior}
	r.Delete(t.Context(), resource.DeleteRequest{State: prior}, &deleted)
	cleanFailure(t, deleted.Diagnostics, "no longer identify the same entry")
}

func TestResourceRejectsDifferentHubUserBeforeMutation(t *testing.T) {
	client := contractClient(t,
		operatorStep(), get(allowPath, inviteList(itemID)),
		get("/api/v1/auth/me", `{"id":"`+peerID+`","role":"super_admin","credentialScope":"hub"}`),
	)
	r := NewAllowListEntryResource()
	prior := importItem(t, r, configureResource(t, r, client, "allow_list_entry"), itemID)
	resp := resource.DeleteResponse{State: prior}
	r.Delete(t.Context(), resource.DeleteRequest{State: prior}, &resp)
	cleanFailure(t, resp.Diagnostics, "differs from the user recorded in state")
}

func TestResourcesBindStateToHubAPIBase(t *testing.T) {
	const renewedToken = "renewed-fixture-token"
	quota := get(configPath, quotaView("db", "managed", 7, "false"))
	allow := get(allowPath, inviteList(itemID))
	hook := get(hookPath+"/"+itemID, hookDoc(1, false, ""))
	for _, test := range []struct {
		suffix, id  string
		constructor func() resource.Resource
		importReads []step
		refreshRead step
	}{
		{"server_config_section", quotaID, NewServerConfigSectionResource, []step{get(configPath+"/schema", quotaSchema), quota}, quota},
		{"allow_list_entry", itemID, NewAllowListEntryResource, []step{allow}, allow},
		{"lifecycle_hook", itemID, NewLifecycleHookResource, []step{hook}, hook},
	} {
		t.Run(test.suffix, func(t *testing.T) {
			importSteps := append([]step{operatorStep()}, test.importReads...)
			initial := len(importSteps)
			server := contractServer(t, append(importSteps, operatorStep(), test.refreshRead), func(position int) string {
				if position < initial {
					return localToken
				}
				return renewedToken
			})
			client := clientForServer(t, server, localToken)
			r := test.constructor()
			prior := importItem(t, r, configureResource(t, r, client, test.suffix), test.id)
			var fingerprint types.String
			noErrors(t, prior.GetAttribute(t.Context(), path.Root("endpoint_fingerprint"), &fingerprint))
			if fingerprint.ValueString() != client.EndpointFingerprint() {
				t.Fatal("state did not store the API base fingerprint")
			}
			for _, secret := range []string{server.URL, localToken, renewedToken} {
				if strings.Contains(prior.Raw.String(), secret) {
					t.Fatal("state stored the raw endpoint or token")
				}
			}

			renewed := test.constructor()
			configureResource(t, renewed, clientForServer(t, server, renewedToken), test.suffix)
			refresh := resource.ReadResponse{State: prior}
			renewed.Read(t.Context(), resource.ReadRequest{State: prior}, &refresh)
			noErrors(t, refresh.Diagnostics)
			if !refresh.State.Raw.Equal(prior.Raw) {
				t.Fatal("renewing the token changed resource state")
			}

			legacy := prior
			noErrors(t, legacy.SetAttribute(t.Context(), path.Root("endpoint_fingerprint"), types.StringNull()))
			missing := resource.ReadResponse{State: legacy}
			renewed.Read(t.Context(), resource.ReadRequest{State: legacy}, &missing)
			cleanFailure(t, missing.Diagnostics, "state lacks an endpoint fingerprint")

			// The second Hub presents the same operator and item. Only its
			// API base differs, and the fixture expects no calls after import.
			otherClient := contractClient(t, importSteps...)
			other := test.constructor()
			blank := configureResource(t, other, otherClient, test.suffix)
			importItem(t, other, blank, test.id)
			const mismatch = "the configured Hub API base differs from the one recorded in state"
			read := resource.ReadResponse{State: prior}
			other.Read(t.Context(), resource.ReadRequest{State: prior}, &read)
			cleanFailure(t, read.Diagnostics, mismatch)
			plan := tfsdk.Plan{Schema: prior.Schema, Raw: prior.Raw}
			update := resource.UpdateResponse{State: prior}
			other.Update(t.Context(), resource.UpdateRequest{State: prior, Plan: plan}, &update)
			cleanFailure(t, update.Diagnostics, mismatch)
			delete := resource.DeleteResponse{State: prior}
			other.Delete(t.Context(), resource.DeleteRequest{State: prior}, &delete)
			cleanFailure(t, delete.Diagnostics, mismatch)
			if !read.State.Raw.Equal(prior.Raw) || !update.State.Raw.Equal(prior.Raw) || !delete.State.Raw.Equal(prior.Raw) {
				t.Fatal("API base mismatch changed resource state")
			}
		})
	}
}

func hookDoc(version int, enabled bool, extraAction string) string {
	return fmt.Sprintf(`{"id":%q,"name":"on-stop","scopeType":"hub","trigger":"stopped","action":{"type":"webhook","url":"https://example.org/","onError":"log","timeoutSeconds":5%s},"enabled":%t,"stateVersion":%d,"createdBy":%q}`,
		itemID, extraAction, enabled, version, marker)
}

func TestLifecycleHookCreateUpdateDelete(t *testing.T) {
	itemPath := hookPath + "/" + itemID
	client := contractClient(t,
		operatorStep(), get(hookPath+"?scopeType=hub", `{"items":[],"totalCount":0}`),
		step{http.MethodPost, hookPath, 201, hookDoc(1, false, ""), `{"name":"on-stop","trigger":"stopped","enabled":false,"action":{"type":"webhook","url":"https://example.org/","onError":"log","timeoutSeconds":5},"scopeType":"hub"}`},
		get(itemPath, hookDoc(1, false, "")),
		operatorStep(), get(itemPath, hookDoc(1, false, "")),
		operatorStep(), get(itemPath, hookDoc(1, false, "")),
		step{http.MethodPut, itemPath, 200, hookDoc(2, true, ""), `{"name":"on-stop","trigger":"stopped","enabled":true,"action":{"type":"webhook","url":"https://example.org/","onError":"log","timeoutSeconds":5},"stateVersion":1}`},
		get(itemPath, hookDoc(2, true, "")),
		operatorStep(), get(itemPath, hookDoc(2, true, "")),
		step{http.MethodDelete, itemPath, 204, "", ""},
	)
	r := NewLifecycleHookResource()
	blank := configureResource(t, r, client, "lifecycle_hook")
	config := hookModel{
		Name: types.StringValue("on-stop"), Trigger: types.StringValue("stopped"), Enabled: types.BoolValue(false),
		WebhookURL: types.StringValue("https://example.org/"), OnError: types.StringValue("log"), TimeoutSeconds: types.Int64Value(5),
	}
	created := resource.CreateResponse{State: blank}
	r.Create(t.Context(), resource.CreateRequest{Plan: planFor(t, blank, config)}, &created)
	noErrors(t, created.Diagnostics)
	imported := importItem(t, r, blank, itemID)
	if !created.State.Raw.Equal(imported.Raw) {
		t.Fatal("created and imported hooks differ")
	}
	config.Enabled = types.BoolValue(true)
	updated := resource.UpdateResponse{State: imported}
	r.Update(t.Context(), resource.UpdateRequest{State: imported, Plan: planFor(t, imported, config)}, &updated)
	noErrors(t, updated.Diagnostics)
	var result hookModel
	noErrors(t, updated.State.Get(t.Context(), &result))
	if result.Version.ValueInt64() != 2 || !result.Enabled.ValueBool() {
		t.Fatalf("unexpected updated hook: %#v", result)
	}
	deleted := resource.DeleteResponse{State: updated.State}
	r.Delete(t.Context(), resource.DeleteRequest{State: updated.State}, &deleted)
	noErrors(t, deleted.Diagnostics)
}

func TestLifecycleHookRefreshVerifiesAbsenceAndRejectsSecrets(t *testing.T) {
	itemPath := hookPath + "/" + itemID
	missing := step{http.MethodGet, itemPath, 404, `{"error":{"code":"not_found","message":"Lifecycle Hook not found"}}`, ""}
	for _, test := range []struct {
		name        string
		afterAuth   []step
		failureText string
	}{
		{"confirmed absence", []step{missing, get(hookPath+"?scopeType=hub", `{"items":[],"totalCount":0}`)}, ""},
		{"truncated list", []step{missing, get(hookPath+"?scopeType=hub", `{"items":[],"totalCount":51}`)}, "HTTP 404"},
		{"redacted action", []step{get(itemPath, hookDoc(2, false, `,"headers":{"Authorization":"`+marker+`"}`))}, "unsupported scope"},
		{"unknown fields", []step{get(itemPath, hookDoc(2, false, `,"newAuthField":"`+marker+`"`))}, "unsupported lifecycle hook document"},
	} {
		t.Run(test.name, func(t *testing.T) {
			steps := []step{operatorStep(), get(itemPath, hookDoc(1, false, "")), operatorStep()}
			client := contractClient(t, append(steps, test.afterAuth...)...)
			r := NewLifecycleHookResource()
			prior := importItem(t, r, configureResource(t, r, client, "lifecycle_hook"), itemID)
			resp := resource.ReadResponse{State: prior}
			r.Read(t.Context(), resource.ReadRequest{State: prior}, &resp)
			if test.failureText == "" {
				noErrors(t, resp.Diagnostics)
				if !resp.State.Raw.IsNull() {
					t.Fatal("confirmed absence did not remove state")
				}
				return
			}
			cleanFailure(t, resp.Diagnostics, test.failureText)
			if !resp.State.Raw.Equal(prior.Raw) {
				t.Fatal("failed read changed state")
			}
		})
	}
}
