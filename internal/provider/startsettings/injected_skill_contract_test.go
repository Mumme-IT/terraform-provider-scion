package startsettings_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const (
	injectionType         = "scion_injected_skill"
	injectionsType        = "scion_injected_skills"
	hubInjectionsType     = "scion_hub_injected_skills"
	userID                = "d0000000-0000-4000-8000-000000000001"
	otherUserID           = "d0000000-0000-4000-8000-000000000002"
	entryID               = "c0000000-0000-4000-8000-000000000001"
	siblingID             = "c0000000-0000-4000-8000-000000000002"
	injectionPrefix       = "/hub-prefix/api/v1"
	authPath              = injectionPrefix + "/auth/me"
	userInjectionsPath    = injectionPrefix + "/users/me/injected-skills"
	projectInjectionsPath = injectionPrefix + "/projects/" + projectID + "/injected-skills"
	hubInjectionsPath     = injectionPrefix + "/hub/settings/injected-skills"
	firstEntry            = `{"id":"` + entryID + `","skillUri":"skill://global/fixture-build","skillAs":"build","sortOrder":1}`
	siblingEntry          = `{"id":"` + siblingID + `","skillUri":"gh://fixture/repo/skill?token=fixture-secret","sortOrder":2}`
)

func TestInjectedSkillDataSourceMatchesExactScopedEntry(t *testing.T) {
	server, schema := fixture(t, injectionType, func(w http.ResponseWriter, r *http.Request) {
		checkRequest(t, r, projectInjectionsPath)
		fmt.Fprint(w, `{"entries":[`+siblingEntry+`,`+firstEntry+`]}`)
	})
	state := readState(t, schema, read(t, server, injectionType, map[string]string{
		"scope": "project", "project_id": projectID, "id": entryID,
	}))
	assertString(t, state["id"], entryID)
	assertString(t, state["skill_uri"], "skill://global/fixture-build")
	assertString(t, state["skill_as"], "build")
}

func TestInjectedSkillImportChecksSelfBeforeReadingList(t *testing.T) {
	server, _ := protocolFixture(t, func(w http.ResponseWriter, r *http.Request) {
		checkRequest(t, r, authPath)
		fmt.Fprint(w, profileJSON(otherUserID))
	})
	resp, err := server.ImportResourceState(t.Context(), &tfprotov6.ImportResourceStateRequest{
		TypeName: injectionType, ID: "user/" + userID + "/" + entryID,
	})
	if err != nil || len(resp.Diagnostics) == 0 || len(resp.ImportedResources) != 0 ||
		!strings.Contains(resp.Diagnostics[0].Detail, "differs from user_id") {
		t.Fatalf("expected import refusal; response = %+v, error = %v", resp, err)
	}
}

