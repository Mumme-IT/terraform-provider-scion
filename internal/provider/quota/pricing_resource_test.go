package quota

import (
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func TestPricingAliasImportRefreshAndCAS(t *testing.T) {
	const newer = "2026-04-04T10:00:00.000001Z"
	const newest = "2026-04-04T10:00:00.000002Z"
	const path = "/api/v1/admin/pricing/aliases/" + limitID
	const opaqueNote = "operator note outside Terraform"
	var lock sync.Mutex
	updated, target := revision, "gpt-5.4"
	user := bindingID
	mode := ""
	posts, attempts := 0, 0
	client := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		lock.Lock()
		defer lock.Unlock()
		if pricingIdentityFixture(t, w, r, user) {
			return
		}
		switch {
		case r.URL.Path == "/api/v1/experiments":
			writeJSON(w, http.StatusOK, map[string]any{"experiments": map[string]bool{pricingGate: mode != "gate"}})
		case r.URL.Path == "/api/v1/admin/pricing/aliases" && r.Method == http.MethodPost:
			posts++
			if mode == "lost-create" {
				writeJSON(w, http.StatusBadGateway, map[string]any{"error": map[string]string{"code": "internal", "message": opaqueNote}})
				return
			}
			if mode == "unexpected-create" {
				writePricingAliasFixture(w, http.StatusCreated, updated, "unexpected-model", opaqueNote)
				return
			}
			writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]string{"code": "conflict", "message": "already exists"}})
		case r.URL.Path != path:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		case r.Method == http.MethodGet && mode == "metadata":
			w.Header().Set("ETag", `"`+updated+`"`)
			writeJSON(w, http.StatusOK, map[string]string{
				"id": limitID, "alias": "test-alias", "model_key": target, "updated_at": updated, "new_field": opaqueNote,
			})
		case r.Method == http.MethodGet && mode != "":
			message := map[string]string{
				"gate": "route not found", "route": "route not found", "missing": "Pricing Alias not found",
			}[mode]
			writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]string{"code": "not_found", "message": message}})
		case r.Method == http.MethodGet:
			writePricingAliasFixture(w, http.StatusOK, updated, target, opaqueNote)
		case r.Method == http.MethodPut && updated == revision:
			attempts++
			checkIfMatch(t, r, revision)
			// A second operator wins after the provider's item GET.
			updated, target = newer, "external-model"
			writeJSON(w, http.StatusPreconditionFailed, map[string]any{"error": map[string]string{"code": "revision_conflict", "message": opaqueNote}})
		case r.Method == http.MethodPut:
			attempts++
			checkIfMatch(t, r, newer)
			expectBody(t, r, map[string]any{"alias": "test-alias", "model_key": "desired-model", "notes": opaqueNote})
			updated, target = newest, "desired-model"
			writePricingAliasFixture(w, http.StatusOK, updated, target, opaqueNote)
		case r.Method == http.MethodDelete:
			checkIfMatch(t, r, newest)
			mode = "missing"
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	res := NewPricingAliasResource().(pricingTestResource)
	state := pricingImport(t, client, res, limitID)
	var model aliasResourceModel
	if ds := state.Get(t.Context(), &model); ds.HasError() || model.ModelKey.ValueString() != "gpt-5.4" {
		t.Fatalf("unexpected import: %#v %v", model, ds)
	}
	if strings.Contains(state.Raw.String(), opaqueNote) || strings.Contains(state.Raw.String(), bindingID) {
		t.Fatal("import persisted operator metadata")
	}
	plan := tfsdk.Plan{Schema: state.Schema}
	if ds := plan.Set(t.Context(), aliasResourceModel{Alias: model.Alias, ModelKey: model.ModelKey}); ds.HasError() {
		t.Fatal(ds)
	}
	for _, trial := range []struct{ mode, detail string }{
		{"", "import it explicitly"},
		{"lost-create", "write outcome may be unknown"},
		{"unexpected-create", "item " + limitID + " was created"},
	} {
		lock.Lock()
		mode = trial.mode
		lock.Unlock()
		created := resource.CreateResponse{State: tfsdk.State{Schema: state.Schema, Raw: tftypes.NewValue(state.Raw.Type(), nil)}}
		res.Create(t.Context(), resource.CreateRequest{Plan: plan}, &created)
		if !created.Diagnostics.HasError() ||
			!strings.Contains(created.Diagnostics[0].Detail(), trial.detail) ||
			strings.Contains(created.Diagnostics[0].Detail(), opaqueNote) ||
			!created.State.Raw.IsNull() {
			t.Fatalf("create failure adopted an item or leaked metadata: %v", created.Diagnostics)
		}
	}
	lock.Lock()
	mode = ""
	lock.Unlock()
	desired := model
	desired.ModelKey = types.StringValue("desired-model")
	conflict := pricingUpdate(t, res, state, desired)
	if !conflict.Diagnostics.HasError() || !conflict.State.Raw.Equal(state.Raw) ||
		!strings.Contains(conflict.Diagnostics[0].Detail(), "revision_conflict") ||
		strings.Contains(conflict.Diagnostics[0].Detail(), opaqueNote) {
		t.Fatalf("CAS conflict did not retain state or sanitize diagnostics: %v", conflict.Diagnostics)
	}
	stale := pricingUpdate(t, res, state, desired)
	if !stale.Diagnostics.HasError() || !stale.State.Raw.Equal(state.Raw) ||
		!strings.Contains(stale.Diagnostics[0].Detail(), "changed since the last refresh") {
		t.Fatalf("preflight accepted an updated row as the old plan basis: %v", stale.Diagnostics)
	}
	refreshed := pricingRefresh(t, res, state)
	if ds := refreshed.State.Get(t.Context(), &model); ds.HasError() || refreshed.Diagnostics.HasError() ||
		model.UpdatedAt.ValueString() != newer || model.ModelKey.ValueString() != "external-model" {
		t.Fatalf("refresh did not observe concurrent update: %#v %v %v", model, ds, refreshed.Diagnostics)
	}
	desired = model
	desired.ModelKey = types.StringValue("desired-model")
	state = updateResource(t, res, refreshed.State, desired)

	lock.Lock()
	user = otherLimitID
	mode = "missing"
	lock.Unlock()
	mismatch := pricingRefresh(t, res, state)
	if !mismatch.Diagnostics.HasError() || !mismatch.State.Raw.Equal(state.Raw) {
		t.Fatalf("caller mismatch did not retain state: %v", mismatch.Diagnostics)
	}

	for _, trial := range []struct{ mode, detail string }{
		{"gate", "disabled"}, {"route", "route or target could not be verified"}, {"metadata", "pinned pricing item schema"},
	} {
		lock.Lock()
		user = bindingID
		mode = trial.mode
		lock.Unlock()
		read := pricingRefresh(t, res, state)
		if !read.Diagnostics.HasError() || !read.State.Raw.Equal(state.Raw) ||
			!strings.Contains(read.Diagnostics[0].Detail(), trial.detail) ||
			strings.Contains(read.Diagnostics[0].Detail(), opaqueNote) {
			t.Fatalf("unverified item read did not safely retain state: %v", read.Diagnostics)
		}
	}

	lock.Lock()
	mode = ""
	lock.Unlock()
	deleted := deleteResource(t, res, state)
	if deleted.Diagnostics.HasError() || !deleted.State.Raw.IsNull() {
		t.Fatalf("delete: %v", deleted.Diagnostics)
	}
	if absent := pricingRefresh(t, res, state); absent.Diagnostics.HasError() || !absent.State.Raw.IsNull() {
		t.Fatalf("proved item absence did not clear state: %v", absent.Diagnostics)
	}
	lock.Lock()
	defer lock.Unlock()
	if posts != 3 || attempts != 2 {
		t.Fatalf("POST attempts = %d, PUT attempts = %d; want 3 and 2, respectively", posts, attempts)
	}
}

