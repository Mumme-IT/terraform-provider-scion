package rbac

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	bindingsPath = "/api/v1/admin/role-bindings"
	bindingA     = "10000000-0000-4000-8000-000000000001"
	bindingB     = "10000000-0000-4000-8000-000000000002"
	bindingNext  = "10000000-0000-4000-8000-000000000003"
	bindingAdmin = "10000000-0000-4000-8000-000000000004"
	bindingRoleA = "20000000-0000-4000-8000-000000000001"
	bindingRoleB = "20000000-0000-4000-8000-000000000002"
	adminRole    = "20000000-0000-4000-8000-000000000003"
	bindingUser  = "30000000-0000-4000-8000-000000000001"
	projectA     = "40000000-0000-4000-8000-000000000001"
	projectB     = "40000000-0000-4000-8000-000000000002"
	expires2099  = "2099-01-01T00:00:00Z"
)

type bindingFixture struct {
	ProjectBefore          []json.RawMessage
	ProjectReplaceRequest  json.RawMessage
	ProjectReplaceResponse json.RawMessage
	IncompletePage         json.RawMessage
	SystemBefore           json.RawMessage
	ReplaceDenied          struct {
		Status int
		Body   json.RawMessage
	}
}

func readBindingFixture(t *testing.T) bindingFixture {
	t.Helper()
	raw, err := os.ReadFile("testdata/role_bindings.json")
	if err != nil {
		t.Fatal(err)
	}
	var f bindingFixture
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f bindingFixture) row(t *testing.T, index int) string {
	t.Helper()
	var page catalogResponse[json.RawMessage]
	if err := json.Unmarshal(f.ProjectBefore[index], &page); err != nil {
		t.Fatal(err)
	}
	return string(page.Items[0])
}

func bindingListURL(limit, offset int) string {
	return fmt.Sprintf("%s?limit=%d&offset=%d&sort_by=created&sort_order=asc", bindingsPath, limit, offset)
}

func bindingList(rows ...string) exchange {
	return get(bindingListURL(100, 0), fmt.Sprintf(`{"items":[%s],"totalCount":%d}`, strings.Join(rows, ","), len(rows)))
}

func projectVisible(id string) exchange {
	return get("/api/v1/projects?isTemplate=false&limit=100",
		fmt.Sprintf(`{"projects":[{"id":%q,"_capabilities":{"actions":["read"]}}],"totalCount":1}`, id))
}

func bindingPrincipal() exchange {
	return get("/api/v1/users/"+bindingUser,
		fmt.Sprintf(`{"id":%q,"_capabilities":{"actions":["read"]}}`, bindingUser))
}

func bindingRole(id, name, scope string, builtin bool) exchange {
	return get(rolesPath+"/"+id, roleJSON(id, scope, name, "", `["project.read"]`, builtin))
}

func projectBindingLookups(f bindingFixture, t *testing.T) []exchange {
	return []exchange{caller(), projectVisible(projectA), bindingList(f.row(t, 0), f.row(t, 1)),
		bindingRole(bindingRoleA, "review", projectScope, false), bindingPrincipal()}
}

func configuredBinding(t *testing.T, client *hub.Client) (*roleBindingResource, tfsdk.State) {
	t.Helper()
	r := NewRoleBindingResource().(*roleBindingResource)
	var metadata resource.MetadataResponse
	r.Metadata(t.Context(), resource.MetadataRequest{ProviderTypeName: "scion"}, &metadata)
	if metadata.TypeName != "scion_role_binding" {
		t.Fatalf("resource name: %s", metadata.TypeName)
	}
	var config resource.ConfigureResponse
	r.Configure(t.Context(), resource.ConfigureRequest{ProviderData: client}, &config)
	requireOK(t, config.Diagnostics)
	var schema resource.SchemaResponse
	r.Schema(t.Context(), resource.SchemaRequest{}, &schema)
	requireOK(t, schema.Diagnostics)
	blank := tfsdk.State{Schema: schema.Schema}
	blank.RemoveResource(t.Context())
	return r, blank
}

func importBinding(t *testing.T, r *roleBindingResource, blank tfsdk.State, id string) resource.ImportStateResponse {
	t.Helper()
	response := resource.ImportStateResponse{State: blank}
	r.ImportState(t.Context(), resource.ImportStateRequest{ID: id}, &response)
	return response
}