func TestInjectedSkillLifecycleOnlyWritesItsEntry(t *testing.T) {
	for _, scope := range []struct {
		name, parentKey, parentID, route string
	}{
		{"project", "project_id", projectID, projectInjectionsPath},
		{"user", "user_id", userID, userInjectionsPath},
	} {
		t.Run(scope.name, func(t *testing.T) {
			var present, posted, deleted atomic.Bool
			server, schemas := protocolFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer "+fixtureBearer {
					t.Error("unexpected query or missing fixture Authorization header")
				}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == authPath:
					fmt.Fprint(w, profileJSON(userID))
				case r.Method == http.MethodGet && r.URL.Path == scope.route:
					if present.Load() {
						fmt.Fprint(w, `{"entries":[`+firstEntry+`,`+siblingEntry+`]}`)
					} else {
						fmt.Fprint(w, `{"entries":[`+siblingEntry+`]}`)
					}
				case r.Method == http.MethodPost && r.URL.Path == scope.route && posted.CompareAndSwap(false, true):
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 2 ||
						body["skillUri"] != "skill://global/fixture-build" || body["skillAs"] != "build" {
						t.Errorf("unexpected create body: %v, %v", body, err)
					}
					present.Store(true)
					w.WriteHeader(http.StatusCreated)
					fmt.Fprint(w, firstEntry)
				case r.Method == http.MethodDelete && r.URL.Path == scope.route+"/"+entryID && deleted.CompareAndSwap(false, true):
					if !present.Swap(false) || r.ContentLength != 0 {
						t.Error("deleted absent entry or sent a delete body")
					}
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected operation: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			schema := schemas.ResourceSchemas[injectionType]
			empty := injectionValue(t, schema, nil)
			fields := map[string]any{
				"scope": scope.name, scope.parentKey: scope.parentID,
				"skill_uri": "skill://global/fixture-build", "skill_as": "build",
			}
			config := injectionValue(t, schema, fields)
			create := injectionPlan(t, server, empty, config, config)
			created := injectionApply(t, server, empty, config, create)
			assertString(t, attributes(t, unpackInjection(t, schema, created.NewState))["id"], entryID)

			imported, err := server.ImportResourceState(t.Context(), &tfprotov6.ImportResourceStateRequest{
				TypeName: injectionType, ID: scope.name + "/" + scope.parentID + "/" + entryID,
			})
			if err != nil || len(imported.Diagnostics) != 0 || len(imported.ImportedResources) != 1 {
				t.Fatalf("cannot import the created entry: %v, %+v", err, imported)
			}
			prior := imported.ImportedResources[0].State
			if !unpackInjection(t, schema, created.NewState).Equal(unpackInjection(t, schema, prior)) {
				t.Fatal("create and import produced different state")
			}
			refreshed, err := server.ReadResource(t.Context(), &tfprotov6.ReadResourceRequest{TypeName: injectionType, CurrentState: prior})
			if err != nil || len(refreshed.Diagnostics) != 0 || !unpackInjection(t, schema, refreshed.NewState).Equal(unpackInjection(t, schema, prior)) {
				t.Fatalf("refresh did not preserve the exact entry: %v, %+v", err, refreshed)
			}
			unchanged := injectionPlan(t, server, prior, config, refreshed.NewState)
			if len(unchanged.RequiresReplace) != 0 || !unpackInjection(t, schema, unchanged.PlannedState).Equal(unpackInjection(t, schema, prior)) {
				t.Fatal("unchanged resource produced a new plan")
			}

			fields["optional"] = true
			changedConfig := injectionValue(t, schema, fields)
			changed := attributes(t, unpackInjection(t, schema, prior))
			changed["optional"] = tftypes.NewValue(tftypes.Bool, true)
			replace := injectionPlan(t, server, prior, changedConfig, packInjection(t, schema, changed))
			if len(replace.RequiresReplace) != 1 || !replace.RequiresReplace[0].Equal(tftypes.NewAttributePath().WithAttributeName("optional")) {
				t.Fatalf("change did not require replacement: %v", replace.RequiresReplace)
			}

			destroy := injectionPlan(t, server, prior, empty, empty)
			destroyed := injectionApply(t, server, prior, empty, destroy)
			if !posted.Load() || !deleted.Load() || present.Load() || !unpackInjection(t, schema, destroyed.NewState).IsNull() {
				t.Fatal("destroy did not delete exactly the managed entry")
			}
			list, err := server.ReadDataSource(t.Context(), &tfprotov6.ReadDataSourceRequest{
				TypeName: injectionsType, Config: injectionValue(t, schemas.DataSourceSchemas[injectionsType], map[string]any{
					"scope": scope.name, scope.parentKey: scope.parentID,
				}),
			})
			if err != nil || len(list.Diagnostics) != 0 {
				t.Fatalf("list failed: %v, %+v", err, list)
			}
			var entries []tftypes.Value
			listState := attributes(t, unpackInjection(t, schemas.DataSourceSchemas[injectionsType], list.State))
			if err := listState["entries"].As(&entries); err != nil || len(entries) != 1 {
				t.Fatalf("sibling did not survive: %v", err)
			}
			sibling := attributes(t, entries[0])
			assertString(t, sibling["id"], siblingID)
			if !sibling["skill_uri"].IsNull() || !sibling["skill_uri_redacted"].Equal(tftypes.NewValue(tftypes.Bool, true)) {
				t.Fatal("external reference was not redacted")
			}
		})
	}
}

