package accessconstraint

import (
	"crypto/x509"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
)

const (
	constraintID      = "11111111-1111-4111-8111-111111111111"
	secondConstraint  = "22222222-2222-4222-8222-222222222222"
	projectID         = "33333333-3333-4333-8333-333333333333"
	listPath          = "/api/v1/admin/access-constraints"
	auditPath         = listPath + "/" + constraintID + "/audit"
	gatePath          = "/api/v1/experiments"
	redactedFixture   = "never-copy-this-audit-value"
	fixtureCredential = "access-constraint-fixture-only"
)

func TestAccessConstraintsReadsProjectPages(t *testing.T) {
	first := summary(constraintID, `{"kind":"principal","principalType":"group","principalId":"legacy-group"}`, "degraded")
	second := summary(secondConstraint, `{"kind":"all_principals"}`, "healthy")
	query := "?pageSize=1&scopeId=" + projectID + "&scopeType=project"
	client := fixture(t, gateEnabled(),
		ok(listPath+query, listPage(first, 2, "token+/=")),
		ok(listPath+"?pageSize=1&pageToken=token%2B%2F%3D&scopeId="+projectID+"&scopeType=project", listPage(second, 2, "")),
	)
	response := readSource(t, NewAccessConstraintsDataSource(), "scion_access_constraints", client, constraintsModel{
		ProjectID: ptr(projectID), PageSize: ptr(int64(1)),
	})
	requireNoErrors(t, response.Diagnostics)
	var state constraintsModel
	requireNoErrors(t, response.State.Get(t.Context(), &state))
	if state.Visibility != "hub" || state.TotalCount != 2 || len(state.Constraints) != 2 {
		t.Fatalf("unexpected list state: %#v", state)
	}
	row := state.Constraints[0]
	if row.ID != constraintID || row.Name != "Deployment boundary" || row.Revision != "3" ||
		row.Scope.Type != "project" || row.Scope.ProjectID == nil || *row.Scope.ProjectID != projectID ||
		row.Subject.Kind != "principal" || row.Subject.PrincipalType == nil || *row.Subject.PrincipalType != "group" ||
		row.Health != "degraded" || row.Status != "recovery_disabled" || row.MaximumPermissionCount != 5 ||
		row.NotBefore == nil || *row.NotBefore != "2026-07-26T14:30:00Z" || row.ExpiresAt != nil ||
		state.Constraints[1].ID != secondConstraint || state.Constraints[1].Subject.PrincipalID != nil {
		t.Fatalf("unexpected constraint summaries: %#v", state.Constraints)
	}
}

func TestAccessConstraintAuditReadsRetainedPagesWithoutRawData(t *testing.T) {
	first := auditRow(secondConstraint, constraintID, "update", `"1"`, "2", "2026-07-26T17:30:00+02:00")
	last := auditRow("99999999-9999-4999-8999-999999999999", constraintID, "create", "null", "1", "2026-07-26T14:30:00Z")
	client := fixture(t, gateEnabled(),
		ok(auditPath+"?pageSize=1", auditPage(first, 2, "audit+/=")),
		ok(auditPath+"?pageSize=1&pageToken=audit%2B%2F%3D", auditPage(last, 2, "")),
	)
	response := readSource(t, NewAccessConstraintAuditDataSource(), "scion_access_constraint_audit", client, auditModel{
		ConstraintID: constraintID, PageSize: ptr(int64(1)),
	})
	requireNoErrors(t, response.Diagnostics)
	var state auditModel
	requireNoErrors(t, response.State.Get(t.Context(), &state))
	if state.Visibility != "constraint_audit" || state.ConstraintID != constraintID ||
		state.TotalCount != 2 || state.RetentionMaxRows != 1000 || len(state.Events) != 2 {
		t.Fatalf("unexpected audit state: %#v", state)
	}
	if update := state.Events[0]; update.Operation != "update" || update.BeforeRevision == nil ||
		*update.BeforeRevision != "1" || update.AfterRevision != "2" || update.Timestamp != "2026-07-26T15:30:00Z" {
		t.Fatalf("unexpected update summary: %#v", update)
	}
	if create := state.Events[1]; create.Operation != "create" || create.BeforeRevision != nil || create.AfterRevision != "1" {
		t.Fatalf("unexpected create summary: %#v", create)
	}
	for _, private := range []string{redactedFixture, secondConstraint, "99999999-9999-4999-8999-999999999999", "audit+/=", "9876"} {
		if strings.Contains(response.State.Raw.String(), private) {
			t.Fatal("Terraform state contains a raw audit field")
		}
	}
}