func plannedBinding(t *testing.T, prior tfsdk.State, model bindingState) tfsdk.Plan {
	t.Helper()
	plan := tfsdk.Plan{Schema: prior.Schema}
	model.ID = types.StringUnknown()
	requireOK(t, plan.Set(t.Context(), model))
	return plan
}

func TestProjectBindingLifecyclePinnedTLS(t *testing.T) {
	f := readBindingFixture(t)
	a, b := f.row(t, 0), f.row(t, 1)
	next := string(f.ProjectReplaceResponse)
	body := fmt.Sprintf(`{"principalType":"user","principalId":%q,"scopeType":"project","scopeId":%q,"roleDefinitionId":%q,"expiresAt":%q}`,
		bindingUser, projectA, bindingRoleA, expires2099)
	script := []exchange{
		caller(), projectVisible(projectA), bindingRole(bindingRoleA, "review", projectScope, false), bindingPrincipal(), bindingList(b),
		{http.MethodPost, bindingsPath, body, http.StatusCreated, a}, bindingList(a, b),
	}
	script = append(script, projectBindingLookups(f, t)...)
	script = append(script, projectBindingLookups(f, t)...)
	script = append(script, projectBindingLookups(f, t)...)
	script = append(script,
		bindingRole(bindingRoleB, "edit", projectScope, false),
		exchange{http.MethodPost, bindingsPath + "/replace", string(f.ProjectReplaceRequest), http.StatusOK, next},
		bindingList(b, next), bindingList(b, next),
		caller(), projectVisible(projectA), bindingList(b, next), bindingRole(bindingRoleB, "edit", projectScope, false), bindingPrincipal(),
		exchange{http.MethodDelete, bindingsPath + "/" + bindingNext, "", http.StatusNoContent, ""},
		bindingList(b), bindingList(b))
	r, blank := configuredBinding(t, scriptedHub(t, script...))
	ctx := t.Context()
	model := bindingState{
		RoleID: types.StringValue(bindingRoleA), PrincipalType: types.StringValue("user"), PrincipalID: types.StringValue(bindingUser),
		Scope: types.StringValue(projectScope), ScopeID: types.StringValue(projectA),
		NotBefore: types.StringUnknown(), ExpiresAt: types.StringValue(expires2099),
	}
	created := resource.CreateResponse{State: blank}
	r.Create(ctx, resource.CreateRequest{Plan: plannedBinding(t, blank, model)}, &created)
	requireOK(t, created.Diagnostics)
	refreshed := resource.ReadResponse{State: created.State}
	r.Read(ctx, resource.ReadRequest{State: created.State}, &refreshed)
	requireOK(t, refreshed.Diagnostics)
	if !refreshed.State.Raw.Equal(created.State.Raw) {
		t.Fatal("an unchanged binding changed state on refresh")
	}
	imported := importBinding(t, r, blank, "project/"+projectA+"/"+bindingA)
	requireOK(t, imported.Diagnostics)
	if !imported.State.Raw.Equal(created.State.Raw) {
		t.Fatal("import returned different state")
	}
	requireOK(t, imported.State.Get(ctx, &model))
	model.RoleID = types.StringValue(bindingRoleB)
	updated := resource.UpdateResponse{State: imported.State}
	r.Update(ctx, resource.UpdateRequest{State: imported.State, Plan: plannedBinding(t, imported.State, model)}, &updated)
	requireOK(t, updated.Diagnostics)
	requireOK(t, updated.State.Get(ctx, &model))
	if model.ID.ValueString() != bindingNext || model.ExpiresAt.ValueString() != expires2099 || model.ScopeID.ValueString() != projectA {
		t.Fatalf("wrong state after role change: %+v", model)
	}
	deleted := resource.DeleteResponse{State: updated.State}
	r.Delete(ctx, resource.DeleteRequest{State: updated.State}, &deleted)
	requireOK(t, deleted.Diagnostics)
}

