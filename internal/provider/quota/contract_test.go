package quota

import (
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const (
	fixtureToken = "scion-o02-fixture"
	limitID      = "4f348b73-74df-4273-9c91-41da441d5407"
	otherLimitID = "9c61663b-919e-4d86-bc40-bee605a7dbad"
	bindingID    = "333f11b7-8342-4380-8ca0-927d8fdb77bd"
	revision     = "2026-04-04T10:00:00Z"
	quotaUserID  = "be383cf3-ce25-4b08-9b82-d7c501924083"
)

func TestLimitAndEntitlementDeleteKeepOtherLimit(t *testing.T) {
	// Routes, wire fields and empty-list semantics follow Scion 8333e761.
	bindingExists := false
	limitExists := false
	limitDefault := int64(10)
	limitRevision := revision
	var lock sync.Mutex
	limit := func() map[string]any {
		return map[string]any{"id": limitID, "name": "owned", "resourceType": "agent", "defaultValue": limitDefault,
			"system": false, "unit": "", "description": "", "updatedAt": limitRevision}
	}
	binding := map[string]any{"id": bindingID, "limitDefinitionId": limitID, "subjectType": "system_default",
		"subjectId": "", "scopeType": "system", "scopeId": "", "value": 4, "updatedAt": revision}
	client := quotaFixture(t, func(w http.ResponseWriter, r *http.Request) {
		lock.Lock()
		defer lock.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/admin/limits":
			expectBody(t, r, map[string]any{"name": "owned", "resourceType": "agent", "defaultValue": float64(10),
				"unit": "", "description": ""})
			limitExists = true
			writeJSON(w, http.StatusCreated, limit())
		case "GET /api/v1/admin/limits/" + limitID:
			if !limitExists {
				quotaNotFound(w, "Limit Definition")
				return
			}
			writeJSON(w, http.StatusOK, limit())
		case "GET /api/v1/admin/limits":
			writeJSON(w, http.StatusOK, map[string]any{"items": []any{map[string]any{"id": otherLimitID}}, "totalCount": 1})
		case "GET /api/v1/admin/limits/" + otherLimitID:
			writeJSON(w, http.StatusOK, map[string]any{"id": otherLimitID, "name": "neighbor", "resourceType": "agent",
				"defaultValue": 30, "system": false, "unit": "", "description": "", "updatedAt": revision})
		case "PUT /api/v1/admin/limits/" + limitID:
			expectBody(t, r, map[string]any{"name": "owned", "resourceType": "agent", "defaultValue": float64(8),
				"unit": "", "description": ""})
			limitDefault = 8
			limitRevision = "2026-04-04T10:01:00Z"
			writeJSON(w, http.StatusOK, limit())
		case "POST /api/v1/admin/limits/" + limitID + "/entitlements":
			expectBody(t, r, map[string]any{"subjectType": "system_default", "subjectId": "",
				"scopeType": "system", "scopeId": "", "value": float64(4)})
			bindingExists = true
			writeJSON(w, http.StatusCreated, binding)
		case "GET /api/v1/admin/entitlements/" + bindingID:
			if !bindingExists {
				quotaNotFound(w, "Entitlement Binding")
				return
			}
			writeJSON(w, http.StatusOK, binding)
		case "PUT /api/v1/admin/entitlements/" + bindingID:
			if r.Header.Get("If-Match") != `"`+revision+`"` {
				t.Error("entitlement update did not use the prior revision")
			}
			expectBody(t, r, map[string]any{"subjectType": "system_default", "subjectId": "",
				"scopeType": "system", "scopeId": "", "value": float64(6)})
			binding["value"] = 6
			binding["updatedAt"] = "2026-04-04T10:02:00Z"
			writeJSON(w, http.StatusOK, binding)
		case "GET /api/v1/admin/limits/" + limitID + "/entitlements":
			items := []any{}
			if bindingExists {
				items = append(items, binding)
			}
			writeJSON(w, http.StatusOK, map[string]any{"items": items, "totalCount": len(items)})
		case "DELETE /api/v1/admin/entitlements/" + bindingID:
			if r.Header.Get("If-Match") != "" {
				t.Error("entitlement DELETE must not send If-Match")
			}
			bindingExists = false
			w.WriteHeader(http.StatusNoContent)
		case "DELETE /api/v1/admin/limits/" + limitID:
			if bindingExists {
				t.Error("limit deletion must not delete its entitlement")
			}
			limitExists = false
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	t.Cleanup(func() {
		lock.Lock()
		defer lock.Unlock()
		if limitExists || bindingExists {
			t.Error("owned limit or entitlement remains in fixture")
		}
	})

	limitResource := NewLimitResource().(resource.ResourceWithConfigure)
	bindingResource := NewEntitlementResource().(resource.ResourceWithConfigure)
	limitState := createResource(t, client, limitResource, limitResourceModel{limitModel: limitModel{
		Name: types.StringValue("owned"), ResourceType: types.StringValue("agent"),
		Unit: types.StringValue(""), Description: types.StringValue(""), DefaultValue: types.Int64Value(10),
	}})
	bindingState := createResource(t, client, bindingResource, entitlementResourceModel{entitlementModel: entitlementModel{
		LimitID: types.StringValue(limitID), SubjectType: types.StringValue("system_default"),
		SubjectID: types.StringValue(""), ScopeType: types.StringValue("system"), ScopeID: types.StringValue(""),
		Value: types.Int64Value(4),
	}})
	limitState = updateResource(t, limitResource, limitState, limitResourceModel{limitModel: limitModel{
		Name: types.StringValue("owned"), ResourceType: types.StringValue("agent"),
		Unit: types.StringValue(""), Description: types.StringValue(""), DefaultValue: types.Int64Value(8),
	}})
	bindingState = updateResource(t, bindingResource, bindingState, entitlementResourceModel{entitlementModel: entitlementModel{
		LimitID: types.StringValue(limitID), SubjectType: types.StringValue("system_default"),
		SubjectID: types.StringValue(""), ScopeType: types.StringValue("system"), ScopeID: types.StringValue(""),
		Value: types.Int64Value(6),
	}})
	refused := deleteResource(t, limitResource, limitState)
	if !refused.Diagnostics.HasError() {
		t.Fatal("limit destroy succeeded with a dependent entitlement")
	}
	if result := deleteResource(t, bindingResource, bindingState); result.Diagnostics.HasError() {
		t.Fatal(result.Diagnostics)
	}
	if result := deleteResource(t, limitResource, limitState); result.Diagnostics.HasError() {
		t.Fatal(result.Diagnostics)
	}

	var result limitModel
	dsState, diagnostics := readDataSource(t, client, NewLimitDataSource(), limitModel{ID: types.StringValue(otherLimitID)})
	if diagnostics.HasError() {
		t.Fatal(diagnostics)
	}
	if ds := dsState.Get(t.Context(), &result); ds.HasError() || result.Name.ValueString() != "neighbor" ||
		result.DefaultValue.ValueInt64() != 30 || result.UpdatedAt.ValueString() != revision {
		t.Fatalf("neighbor was not preserved: %+v; %v", result, ds)
	}
}

func TestQuotaImportAndWritesFailClosedOnAmbiguousIdentity(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusNotFound, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			// Import starts with the correct parent. Subsequent reads either
			// return the same UUID under a different parent or fail outright.
			var lock sync.Mutex
			requests := 0
			client := quotaFixture(t, func(w http.ResponseWriter, r *http.Request) {
				lock.Lock()
				defer lock.Unlock()
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/entitlements/"+bindingID {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				requests++
				parent := limitID
				if requests > 1 {
					if status != http.StatusOK {
						writeJSON(w, status, map[string]string{"code": "not_found", "message": "Entitlement Binding not found"})
						return
					}
					parent = otherLimitID
				}
				writeJSON(w, http.StatusOK, map[string]any{"id": bindingID, "limitDefinitionId": parent,
					"subjectType": "system_default", "subjectId": "", "scopeType": "system", "scopeId": "",
					"value": 4, "updatedAt": revision})
			})
			r := NewEntitlementResource().(resource.ResourceWithConfigure)
			ctx := t.Context()
			var schema resource.SchemaResponse
			r.Schema(ctx, resource.SchemaRequest{}, &schema)
			var configure resource.ConfigureResponse
			r.Configure(ctx, resource.ConfigureRequest{ProviderData: client}, &configure)
			imported := resource.ImportStateResponse{State: tfsdk.State{Schema: schema.Schema}}
			r.(resource.ResourceWithImportState).ImportState(ctx, resource.ImportStateRequest{ID: limitID + "/" + bindingID}, &imported)
			if imported.Diagnostics.HasError() {
				t.Fatal(imported.Diagnostics)
			}
			var model entitlementResourceModel
			if ds := imported.State.Get(ctx, &model); ds.HasError() ||
				model.ID.ValueString() != bindingID || model.LimitID.ValueString() != limitID {
				t.Fatalf("import did not bind both UUIDs: %+v; %v", model, ds)
			}
			read := resource.ReadResponse{State: imported.State}
			r.Read(ctx, resource.ReadRequest{State: imported.State}, &read)
			if !read.Diagnostics.HasError() || !read.State.Raw.Equal(imported.State.Raw) {
				t.Fatalf("ambiguous read changed state: %v", read.Diagnostics)
			}
			if result := deleteResource(t, r, imported.State); !result.Diagnostics.HasError() || !result.State.Raw.Equal(imported.State.Raw) {
				t.Fatalf("ambiguous identity permitted delete or changed state: %v", result.Diagnostics)
			}
			model.Value = types.Int64Value(9)
			plan := tfsdk.Plan{Schema: schema.Schema}
			if ds := plan.Set(ctx, model); ds.HasError() {
				t.Fatal(ds)
			}
			update := resource.UpdateResponse{State: imported.State}
			r.Update(ctx, resource.UpdateRequest{State: imported.State, Plan: plan}, &update)
			if !update.Diagnostics.HasError() || !update.State.Raw.Equal(imported.State.Raw) {
				t.Fatalf("ambiguous identity permitted update or changed state: %v", update.Diagnostics)
			}
		})
	}
}