func TestAccessConstraintReadsDistinguishEmptyFromUnavailable(t *testing.T) {
	t.Run("empty Hub inventory", func(t *testing.T) {
		client := fixture(t, gateEnabled(), ok(listPath+"?pageSize=50", `{"items":[],"totalCount":0}`))
		response := readSource(t, NewAccessConstraintsDataSource(), "scion_access_constraints", client, constraintsModel{})
		requireNoErrors(t, response.Diagnostics)
		var state constraintsModel
		requireNoErrors(t, response.State.Get(t.Context(), &state))
		if state.Constraints == nil || state.TotalCount != 0 || state.Visibility != "hub" {
			t.Fatalf("unexpected empty view: %#v", state)
		}
	})
	t.Run("empty retained history", func(t *testing.T) {
		client := fixture(t, gateEnabled(), ok(auditPath+"?pageSize=50", auditPage("", 0, "")))
		response := readSource(t, NewAccessConstraintAuditDataSource(), "scion_access_constraint_audit", client, auditModel{ConstraintID: constraintID})
		requireNoErrors(t, response.Diagnostics)
		var state auditModel
		requireNoErrors(t, response.State.Get(t.Context(), &state))
		if state.Events == nil || state.TotalCount != 0 || state.Visibility != "constraint_audit" {
			t.Fatalf("unexpected empty view: %#v", state)
		}
	})
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusAccepted} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			errorBody := fmt.Sprintf(`{"error":{"code":"denied","message":%q,"details":%q}}`, redactedFixture, redactedFixture)
			for _, target := range []string{listPath, auditPath} {
				client := fixture(t, gateEnabled(), reply{target: target + "?pageSize=50", status: status, body: errorBody})
				if target == auditPath {
					response := readSource(t, NewAccessConstraintAuditDataSource(), "scion_access_constraint_audit", client, auditModel{ConstraintID: constraintID})
					requireReadError(t, response, fmt.Sprintf("HTTP %d", status))
				} else {
					response := readSource(t, NewAccessConstraintsDataSource(), "scion_access_constraints", client, constraintsModel{})
					requireReadError(t, response, fmt.Sprintf("HTTP %d", status))
				}
			}
		})
	}
}

func TestAccessConstraintReadsRequireTheirExperiment(t *testing.T) {
	for _, tc := range []struct {
		name string
		gate reply
		want string
	}{
		{"disabled", ok(gatePath, `{"experiments":{"hub.access_constraints":false,"hub.effective_permissions":true}}`), "is disabled"},
		{"missing", ok(gatePath, `{"experiments":{"hub.effective_permissions":true}}`), "did not report"},
		{"null", ok(gatePath, `{"experiments":{"hub.access_constraints":null}}`), "did not report"},
		{"malformed", ok(gatePath, `{"experiments":{"hub.access_constraints":"true"}}`), "invalid or unexpected JSON"},
		{"denied", reply{target: gatePath, status: http.StatusForbidden}, "HTTP 403"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := fixture(t, tc.gate)
			requireReadError(t, readSource(t, NewAccessConstraintsDataSource(), "scion_access_constraints", client, constraintsModel{}), tc.want)
			client = fixture(t, tc.gate)
			requireReadError(t, readSource(t, NewAccessConstraintAuditDataSource(), "scion_access_constraint_audit",
				client, auditModel{ConstraintID: constraintID}), tc.want)
		})
	}
}