func TestSystemBindingUsesInteractiveSession(t *testing.T) {
	system := `{"id":"` + bindingA + `","roleDefinitionId":"` + bindingRoleA + `","principalType":"user","principalId":"` +
		bindingUser + `","scopeType":"system","scopeId":"","notBefore":null,"expiresAt":null}`
	session := who(fixtureUser, "interactive", "hub")
	create := `{"roleDefinitionId":"` + bindingRoleA + `","principalType":"user","principalId":"` +
		bindingUser + `","scopeType":"system","scopeId":""}`
	replace := `{"existingBindingId":"` + bindingA + `","newRoleDefinitionId":"` + bindingRoleB +
		`","principalType":"user","principalId":"` + bindingUser + `","scopeType":"system","scopeId":"","expiresAt":"` + expires2099 + `"}`
	next := strings.NewReplacer(bindingRoleA, bindingRoleB, bindingA, bindingNext, `"expiresAt":null`, `"expiresAt":"`+expires2099+`"`).Replace(system)
	t.Run("explicit system grant", func(t *testing.T) {
		r, blank := configuredBinding(t, scriptedHub(t,
			session, bindingRole(bindingRoleA, "hub-admin", systemScope, true), bindingPrincipal(), bindingList(),
			exchange{http.MethodPost, bindingsPath, create, http.StatusCreated, system}, bindingList(system),
			session, bindingList(system), bindingRole(bindingRoleA, "hub-admin", systemScope, true), bindingPrincipal(),
			session, bindingList(system), bindingRole(bindingRoleA, "hub-admin", systemScope, true), bindingPrincipal(),
			bindingRole(bindingRoleB, "audit", systemScope, false),
			exchange{http.MethodPost, bindingsPath + "/replace", replace, http.StatusOK, next}, bindingList(next), bindingList(next),
			caller(), bindingList(next), bindingRole(bindingRoleB, "audit", systemScope, false), bindingPrincipal(),
			exchange{http.MethodDelete, bindingsPath + "/" + bindingNext, "", http.StatusNoContent, ""}, bindingList(), bindingList(),
		))
		model := bindingState{
			RoleID: types.StringValue(bindingRoleA), PrincipalType: types.StringValue("user"),
			PrincipalID: types.StringValue(bindingUser), Scope: types.StringValue(systemScope),
		}
		created := resource.CreateResponse{State: blank}
		r.Create(t.Context(), resource.CreateRequest{Plan: plannedBinding(t, blank, model)}, &created)
		requireOK(t, created.Diagnostics)
		imported := importBinding(t, r, blank, "system/"+bindingA)
		requireOK(t, imported.Diagnostics)
		if !imported.State.Raw.Equal(created.State.Raw) {
			t.Fatal("system import returned different state")
		}
		requireOK(t, imported.State.Get(t.Context(), &model))
		model.RoleID, model.ExpiresAt = types.StringValue(bindingRoleB), types.StringValue(expires2099)
		updated := resource.UpdateResponse{State: imported.State}
		r.Update(t.Context(), resource.UpdateRequest{State: imported.State, Plan: plannedBinding(t, imported.State, model)}, &updated)
		requireOK(t, updated.Diagnostics)
		requireOK(t, updated.State.Get(t.Context(), &model))
		if model.ID.ValueString() != bindingNext || !model.ScopeID.IsNull() || model.ExpiresAt.ValueString() != expires2099 {
			t.Fatalf("wrong state after system role change: %+v", model)
		}
		deleted := resource.DeleteResponse{State: updated.State}
		r.Delete(t.Context(), resource.DeleteRequest{State: updated.State}, &deleted)
		requireOK(t, deleted.Diagnostics)
	})
	t.Run("UAT mutation refused", func(t *testing.T) {
		r, blank := configuredBinding(t, scriptedHub(t, caller()))
		model := bindingState{
			RoleID: types.StringValue(bindingRoleA), PrincipalType: types.StringValue("user"),
			PrincipalID: types.StringValue(bindingUser), Scope: types.StringValue(systemScope),
		}
		result := resource.CreateResponse{State: blank}
		r.Create(t.Context(), resource.CreateRequest{Plan: plannedBinding(t, blank, model)}, &result)
		requireError(t, result.Diagnostics, "interaktive Hub-Sitzung")
	})
}