func TestPricingOverrideCreateImportAndConditionalDelete(t *testing.T) {
	const newer = "2026-04-04T10:00:00.000001Z"
	const collection = "/api/v1/admin/pricing/overrides"
	const item = collection + "/" + limitID
	const at = "2026-04-04T10:00:00Z"
	const rate = "0.123456789012345678901234567890123456789"
	var lock sync.Mutex
	updated, input := revision, rate
	posts, deletes := 0, 0
	client := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		lock.Lock()
		defer lock.Unlock()
		if pricingIdentityFixture(t, w, r, bindingID) {
			return
		}
		switch {
		case r.URL.Path == collection && r.Method == http.MethodPost:
			posts++
			if r.Header.Get("If-Match") != "" {
				t.Error("create sent If-Match")
			}
			expectBody(t, r, map[string]any{
				"model_key": "test/model", "provider": "test", "service_tier": "default",
				"context_tier_threshold_tokens": float64(0), "priority": float64(100),
				"effective_from": "2026-04-04T11:00:00+01:00", "input_per_1m": rate + "0", "output_per_1m": "0",
				"cache_read_per_1m": "0",
			})
			writePricingOverrideFixture(w, http.StatusCreated, updated, input)
		case r.URL.Path == item && r.Method == http.MethodGet:
			writePricingOverrideFixture(w, http.StatusOK, updated, input)
		case r.URL.Path == item && r.Method == http.MethodDelete:
			deletes++
			if deletes == 1 {
				checkIfMatch(t, r, revision)
				updated, input = newer, "0."+strings.Repeat("0", 79)+"1"
				writeJSON(w, http.StatusPreconditionFailed, map[string]any{"error": map[string]string{"code": "revision_conflict"}})
			} else {
				checkIfMatch(t, r, newer)
				w.WriteHeader(http.StatusNoContent)
			}
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	res := NewPricingOverrideResource().(pricingTestResource)
	plan := overrideResourceModel{
		ModelKey: types.StringValue("test/model"), Provider: types.StringValue("test"), ServiceTier: types.StringValue("default"),
		Threshold: types.Int64Value(0), Priority: types.Int64Value(100), EffectiveFrom: types.StringValue("2026-04-04T11:00:00+01:00"),
		Input: types.StringValue(rate + "0"), Output: types.StringValue("0"), CacheRead: types.StringValue("0"),
	}
	state := createResource(t, client, res, plan)
	var model overrideResourceModel
	if ds := state.Get(t.Context(), &model); ds.HasError() || model.Input != plan.Input ||
		model.EffectiveFrom != plan.EffectiveFrom || !model.CacheWrite5m.IsNull() || model.CacheRead != types.StringValue("0") {
		t.Fatalf("create did not retain planned values, exact rates, and nulls: %#v %v", model, ds)
	}
	imported := pricingImport(t, client, res, limitID)
	if ds := imported.Get(t.Context(), &model); ds.HasError() || model.Input.ValueString() != rate || model.EffectiveFrom.ValueString() != at {
		t.Fatalf("unexpected import: %#v %v", model, ds)
	}
	conflict := deleteResource(t, res, imported)
	if !conflict.Diagnostics.HasError() || !conflict.State.Raw.Equal(imported.Raw) ||
		!strings.Contains(conflict.Diagnostics[0].Detail(), "revision_conflict") {
		t.Fatalf("failed to retain state on stale DELETE: %v", conflict.Diagnostics)
	}
	refreshed := pricingRefresh(t, res, imported)
	if ds := refreshed.State.Get(t.Context(), &model); ds.HasError() || refreshed.Diagnostics.HasError() ||
		model.UpdatedAt.ValueString() != newer || model.Input.ValueString() != "1e-80" {
		t.Fatalf("unexpected refresh: %#v %v %v", model, ds, refreshed.Diagnostics)
	}
	deleted := deleteResource(t, res, refreshed.State)
	if deleted.Diagnostics.HasError() || !deleted.State.Raw.IsNull() {
		t.Fatalf("delete: %v", deleted.Diagnostics)
	}
	lock.Lock()
	defer lock.Unlock()
	if posts != 1 || deletes != 2 {
		t.Fatalf("POST attempts = %d, DELETE attempts = %d; want 1 and 2", posts, deletes)
	}
}

func writePricingOverrideFixture(w http.ResponseWriter, status int, updated, input string) {
	w.Header().Set("ETag", `"`+updated+`"`)
	writeJSON(w, status, map[string]any{
		"id": limitID, "model_key": "test/model", "provider": "test", "service_tier": "default",
		"context_tier_threshold_tokens": 0, "priority": 100, "pricing_source": "operator_override",
		"effective_from": "2026-04-04T10:00:00Z", "input_per_1m": input, "output_per_1m": "0", "cache_read_per_1m": "0",
		"updated_at": updated, "created_at": revision, "created_by": bindingID,
	})
}

type pricingTestResource interface {
	resource.ResourceWithConfigure
	resource.ResourceWithImportState
}

func pricingIdentityFixture(t *testing.T, w http.ResponseWriter, r *http.Request, user string) bool {
	t.Helper()
	switch r.URL.Path {
	case "/healthz":
		if r.Header.Get("Authorization") != "" {
			t.Error("public liveness request included Authorization")
		}
		writeJSON(w, http.StatusOK, map[string]string{"hub_id": "hub-o02-fixture"})
	case "/api/v1/auth/me":
		writeJSON(w, http.StatusOK, map[string]string{
			"id": user, "principalKind": "user", "credentialKind": "uat", "credentialScope": "hub",
		})
	default:
		return false
	}
	return true
}

func writePricingAliasFixture(w http.ResponseWriter, status int, updated, target, note string) {
	w.Header().Set("ETag", `"`+updated+`"`)
	writeJSON(w, status, map[string]string{
		"id": limitID, "alias": "test-alias", "model_key": target, "updated_at": updated, "notes": note,
		"created_at": revision, "created_by": bindingID,
	})
}

func checkIfMatch(t *testing.T, r *http.Request, at string) {
	t.Helper()
	if got := r.Header.Get("If-Match"); got != `"`+at+`"` {
		t.Errorf("%s If-Match = %q, want %q", r.Method, got, `"`+at+`"`)
	}
}

func pricingImport(t *testing.T, client any, res pricingTestResource, id string) tfsdk.State {
	t.Helper()
	ctx := t.Context()
	var schema resource.SchemaResponse
	res.Schema(ctx, resource.SchemaRequest{}, &schema)
	if ds := schema.Schema.Validate(); ds.HasError() {
		t.Fatal(ds)
	}
	var config resource.ConfigureResponse
	res.Configure(ctx, resource.ConfigureRequest{ProviderData: client}, &config)
	if config.Diagnostics.HasError() {
		t.Fatal(config.Diagnostics)
	}
	resp := resource.ImportStateResponse{State: tfsdk.State{Schema: schema.Schema}}
	res.ImportState(ctx, resource.ImportStateRequest{ID: id}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	return resp.State
}

func pricingRefresh(t *testing.T, res resource.Resource, state tfsdk.State) resource.ReadResponse {
	t.Helper()
	resp := resource.ReadResponse{State: state}
	res.Read(t.Context(), resource.ReadRequest{State: state}, &resp)
	return resp
}

func pricingUpdate(t *testing.T, res resource.Resource, state tfsdk.State, model any) resource.UpdateResponse {
	t.Helper()
	plan := tfsdk.Plan{Schema: state.Schema}
	if ds := plan.Set(t.Context(), model); ds.HasError() {
		t.Fatal(ds)
	}
	resp := resource.UpdateResponse{State: state}
	res.Update(t.Context(), resource.UpdateRequest{State: state, Plan: plan}, &resp)
	return resp
}