func TestAccessConstraintsRejectInconsistentPages(t *testing.T) {
	row := summary(constraintID, `{"kind":"all_principals"}`, "healthy")
	next := summary(secondConstraint, `{"kind":"all_principals"}`, "healthy")
	first := listPath + "?pageSize=1"
	second := first + "&pageToken=c"
	for _, tc := range []struct {
		name    string
		replies []reply
		want    string
	}{
		{"null items", []reply{ok(first, `{"items":null,"totalCount":0}`)}, "invalid page"},
		{"missing total", []reply{ok(first, `{"items":[]}`)}, "invalid page"},
		{"null cursor", []reply{ok(first, `{"items":[],"totalCount":0,"nextPageToken":null}`)}, "invalid page cursor"},
		{"incomplete", []reply{ok(first, listPage(row, 2, ""))}, "ended pagination"},
		{"unexpected cursor", []reply{ok(first, listPage(row, 1, "c"))}, "nonprogressing"},
		{"duplicate", []reply{ok(first, listPage(row, 2, "c")), ok(second, listPage(row, 2, ""))}, "duplicate row"},
		{"count changed", []reply{ok(first, listPage(row, 2, "c")), ok(second, listPage(next, 1, ""))}, "inconsistent total count"},
		{"repeated cursor", []reply{ok(first, listPage(row, 3, "c")), ok(second, listPage(next, 3, "c"))}, "nonprogressing"},
		{"empty page with cursor", []reply{ok(first, listPage("", 2, "c"))}, "nonprogressing"},
		{"page too large", []reply{ok(first, listPage(row+","+next, 2, ""))}, "invalid page"},
		{"lost access after first page", []reply{ok(first, listPage(row, 2, "c")), {target: second, status: http.StatusForbidden}}, "HTTP 403"},
		{"invalid summary revision", []reply{ok(first, listPage(strings.Replace(row, `"revision":"3"`, `"revision":"03"`, 1), 1, ""))}, "invalid access constraint summary"},
		{"missing bound", []reply{ok(first, listPage(strings.Replace(row, `,"expiresAt":null`, "", 1), 1, ""))}, "invalid access constraint time window"},
		{"invalid healthy subject", []reply{ok(first, listPage(summary(constraintID, `{"kind":"principal","principalType":"group","principalId":"old"}`, "healthy"), 1, ""))}, "invalid selector or scope"},
		{"foreign project", []reply{ok(first+"&scopeId="+projectID+"&scopeType=project", listPage(
			strings.Replace(row, projectID, secondConstraint, 1), 1, ""))}, "outside the requested project filter"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := constraintsModel{PageSize: ptr(int64(1))}
			if tc.name == "foreign project" {
				model.ProjectID = ptr(projectID)
			}
			client := fixture(t, append([]reply{gateEnabled()}, tc.replies...)...)
			requireReadError(t, readSource(t, NewAccessConstraintsDataSource(), "scion_access_constraints", client, model), tc.want)
		})
	}
}