func TestBindingReplaceFailsClosed(t *testing.T) {
	f := readBindingFixture(t)
	a, b := f.row(t, 0), f.row(t, 1)
	before := projectBindingLookups(f, t)
	request := string(f.ProjectReplaceRequest)
	next := string(f.ProjectReplaceResponse)
	for _, test := range []struct {
		name   string
		script []exchange
		want   string
	}{
		{"delegation denied", []exchange{{http.MethodPost, bindingsPath + "/replace", request, f.ReplaceDenied.Status, string(f.ReplaceDenied.Body)}}, "HTTP 403"},
		{"constraint admin lockout", []exchange{failure(http.MethodPost, bindingsPath+"/replace", request, http.StatusConflict, "constraint_admin_lockout")}, "constraint_admin_lockout"},
		{"ambiguous POST", []exchange{failure(http.MethodPost, bindingsPath+"/replace", request, http.StatusBadGateway, "upstream_error")}, "autorisierte Bindungsliste"},
		{"incomplete readback", []exchange{
			{http.MethodPost, bindingsPath + "/replace", request, http.StatusOK, next},
			get(bindingListURL(100, 0), string(f.IncompletePage)),
		}, "unvollständige"},
		{"old ID still present", []exchange{
			{http.MethodPost, bindingsPath + "/replace", request, http.StatusOK, next},
			bindingList(a, b, next),
		}, "erwarteten Austausch nicht"},
		{"wrong response scope", []exchange{
			{http.MethodPost, bindingsPath + "/replace", request, http.StatusOK, strings.Replace(next, projectA, projectB, 1)},
		}, "geplanten Scope"},
	} {
		t.Run(test.name, func(t *testing.T) {
			script := append([]exchange{}, before...)
			script = append(script, before...)
			script = append(script, bindingRole(bindingRoleB, "edit", projectScope, false))
			script = append(script, test.script...)
			r, blank := configuredBinding(t, scriptedHub(t, script...))
			imported := importBinding(t, r, blank, "project/"+projectA+"/"+bindingA)
			requireOK(t, imported.Diagnostics)
			var model bindingState
			requireOK(t, imported.State.Get(t.Context(), &model))
			model.RoleID = types.StringValue(bindingRoleB)
			result := resource.UpdateResponse{State: imported.State}
			r.Update(t.Context(), resource.UpdateRequest{State: imported.State, Plan: plannedBinding(t, imported.State, model)}, &result)
			requireError(t, result.Diagnostics, test.want)
			if !result.State.Raw.Equal(imported.State.Raw) {
				t.Fatal("unconfirmed replace changed state")
			}
		})
	}
}