func quotaFixture(t *testing.T, handler http.HandlerFunc) *hub.Client {
	return fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if !serveQuotaIdentity(w, r, quotaUserID) {
			handler(w, r)
		}
	})
}

func serveQuotaIdentity(w http.ResponseWriter, r *http.Request, user string) bool {
	switch r.Method + " " + r.URL.Path {
	case "GET /healthz":
		writeJSON(w, http.StatusOK, map[string]string{"hub_id": "quota-contract-hub"})
	case "GET /api/v1/auth/me":
		writeJSON(w, http.StatusOK, map[string]string{
			"id": user, "principalKind": "user", "credentialKind": "uat", "credentialScope": "hub",
		})
	default:
		return false
	}
	return true
}

func quotaNotFound(w http.ResponseWriter, item string) {
	writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]string{
		"code": "not_found", "message": item + " not found",
	}})
}

func fixture(t *testing.T, handler http.HandlerFunc) *hub.Client {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" && r.Header.Get("Authorization") != "Bearer "+fixtureToken {
			t.Error("missing Bearer credential")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL, fixtureToken, roots)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func expectBody(t *testing.T, r *http.Request, want map[string]any) {
	t.Helper()
	var got map[string]any
	if err := json.NewDecoder(r.Body).Decode(&got); err != nil || len(got) != len(want) {
		t.Errorf("request body: %v, want %v; error: %v", got, want, err)
		return
	}
	for k, v := range want {
		if !reflect.DeepEqual(got[k], v) {
			t.Errorf("%s: got %v, want %v", k, got[k], v)
		}
	}
}