func TestAccessConstraintAuditRejectsInvalidHistory(t *testing.T) {
	first := auditPath + "?pageSize=1"
	second := first + "&pageToken=c"
	row := auditRow(secondConstraint, constraintID, "recovery_disable", `"2"`, "3", "2026-07-26T14:30:00Z")
	for _, tc := range []struct {
		name    string
		replies []reply
		want    string
	}{
		{"inexact", []reply{ok(first, strings.Replace(auditPage(row, 1, ""), `"totalCountExact":true`, `"totalCountExact":false`, 1))}, "retained audit count"},
		{"retention absent", []reply{ok(first, `{"items":[],"totalCount":0,"totalCountExact":true}`)}, "retained audit count"},
		{"retention exceeded", []reply{ok(first, auditPage(row, 1001, "c"))}, "retained audit count"},
		{"foreign constraint", []reply{ok(first, auditPage(strings.Replace(row, constraintID, projectID, 1), 1, ""))}, "different constraint"},
		{"unexpected operation", []reply{ok(first, auditPage(strings.Replace(row, `"recovery_disable"`, `"delete"`, 1), 1, ""))}, "unknown access constraint audit operation"},
		{"missing before revision", []reply{ok(first, auditPage(strings.Replace(row, `"beforeRevision":"2",`, "", 1), 1, ""))}, "invalid beforeRevision"},
		{"nonconsecutive revisions", []reply{ok(first, auditPage(strings.Replace(row, `"afterRevision":"3"`, `"afterRevision":"4"`, 1), 1, ""))}, "nonconsecutive revisions"},
		{"bad timestamp", []reply{ok(first, auditPage(strings.Replace(row, "2026-07-26T14:30:00Z", redactedFixture, 1), 1, ""))}, "invalid or unexpected JSON"},
		{"unsorted tie", []reply{ok(first, auditPage(row, 2, "c")), ok(second, auditPage(
			auditRow(projectID, constraintID, "update", `"1"`, "2", "2026-07-26T15:30:00+01:00"), 2, ""))}, "timestamp and ID order"},
		{"masked second page", []reply{ok(first, auditPage(row, 2, "c")), {target: second, status: http.StatusNotFound}}, "unavailable, hidden, or absent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := fixture(t, append([]reply{gateEnabled()}, tc.replies...)...)
			requireReadError(t, readSource(t, NewAccessConstraintAuditDataSource(), "scion_access_constraint_audit",
				client, auditModel{ConstraintID: constraintID, PageSize: ptr(int64(1))}), tc.want)
		})
	}
}

func TestAccessConstraintReadsRejectInvalidInputsBeforeContactingHub(t *testing.T) {
	client := fixture(t)
	requireReadError(t, readSource(t, NewAccessConstraintsDataSource(), "scion_access_constraints",
		client, constraintsModel{ProjectID: ptr("project-name")}), "Invalid project_id")
	requireReadError(t, readSource(t, NewAccessConstraintsDataSource(), "scion_access_constraints",
		client, constraintsModel{PageSize: ptr(int64(0))}), "Invalid page_size")
	requireReadError(t, readSource(t, NewAccessConstraintAuditDataSource(), "scion_access_constraint_audit",
		client, auditModel{ConstraintID: "../elsewhere"}), "Invalid constraint_id")
	requireReadError(t, readSource(t, NewAccessConstraintAuditDataSource(), "scion_access_constraint_audit",
		client, auditModel{ConstraintID: constraintID, PageSize: ptr(int64(201))}), "Invalid page_size")
}

func auditRow(id, target, operation, before, after, timestamp string) string {
	return fmt.Sprintf(`{"id":%q,"constraintId":%q,"operation":%q,"beforeRevision":%s,"afterRevision":%q,
		"timestamp":%q,"actorId":%q,"correlationId":%q,"batchOperationId":%q,"previewId":%q,"draftHash":%q,
		"classification":%q,"changedFields":[%q],"impactCounts":{"users":9876},"unknownPayload":{"value":%q}}`,
		id, target, operation, before, after, timestamp, redactedFixture, redactedFixture, redactedFixture, redactedFixture,
		redactedFixture, redactedFixture, redactedFixture, redactedFixture)
}

func auditPage(rows string, total int, cursor string) string {
	return fmt.Sprintf(`{"items":[%s],"totalCount":%d,"totalCountExact":true,"retention":{"maxRows":1000,"note":%q}%s}`,
		rows, total, redactedFixture, pageCursor(cursor))
}

func summary(id, subject, health string) string {
	return fmt.Sprintf(`{"id":%q,"name":"Deployment boundary","purpose":"Limit deployment access","subject":%s,
		"scope":{"type":"project","projectId":%q},"maximumPermissionCount":5,"revision":"3",
		"status":"recovery_disabled","health":{"state":%q,"unresolvedReferences":[]},
		"appliesWhen":{"notBefore":"2026-07-26T16:30:00+02:00","expiresAt":null},"_capabilities":{"actions":[]}}`,
		id, subject, projectID, health)
}