func TestBindingOwnershipAndMaskedAbsence(t *testing.T) {
	f := readBindingFixture(t)
	a, b := f.row(t, 0), f.row(t, 1)
	t.Run("built-in project and canonical hub admin cannot be imported", func(t *testing.T) {
		r, blank := configuredBinding(t, scriptedHub(t,
			caller(), projectVisible(projectA), bindingList(a, b),
			bindingRole(bindingRoleA, "project-member", projectScope, true),
			who(fixtureUser, "interactive", "hub"), get(bindingListURL(100, 0), string(f.SystemBefore)),
			bindingRole(adminRole, "super-admin", systemScope, true),
		))
		requireError(t, importBinding(t, r, blank, "project/"+projectA+"/"+bindingA).Diagnostics, "Projekt-Governance")
		requireError(t, importBinding(t, r, blank, "system/"+bindingAdmin).Diagnostics, "Benutzer-Governance")
	})
	t.Run("same roles and principal in a different project cannot be adopted", func(t *testing.T) {
		r, blank := configuredBinding(t, scriptedHub(t, caller(), projectVisible(projectA), bindingList(a, b)))
		requireError(t, importBinding(t, r, blank, "project/"+projectA+"/"+bindingB).Diagnostics, "importierten Scope")
	})
	t.Run("protected and out-of-scope groups cannot be adopted", func(t *testing.T) {
		group := strings.Replace(a, `"principalType": "user"`, `"principalType": "group"`, 1)
		groupPath := "/api/v1/groups/" + bindingUser
		baseGroup := `{"id":"` + bindingUser + `","groupType":"explicit","slug":"controls","_capabilities":{"actions":["read"]}`
		r, blank := configuredBinding(t, scriptedHub(t,
			caller(), projectVisible(projectA), bindingList(group), bindingRole(bindingRoleA, "review", projectScope, false),
			get(groupPath, baseGroup+`,"projectId":"`+projectB+`"}`),
			caller(), projectVisible(projectA), bindingList(group), bindingRole(bindingRoleA, "review", projectScope, false),
			get(groupPath, baseGroup+`,"annotations":{"scion.io/project-members-group":"true"}}`),
			caller(), projectVisible(projectA), bindingList(group), bindingRole(bindingRoleA, "review", projectScope, false),
			get(groupPath, baseGroup+`,"projectId":"`+projectA+`"}`),
		))
		input := "project/" + projectA + "/" + bindingA
		requireError(t, importBinding(t, r, blank, input).Diagnostics, "anderen Projekt-Scope")
		requireError(t, importBinding(t, r, blank, input).Diagnostics, "nicht vom Hub verwaltete Gruppen")
		requireOK(t, importBinding(t, r, blank, input).Diagnostics)
	})
	t.Run("template scope uses an authorized list without project item side effects", func(t *testing.T) {
		r, blank := configuredBinding(t, scriptedHub(t, caller(),
			get("/api/v1/projects?isTemplate=false&limit=100", `{"projects":[],"totalCount":0}`),
			get("/api/v1/projects?isTemplate=true&limit=100", `{"projects":[{"id":"`+projectB+`"}],"nextCursor":"o+1","totalCount":2}`),
			get("/api/v1/projects?cursor=o%2B1&isTemplate=true&limit=100", `{"projects":[{"id":"`+projectA+`","_capabilities":{"actions":["read"]}}],"totalCount":2}`),
			bindingList(a, b), bindingRole(bindingRoleA, "review", projectScope, false), bindingPrincipal(),
		))
		requireOK(t, importBinding(t, r, blank, "project/"+projectA+"/"+bindingA).Diagnostics)
	})
	t.Run("changing Hub principal fails before any binding read", func(t *testing.T) {
		script := append(projectBindingLookups(f, t), who(fixturePeer, "uat", "hub"))
		r, blank := configuredBinding(t, scriptedHub(t, script...))
		imported := importBinding(t, r, blank, "project/"+projectA+"/"+bindingA)
		requireOK(t, imported.Diagnostics)
		result := resource.ReadResponse{State: imported.State}
		r.Read(t.Context(), resource.ReadRequest{State: imported.State}, &result)
		requireError(t, result.Diagnostics, "Principal im State")
	})
	t.Run("catalog denial and item DELETE 404 are not absence", func(t *testing.T) {
		before := projectBindingLookups(f, t)
		script := append([]exchange{}, before...)
		script = append(script, caller(), projectVisible(projectA), failure(http.MethodGet, bindingListURL(100, 0), "", http.StatusNotFound, "not_found"))
		script = append(script, before...)
		script = append(script, failure(http.MethodDelete, bindingsPath+"/"+bindingA, "", http.StatusNotFound, "not_found"))
		r, blank := configuredBinding(t, scriptedHub(t, script...))
		imported := importBinding(t, r, blank, "project/"+projectA+"/"+bindingA)
		requireOK(t, imported.Diagnostics)
		result := resource.ReadResponse{State: imported.State}
		r.Read(t.Context(), resource.ReadRequest{State: imported.State}, &result)
		requireError(t, result.Diagnostics, "HTTP 404")
		if !result.State.Raw.Equal(imported.State.Raw) {
			t.Fatal("masked 404 removed state")
		}
		deleted := resource.DeleteResponse{State: imported.State}
		r.Delete(t.Context(), resource.DeleteRequest{State: imported.State}, &deleted)
		requireError(t, deleted.Diagnostics, "HTTP 404")
	})
	t.Run("only confirmed full absence removes state", func(t *testing.T) {
		script := append(projectBindingLookups(f, t), caller(), projectVisible(projectA), bindingList(b), bindingList(b))
		r, blank := configuredBinding(t, scriptedHub(t, script...))
		imported := importBinding(t, r, blank, "project/"+projectA+"/"+bindingA)
		requireOK(t, imported.Diagnostics)
		result := resource.ReadResponse{State: imported.State}
		r.Read(t.Context(), resource.ReadRequest{State: imported.State}, &result)
		requireOK(t, result.Diagnostics)
		if !result.State.Raw.IsNull() {
			t.Fatal("confirmed binding absence did not remove state")
		}
	})
}