func createResource(t *testing.T, client *hub.Client, r resource.ResourceWithConfigure, model any) tfsdk.State {
	t.Helper()
	ctx := t.Context()
	var schema resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &schema)
	var config resource.ConfigureResponse
	r.Configure(ctx, resource.ConfigureRequest{ProviderData: client}, &config)
	if config.Diagnostics.HasError() {
		t.Fatal(config.Diagnostics)
	}
	plan := tfsdk.Plan{Schema: schema.Schema}
	if ds := plan.Set(ctx, model); ds.HasError() {
		t.Fatal(ds)
	}
	typ := schema.Schema.Type().TerraformType(ctx)
	plan = modifyResourcePlan(t, r, tfsdk.State{Schema: schema.Schema, Raw: tftypes.NewValue(typ, nil)}, plan)
	resp := resource.CreateResponse{State: tfsdk.State{Schema: schema.Schema}}
	r.Create(ctx, resource.CreateRequest{Plan: plan}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	return resp.State
}

func deleteResource(t *testing.T, r resource.Resource, state tfsdk.State) resource.DeleteResponse {
	t.Helper()
	resp := resource.DeleteResponse{State: state}
	r.Delete(t.Context(), resource.DeleteRequest{State: state}, &resp)
	return resp
}

func updateResource(t *testing.T, r resource.Resource, state tfsdk.State, model any) tfsdk.State {
	t.Helper()
	plan := tfsdk.Plan{Schema: state.Schema}
	if ds := plan.Set(t.Context(), model); ds.HasError() {
		t.Fatal(ds)
	}
	plan = modifyResourcePlan(t, r, state, plan)
	resp := resource.UpdateResponse{State: state}
	r.Update(t.Context(), resource.UpdateRequest{State: state, Plan: plan}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	return resp.State
}

func modifyResourcePlan(t *testing.T, r resource.Resource, state tfsdk.State, plan tfsdk.Plan) tfsdk.Plan {
	t.Helper()
	if modifier, ok := r.(resource.ResourceWithModifyPlan); ok {
		modified := resource.ModifyPlanResponse{Plan: plan}
		modifier.ModifyPlan(t.Context(), resource.ModifyPlanRequest{State: state, Plan: plan}, &modified)
		if modified.Diagnostics.HasError() {
			t.Fatal(modified.Diagnostics)
		}
		return modified.Plan
	}
	return plan
}

func readDataSource(t *testing.T, client *hub.Client, source datasource.DataSource, model any) (tfsdk.State, diag.Diagnostics) {
	t.Helper()
	ctx := t.Context()
	var schema datasource.SchemaResponse
	source.Schema(ctx, datasource.SchemaRequest{}, &schema)
	var configure datasource.ConfigureResponse
	source.(datasource.DataSourceWithConfigure).Configure(ctx, datasource.ConfigureRequest{ProviderData: client}, &configure)
	if configure.Diagnostics.HasError() {
		t.Fatal(configure.Diagnostics)
	}
	state := tfsdk.State{Schema: schema.Schema}
	if ds := state.Set(ctx, model); ds.HasError() {
		t.Fatal(ds)
	}
	resp := datasource.ReadResponse{State: state}
	source.Read(ctx, datasource.ReadRequest{Config: tfsdk.Config{Schema: schema.Schema, Raw: state.Raw}}, &resp)
	return resp.State, resp.Diagnostics
}