func listPage(rows string, total int, cursor string) string {
	return fmt.Sprintf(`{"items":[%s],"totalCount":%d,"_capabilities":{"actions":[]}%s}`, rows, total, pageCursor(cursor))
}

func pageCursor(cursor string) string {
	if cursor == "" {
		return ""
	}
	return fmt.Sprintf(`,"nextPageToken":%q`, cursor)
}

type reply struct {
	target string
	status int
	body   string
}

func ok(target, body string) reply {
	return reply{target: target, status: http.StatusOK, body: body}
}

func gateEnabled() reply {
	return ok(gatePath, `{"experiments":{"hub.access_constraints":true,"hub.effective_permissions":false}}`)
}

func fixture(t *testing.T, replies ...reply) *hub.Client {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		step := int(calls.Add(1)) - 1
		if step >= len(replies) {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.RequestURI())
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		want := replies[step]
		if r.Method != http.MethodGet || r.URL.RequestURI() != want.target ||
			r.Header.Get("Authorization") != "Bearer "+fixtureCredential || r.ContentLength != 0 {
			t.Errorf("request %d = %s %s; want authenticated GET %s without a body", step+1, r.Method, r.URL.RequestURI(), want.target)
		}
		w.Header().Set("X-Request-ID", "fixture-read")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(want.status)
		fmt.Fprint(w, want.body)
	}))
	t.Cleanup(func() {
		server.Close()
		if int(calls.Load()) != len(replies) {
			t.Errorf("sent %d requests; want %d", calls.Load(), len(replies))
		}
	})
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL, fixtureCredential, roots)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func readSource(t *testing.T, source datasource.DataSource, typeName string, client *hub.Client, model any) datasource.ReadResponse {
	t.Helper()
	ctx := t.Context()
	var metadata datasource.MetadataResponse
	source.Metadata(ctx, datasource.MetadataRequest{ProviderTypeName: "scion"}, &metadata)
	if metadata.TypeName != typeName {
		t.Fatalf("data source type = %s; want %s", metadata.TypeName, typeName)
	}
	var configured datasource.ConfigureResponse
	source.(datasource.DataSourceWithConfigure).Configure(ctx, datasource.ConfigureRequest{ProviderData: client}, &configured)
	requireNoErrors(t, configured.Diagnostics)
	var schema datasource.SchemaResponse
	source.Schema(ctx, datasource.SchemaRequest{}, &schema)
	requireNoErrors(t, schema.Diagnostics)
	config := tfsdk.State{Schema: schema.Schema}
	requireNoErrors(t, config.Set(ctx, model))
	state := tfsdk.State{Schema: schema.Schema}
	state.RemoveResource(ctx)
	response := datasource.ReadResponse{State: state}
	source.Read(ctx, datasource.ReadRequest{Config: tfsdk.Config{Schema: schema.Schema, Raw: config.Raw}}, &response)
	return response
}

func requireNoErrors(t *testing.T, diagnostics diag.Diagnostics) {
	t.Helper()
	if diagnostics.HasError() {
		t.Fatalf("unexpected diagnostics: %v", diagnostics)
	}
}

func requireReadError(t *testing.T, response datasource.ReadResponse, want string) {
	t.Helper()
	for _, diagnostic := range response.Diagnostics {
		text := diagnostic.Summary() + " " + diagnostic.Detail()
		if strings.Contains(text, redactedFixture) || strings.Contains(text, fixtureCredential) {
			t.Fatal("diagnostics exposed raw Hub data")
		}
	}
	if !response.Diagnostics.HasError() || !strings.Contains(fmt.Sprint(response.Diagnostics), want) {
		t.Fatalf("want error containing %q, got %v", want, response.Diagnostics)
	}
	if !response.State.Raw.IsNull() {
		t.Fatal("read error published state")
	}
}

func ptr[T any](value T) *T { return &value }