func TestBindingPlanAndStaleWriteGuards(t *testing.T) {
	f := readBindingFixture(t)
	a, b := f.row(t, 0), f.row(t, 1)
	changed := strings.Replace(a, expires2099, "2098-01-01T00:00:00Z", 1)
	script := append(projectBindingLookups(f, t), caller(), projectVisible(projectA), bindingList(changed, b))
	r, blank := configuredBinding(t, scriptedHub(t, script...))
	imported := importBinding(t, r, blank, "project/"+projectA+"/"+bindingA)
	requireOK(t, imported.Diagnostics)
	var model bindingState
	requireOK(t, imported.State.Get(t.Context(), &model))
	ctx := t.Context()
	moved := model
	moved.ScopeID = types.StringValue(projectB)
	var planResponse resource.ModifyPlanResponse
	r.ModifyPlan(ctx, resource.ModifyPlanRequest{State: imported.State, Plan: plannedBinding(t, imported.State, moved)}, &planResponse)
	requireError(t, planResponse.Diagnostics, "unveränderlich")
	expiryOnly := model
	expiryOnly.ExpiresAt = types.StringValue("2098-01-01T00:00:00Z")
	planResponse = resource.ModifyPlanResponse{}
	r.ModifyPlan(ctx, resource.ModifyPlanRequest{State: imported.State, Plan: plannedBinding(t, imported.State, expiryOnly)}, &planResponse)
	requireError(t, planResponse.Diagnostics, "Gültigkeitsänderung benötigt einen Rollenwechsel")
	model.RoleID = types.StringValue(bindingRoleB)
	next := plannedBinding(t, imported.State, model)
	planResponse = resource.ModifyPlanResponse{}
	r.ModifyPlan(ctx, resource.ModifyPlanRequest{State: imported.State, Plan: next}, &planResponse)
	requireOK(t, planResponse.Diagnostics)
	result := resource.UpdateResponse{State: imported.State}
	r.Update(ctx, resource.UpdateRequest{State: imported.State, Plan: next}, &result)
	requireError(t, result.Diagnostics, "Gültigkeit weichen vom State ab")
	if !result.State.Raw.Equal(imported.State.Raw) {
		t.Fatal("stale plan changed state")
	}
}

func TestUnfilteredBindingListContract(t *testing.T) {
	f := readBindingFixture(t)
	a, b := f.row(t, 0), f.row(t, 1)
	first, second := get(bindingListURL(1, 0), string(f.ProjectBefore[0])), get(bindingListURL(1, 1), string(f.ProjectBefore[1]))
	t.Run("complete repeatable offset list", func(t *testing.T) {
		rows, err := listBindings(t.Context(), scriptedHub(t, first, second, first, second), 1, "")
		if err != nil || len(rows) != 2 || rows[bindingA].ScopeID != projectA || rows[bindingB].ScopeID != projectB {
			t.Fatalf("unexpected rows: %+v; %v", rows, err)
		}
	})
	t.Run("duplicate across offsets", func(t *testing.T) {
		rows, err := listBindings(t.Context(), scriptedHub(t, first, get(bindingListURL(1, 1), first.response)), 1, "")
		if err == nil || rows != nil || !strings.Contains(err.Error(), "mehrdeutige Bindungs-IDs") {
			t.Fatalf("unexpected result: %+v; %v", rows, err)
		}
	})
	t.Run("same count but changing rows", func(t *testing.T) {
		diff := get(bindingListURL(1, 1), strings.Replace(second.response, bindingB, bindingNext, 1))
		rows, err := listBindings(t.Context(), scriptedHub(t, first, second, first, diff), 1, "")
		if err == nil || rows != nil || !strings.Contains(err.Error(), "während des Lesens geändert") {
			t.Fatalf("unexpected result: %+v; %v", rows, err)
		}
	})
	t.Run("read-only source is sorted and excludes synthesized membership", func(t *testing.T) {
		d := readData(t, NewRoleBindingsDataSource(), scriptedHub(t, bindingList(b, a)), "role_bindings", nil)
		requireOK(t, d.Diagnostics)
		var model struct {
			Bindings []bindingItem `tfsdk:"bindings"`
		}
		requireOK(t, d.State.Get(t.Context(), &model))
		if len(model.Bindings) != 2 || model.Bindings[0].ID != bindingA || model.Bindings[1].ID != bindingB ||
			model.Bindings[0].ExpiresAt.ValueString() != expires2099 {
			t.Fatalf("unexpected bindings: %+v", model)
		}
	})
	t.Run("source requires Hub permission", func(t *testing.T) {
		d := readData(t, NewRoleBindingsDataSource(), scriptedHub(t, failure(http.MethodGet, bindingListURL(100, 0), "", http.StatusForbidden, "forbidden")), "role_bindings", nil)
		requireError(t, d.Diagnostics, "HTTP 403")
	})
	t.Run("empty source", func(t *testing.T) {
		d := readData(t, NewRoleBindingsDataSource(), scriptedHub(t, bindingList()), "role_bindings", nil)
		requireOK(t, d.Diagnostics)
		var model struct {
			Bindings []bindingItem `tfsdk:"bindings"`
		}
		requireOK(t, d.State.Get(t.Context(), &model))
		if model.Bindings == nil || len(model.Bindings) != 0 {
			t.Fatalf("unexpected empty list: %+v", model)
		}
	})
}