func TestInjectedSkillRefreshRequiresCompleteBoundScope(t *testing.T) {
	for _, test := range []struct {
		name, profile, body string
		status              int
		moveEndpoint        bool
		wantRemoval         bool
	}{
		{name: "confirmed absence", profile: profileJSON(userID), body: `{"entries":[]}`, status: http.StatusOK, wantRemoval: true},
		{name: "partial list", profile: profileJSON(userID), body: `{"entries":[],"partial":true}`, status: http.StatusOK},
		{name: "missing list", profile: profileJSON(userID), body: `{}`, status: http.StatusOK},
		{name: "missing project", profile: profileJSON(userID), status: http.StatusNotFound},
		{name: "no longer authorized", profile: profileJSON(userID), status: http.StatusForbidden},
		{name: "principal changed", profile: profileJSON(otherUserID)},
		{name: "endpoint changed", moveEndpoint: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var refreshing atomic.Bool
			server, schemas := protocolFixture(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case authPath:
					checkRequest(t, r, authPath)
					if refreshing.Load() {
						fmt.Fprint(w, test.profile)
						return
					}
					fmt.Fprint(w, profileJSON(userID))
				case projectInjectionsPath:
					checkRequest(t, r, projectInjectionsPath)
					if refreshing.Load() {
						if test.status == 0 {
							t.Error("queried a list without establishing its bound principal")
							w.WriteHeader(http.StatusInternalServerError)
							return
						}
						w.WriteHeader(test.status)
						fmt.Fprint(w, test.body)
						return
					}
					fmt.Fprint(w, `{"entries":[`+firstEntry+`]}`)
				default:
					t.Error("read outside the expected scope")
				}
			})
			imported, err := server.ImportResourceState(t.Context(), &tfprotov6.ImportResourceStateRequest{
				TypeName: injectionType, ID: "project/" + projectID + "/" + entryID,
			})
			if err != nil || len(imported.Diagnostics) != 0 || len(imported.ImportedResources) != 1 {
				t.Fatalf("cannot import fixture entry: %v, %+v", err, imported)
			}
			if test.moveEndpoint {
				server, _ = protocolFixture(t, func(w http.ResponseWriter, r *http.Request) {
					t.Error("contacted a different Hub")
					w.WriteHeader(http.StatusInternalServerError)
				})
			}
			refreshing.Store(true)
			prior := imported.ImportedResources[0].State
			resp, err := server.ReadResource(t.Context(), &tfprotov6.ReadResourceRequest{TypeName: injectionType, CurrentState: prior})
			if err != nil {
				t.Fatal(err)
			}
			schema := schemas.ResourceSchemas[injectionType]
			got := unpackInjection(t, schema, resp.NewState)
			if test.wantRemoval {
				if len(resp.Diagnostics) != 0 || !got.IsNull() {
					t.Fatal("confirmed absence did not clear state")
				}
			} else if len(resp.Diagnostics) == 0 || !got.Equal(unpackInjection(t, schema, prior)) {
				t.Fatal("unconfirmed absence did not preserve state and report an error")
			}
		})
	}
}

func TestInjectedSkillCreateDoesNotAdoptOrRetry(t *testing.T) {
	for _, status := range []int{http.StatusConflict, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var posts atomic.Int32
			server, schemas := protocolFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == authPath {
					checkRequest(t, r, authPath)
					fmt.Fprint(w, profileJSON(userID))
					return
				}
				if r.Method != http.MethodPost || r.URL.Path != projectInjectionsPath || posts.Add(1) != 1 {
					t.Error("ambiguous response caused unexpected adoption or retry")
				}
				w.WriteHeader(status)
				fmt.Fprint(w, `{"error":{"code":"conflict","message":"fixture-private-message","details":{"token":"`+fixtureBearer+`"}}}`)
			})
			schema := schemas.ResourceSchemas[injectionType]
			empty := injectionValue(t, schema, nil)
			config := injectionValue(t, schema, map[string]any{"scope": "project", "project_id": projectID, "skill_uri": "skill://build"})
			plan := injectionPlan(t, server, empty, config, config)
			resp, err := server.ApplyResourceChange(t.Context(), &tfprotov6.ApplyResourceChangeRequest{
				TypeName: injectionType, PriorState: empty, Config: config, PlannedState: plan.PlannedState,
			})
			if err != nil || len(resp.Diagnostics) != 1 || posts.Load() != 1 || !unpackInjection(t, schema, resp.NewState).IsNull() {
				t.Fatalf("failed create did not leave state empty: %v, %+v", err, resp)
			}
			detail := resp.Diagnostics[0].Detail
			if strings.Contains(detail, "fixture-private-message") || strings.Contains(detail, fixtureBearer) {
				t.Fatal("create diagnostic leaked private response content")
			}
		})
	}
}

