package rbac

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestEffectiveAccessRead(t *testing.T) {
	const target = "/api/v1/admin/effective-access?principalId=" + fixturePeer + "&principalType=agent"
	const body = `{"scopeType":"system","activeBindingCount":1,"boundaries":[{"id":"` + fixtureOther + `","name":"cap","status":"active"}],"restrictions":[{"kind":"agent_scope","label":"Agent scopes","detail":"` + fixtureSecret + `"}]}`
	client := scriptedHub(t, get(target, body), get(target, body), failure(http.MethodGet, target, "", http.StatusForbidden, "forbidden"))
	input := effectiveAccessModel{principalInput: principalInput{"agent", fixturePeer}}
	for range 2 {
		result := readData(t, NewEffectiveAccessDataSource(), client, "effective_access", input)
		requireOK(t, result.Diagnostics)
		var got effectiveAccessModel
		requireOK(t, result.State.Get(t.Context(), &got))
		if got.Scope.ValueString() != systemScope || got.ActiveBindingCount.ValueInt64() != 1 ||
			len(got.Boundaries) != 1 || got.Boundaries[0].ID != fixtureOther ||
			len(got.Restrictions) != 1 || got.Restrictions[0].Kind != "agent_scope" {
			t.Fatalf("wrong access view: %+v", got)
		}
	}
	result := readData(t, NewEffectiveAccessDataSource(), client, "effective_access", input)
	requireError(t, result.Diagnostics, "403")
}

func TestEffectivePermissionsScopeAndGate(t *testing.T) {
	const base = "/api/v1/admin/effective-permissions?principalId=" + fixtureUser + "&principalType=user"
	const project = base + "&projectId=" + fixtureScope
	const systemBody = `{"principal":{"type":"user","id":"` + fixtureUser + `","status":"suspended"},"scope":{"type":"system"},"statusGate":{"reason":"suspended"},"permissions":[],"removed":[]}`
	const projectBody = `{"principal":{"type":"user","id":"` + fixtureUser + `","status":"active"},"scope":{"type":"project","id":"` + fixtureScope + `"},"statusGate":null,"permissions":[{"id":"project.read","source":"` + fixtureSecret + `"}],"removed":[{"id":"agent.create"}]}`
	input := effectivePermissionsModel{principalInput: principalInput{"user", fixtureUser}}
	client := scriptedHub(t, get(base, systemBody), get(project, projectBody), get(project, systemBody),
		failure(http.MethodGet, project, "", 404, "not_found"))
	system := readData(t, NewEffectivePermissionsDataSource(), client, "effective_permissions", input)
	requireOK(t, system.Diagnostics)
	var got effectivePermissionsModel
	requireOK(t, system.State.Get(t.Context(), &got))
	if got.Scope.ValueString() != systemScope || got.StatusGate.ValueString() != "suspended" || len(got.PermissionIDs) != 0 {
		t.Fatalf("wrong system-scoped result: %+v", got)
	}
	input.Project = types.StringValue(fixtureScope)
	result := readData(t, NewEffectivePermissionsDataSource(), client, "effective_permissions", input)
	requireOK(t, result.Diagnostics)
	requireOK(t, result.State.Get(t.Context(), &got))
	if !got.StatusGate.IsNull() || got.Scope.ValueString() != projectScope || !reflect.DeepEqual(got.PermissionIDs, []string{"project.read"}) ||
		!reflect.DeepEqual(got.RemovedIDs, []string{"agent.create"}) {
		t.Fatalf("wrong project-scoped result: %+v", got)
	}
	result = readData(t, NewEffectivePermissionsDataSource(), client, "effective_permissions", input)
	requireError(t, result.Diagnostics, "bestätigt Ziel, Scope")
	result = readData(t, NewEffectivePermissionsDataSource(), client, "effective_permissions", input)
	requireError(t, result.Diagnostics, "hub.effective_permissions")
	input.Kind = "agent"
	result = readData(t, NewEffectivePermissionsDataSource(), client, "effective_permissions", input)
	requireError(t, result.Diagnostics, "Ungültiger Principal")
}

func TestAuthzExplanationIsSingleDecision(t *testing.T) {
	const target = "/api/v1/authz/explain"
	const body = `{"resource":{"type":"project","id":"` + fixtureScope + `","projectId":"` + fixtureScope + `"},"action":"read"}`
	const cross = `{"resource":{"type":"project","id":"` + fixtureScope + `","projectId":"` + fixtureScope + `"},"action":"read","permission":"project.read","principalId":"` + fixturePeer + `","principalKind":"user"}`
	const denied = `{"allowed":false,"reason":"credential_scope_denied","trace":[{"step":"credential","detail":"` + fixtureSecret + `"}]}`
	client := scriptedHub(t,
		exchange{http.MethodPost, target, body, 200, denied},
		exchange{http.MethodPost, target, body, 200, `{"reason":"missing decision"}`},
		failure(http.MethodPost, target, cross, 403, "forbidden"),
	)
	input := authzExplanationModel{Type: "project", Action: "read", ID: types.StringValue(fixtureScope), Project: types.StringValue(fixtureScope)}
	result := readData(t, NewAuthzExplanationDataSource(), client, "authz_explanation", input)
	requireOK(t, result.Diagnostics)
	var got authzExplanationModel
	requireOK(t, result.State.Get(t.Context(), &got))
	if got.Allowed.IsNull() || got.Allowed.ValueBool() || got.Reason.ValueString() != "credential_scope_denied" ||
		!reflect.DeepEqual(got.TraceSteps, []string{"credential"}) {
		t.Fatalf("wrong explanation: %+v", got)
	}
	result = readData(t, NewAuthzExplanationDataSource(), client, "authz_explanation", input)
	requireError(t, result.Diagnostics, "keine vollständige Entscheidung")
	input.Principal = types.StringValue(fixturePeer)
	result = readData(t, NewAuthzExplanationDataSource(), client, "authz_explanation", input)
	requireError(t, result.Diagnostics, "principal_id und principal_kind")
	input.Kind, input.Permission = types.StringValue("user"), types.StringValue("project.read")
	result = readData(t, NewAuthzExplanationDataSource(), client, "authz_explanation", input)
	requireError(t, result.Diagnostics, "403")
}