func TestInjectedSkillDeleteUsesReadToResolveUncertainOutcome(t *testing.T) {
	for _, test := range []struct {
		name        string
		status      int
		removeEntry bool
	}{
		{"missing entry despite server error", http.StatusInternalServerError, true},
		{"entry still visible after not found", http.StatusNotFound, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var deletes atomic.Int32
			server, schemas := protocolFixture(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == authPath:
					fmt.Fprint(w, profileJSON(userID))
				case r.Method == http.MethodGet && r.URL.Path == projectInjectionsPath:
					if deletes.Load() != 0 && test.removeEntry {
						fmt.Fprint(w, `{"entries":[`+siblingEntry+`]}`)
					} else {
						fmt.Fprint(w, `{"entries":[`+firstEntry+`,`+siblingEntry+`]}`)
					}
				case r.Method == http.MethodDelete && r.URL.Path == projectInjectionsPath+"/"+entryID && deletes.Add(1) == 1:
					w.WriteHeader(test.status)
				default:
					t.Errorf("unexpected operation: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			imported, err := server.ImportResourceState(t.Context(), &tfprotov6.ImportResourceStateRequest{
				TypeName: injectionType, ID: "project/" + projectID + "/" + entryID,
			})
			if err != nil || len(imported.Diagnostics) != 0 || len(imported.ImportedResources) != 1 {
				t.Fatalf("cannot import fixture entry: %v, %+v", err, imported)
			}
			prior := imported.ImportedResources[0].State
			schema := schemas.ResourceSchemas[injectionType]
			empty := injectionValue(t, schema, nil)
			plan := injectionPlan(t, server, prior, empty, empty)
			resp, err := server.ApplyResourceChange(t.Context(), &tfprotov6.ApplyResourceChangeRequest{
				TypeName: injectionType, PriorState: prior, Config: empty, PlannedState: plan.PlannedState,
			})
			if err != nil || deletes.Load() != 1 {
				t.Fatalf("expected one delete attempt: %v, count %d", err, deletes.Load())
			}
			got := unpackInjection(t, schema, resp.NewState)
			if test.removeEntry {
				if len(resp.Diagnostics) != 0 || !got.IsNull() {
					t.Fatal("confirmed absence did not clear state")
				}
			} else if len(resp.Diagnostics) == 0 || !got.Equal(unpackInjection(t, schema, prior)) {
				t.Fatal("unconfirmed removal did not preserve state and report an error")
			}
		})
	}
}

func TestInjectedSkillValidationRefusesUnsupportedScopesAndReferences(t *testing.T) {
	server, schemas := protocolFixture(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("resource config validation contacted the Hub")
		w.WriteHeader(http.StatusBadRequest)
	})
	for _, test := range []struct {
		field string
		value any
	}{
		{"scope", "hub"},
		{"project_id", nil},
		{"user_id", userID},
		{"skill_uri", "gh://org/repo/skill?token=fixture-secret"},
		{"skill_uri", "skill://global/skill?token=fixture-secret"},
		{"skill_uri", "skill://fixture:fixture-secret@registry/global/skill"},
		{"skill_uri", entryID},
		{"skill_as", "../fixture-secret"},
		{"allow_progeny", true},
		{"sort_order", 0},
	} {
		fields := map[string]any{"scope": "project", "project_id": projectID, "skill_uri": "skill://global/fixture"}
		fields[test.field] = test.value
		resp, err := server.ValidateResourceConfig(t.Context(), &tfprotov6.ValidateResourceConfigRequest{
			TypeName: injectionType, Config: injectionValue(t, schemas.ResourceSchemas[injectionType], fields),
		})
		if err != nil || len(resp.Diagnostics) != 1 {
			t.Fatalf("expected config rejection for %s: %v, %+v", test.field, err, resp)
		}
		diag := resp.Diagnostics[0]
		if diag.Severity != tfprotov6.DiagnosticSeverityError || strings.Contains(diag.Detail, "fixture-secret") {
			t.Errorf("invalid or sensitive diagnostic for %s", test.field)
		}
	}
}

func TestHubInjectedSkillsKeepSystemSeparateAndRedactExternalReferences(t *testing.T) {
	server, schema := fixture(t, hubInjectionsType, func(w http.ResponseWriter, r *http.Request) {
		checkRequest(t, r, hubInjectionsPath)
		fmt.Fprint(w, `{"system":[{"uri":"scion-platform://fixture"}],`+
			`"user_defined":[{"uri":"skill://global/build"},{"uri":"gh://fixture/repo/build?token=fixture-secret","as":"https://external.invalid/fixture-secret"}]}`)
	})
	state := readState(t, schema, read(t, server, hubInjectionsType, map[string]string{}))
	var system, userDefined []tftypes.Value
	if err := state["system"].As(&system); err != nil || len(system) != 1 {
		t.Fatalf("expected one system entry, error = %v", err)
	}
	if err := state["user_defined"].As(&userDefined); err != nil || len(userDefined) != 2 {
		t.Fatalf("expected two user-defined entries, error = %v", err)
	}
	assertString(t, attributes(t, system[0])["skill_uri"], "scion-platform://fixture")
	assertString(t, attributes(t, userDefined[0])["skill_uri"], "skill://global/build")
	redacted := attributes(t, userDefined[1])
	if !redacted["skill_uri"].IsNull() || !redacted["skill_as"].IsNull() || !redacted["skill_uri_redacted"].Equal(tftypes.NewValue(tftypes.Bool, true)) {
		t.Fatal("Hub external reference or alias was not redacted")
	}
}

func injectionPlan(t *testing.T, server tfprotov6.ProviderServer, prior, config, proposed *tfprotov6.DynamicValue) *tfprotov6.PlanResourceChangeResponse {
	t.Helper()
	resp, err := server.PlanResourceChange(t.Context(), &tfprotov6.PlanResourceChangeRequest{
		TypeName: injectionType, PriorState: prior, ProposedNewState: proposed, Config: config,
	})
	if err != nil || len(resp.Diagnostics) != 0 {
		t.Fatalf("plan failed: %v, %+v", err, resp)
	}
	return resp
}

func injectionApply(t *testing.T, server tfprotov6.ProviderServer, prior, config *tfprotov6.DynamicValue, plan *tfprotov6.PlanResourceChangeResponse) *tfprotov6.ApplyResourceChangeResponse {
	t.Helper()
	resp, err := server.ApplyResourceChange(t.Context(), &tfprotov6.ApplyResourceChangeRequest{
		TypeName: injectionType, PriorState: prior, PlannedState: plan.PlannedState, PlannedPrivate: plan.PlannedPrivate, Config: config,
	})
	if err != nil || len(resp.Diagnostics) != 0 {
		if resp != nil && len(resp.Diagnostics) > 0 {
			t.Fatalf("apply failed: %v, %s: %s", err, resp.Diagnostics[0].Summary, resp.Diagnostics[0].Detail)
		}
		t.Fatalf("apply failed: %v", err)
	}
	return resp
}

func injectionValue(t *testing.T, schema *tfprotov6.Schema, fields map[string]any) *tfprotov6.DynamicValue {
	t.Helper()
	if fields == nil {
		return packInjection(t, schema, nil)
	}
	values := make(map[string]tftypes.Value)
	for name, typ := range schema.ValueType().(tftypes.Object).AttributeTypes {
		values[name] = tftypes.NewValue(typ, fields[name])
	}
	return packInjection(t, schema, values)
}

func packInjection(t *testing.T, schema *tfprotov6.Schema, fields map[string]tftypes.Value) *tfprotov6.DynamicValue {
	t.Helper()
	value := tftypes.NewValue(schema.ValueType(), nil)
	if fields != nil {
		value = tftypes.NewValue(schema.ValueType(), fields)
	}
	packed, err := tfprotov6.NewDynamicValue(schema.ValueType(), value)
	if err != nil {
		t.Fatal(err)
	}
	return &packed
}

func unpackInjection(t *testing.T, schema *tfprotov6.Schema, state *tfprotov6.DynamicValue) tftypes.Value {
	t.Helper()
	if state == nil {
		t.Fatal("missing state")
	}
	raw, err := state.Unmarshal(schema.ValueType())
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func profileJSON(id string) string {
	return `{"id":"` + id + `","principalKind":"user","credentialKind":"uat","credentialScope":"hub"}`
}
