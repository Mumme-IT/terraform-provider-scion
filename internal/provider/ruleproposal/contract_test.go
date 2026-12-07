package ruleproposal

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const (
	project      = "9cd51e95-7ac7-448d-9861-01f7f71e0158"
	first        = "a22cded0-92e2-427a-a047-d5e8a4c26d08"
	second       = "7e84ea93-7c4c-4010-9cc2-4c0a53865462"
	target       = "def26996-5cc4-40eb-a1ca-68a86aeef026"
	digest       = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	token        = "scion-proposal-contract-token"
	privateValue = "private-hub-task-and-command"
	stamp        = "2026-12-01T10:00:00Z"
	collection   = "/api/v1/projects/" + project + "/rule-proposals"
	item         = collection + "/" + first
)

func TestDataSourcesFollowFilteredCallerScope(t *testing.T) {
	firstProposal := proposalJSON(first, "pending")
	secondProposal := proposalJSON(second, "pending")
	f := newFixture(t,
		exchange{method: "GET", path: collection, query: "consumer=trigger&limit=5&status=pending&targetId=" + target,
			body: pageJSON("caller", "opaque+/= %", 2, firstProposal)},
		exchange{method: "GET", path: collection, query: "consumer=trigger&cursor=opaque%2B%2F%3D+%25&limit=5&status=pending&targetId=" + target,
			body: pageJSON("caller", "", 2, secondProposal)},
		exchange{method: "GET", path: item, body: fmt.Sprintf(`{"proposal":%s}`, firstProposal)},
	)
	state, d := f.read("scion_rule_proposals", map[string]any{"project_id": project, "status": "pending", "target_id": target})
	requireNoDiagnostics(t, d)
	values := object(t, state)
	if !values["scope"].Equal(tftypes.NewValue(tftypes.String, "caller")) ||
		!values["total_count"].Equal(tftypes.NewValue(tftypes.Number, 2)) {
		t.Fatalf("incorrect list scope or count: %s", state)
	}
	var list []tftypes.Value
	if err := values["proposals"].As(&list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || !object(t, list[0])["proposal_id"].Equal(tftypes.NewValue(tftypes.String, first)) ||
		!object(t, list[1])["proposal_id"].Equal(tftypes.NewValue(tftypes.String, second)) {
		t.Fatalf("incorrect list order or contents: %s", state)
	}
	checkNoPrivateOutput(t, state.String())

	state, d = f.read("scion_rule_proposal", map[string]any{"project_id": project, "proposal_id": first})
	requireNoDiagnostics(t, d)
	values = object(t, state)
	for name, want := range map[string]string{
		"consumer": "trigger", "status": "pending", "verb": "update", "target_id": target, "content_digest": digest, "expires_at": "2026-12-02T10:00:00Z",
	} {
		if !values[name].Equal(tftypes.NewValue(tftypes.String, want)) {
			t.Errorf("%s = %s, want %q", name, values[name], want)
		}
	}
	if !values["base_revision"].Equal(tftypes.NewValue(tftypes.Number, 7)) || !values["decided_at"].IsNull() {
		t.Errorf("incorrect revision or decision timestamp: %s", state)
	}
	checkNoPrivateOutput(t, state.String())
}

func TestDataSourceReadsEmptyProjectScope(t *testing.T) {
	f := newFixture(t, exchange{method: "GET", path: collection, query: "consumer=trigger&limit=5",
		body: pageJSON("", "", 0)})
	state, d := f.read("scion_rule_proposals", map[string]any{"project_id": project})
	requireNoDiagnostics(t, d)
	values := object(t, state)
	if !values["scope"].Equal(tftypes.NewValue(tftypes.String, "project")) ||
		!values["total_count"].Equal(tftypes.NewValue(tftypes.Number, 0)) ||
		!values["proposals"].Equal(tftypes.NewValue(values["proposals"].Type(), []tftypes.Value{})) {
		t.Errorf("incorrect empty project list: %s", state)
	}
}

func TestListRejectsIncompletePagination(t *testing.T) {
	for _, tt := range []struct {
		name, lastPage, diagnostic string
	}{
		{"repeated opaque cursor", pageJSON("caller", "next-page", 3, proposalJSON(second, "pending")), "repeated a pagination cursor"},
		{"scope change", pageJSON("", "", 3, proposalJSON(second, "pending")), "changed scope or total count"},
		{"partial list", pageJSON("caller", "", 3, proposalJSON(second, "pending")), "inconsistent pagination and total count"},
		{"duplicate item", pageJSON("caller", "", 3, proposalJSON(first, "pending")), "repeated a proposal"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t,
				exchange{method: "GET", path: collection, query: "consumer=trigger&limit=5",
					body: pageJSON("caller", "next-page", 3, proposalJSON(first, "pending"))},
				exchange{method: "GET", path: collection, query: "consumer=trigger&cursor=next-page&limit=5", body: tt.lastPage},
			)
			state, d := f.read("scion_rule_proposals", map[string]any{"project_id": project})
			requireDiagnostic(t, d, tfprotov6.DiagnosticSeverityError, tt.diagnostic, "proposal-contract-id")
			if state.Type() != nil && !state.IsNull() && !object(t, state)["proposals"].IsNull() {
				t.Error("pagination failure returned proposal state")
			}
		})
	}
}

func TestDataSourcesDiagnoseGateAndPermissions(t *testing.T) {
	f := newFixture(t,
		exchange{method: "GET", path: collection, query: "consumer=trigger&limit=5", body: pageJSON("", "", 0)},
		exchange{method: "GET", path: item, body: detailJSON("pending")},
		exchange{method: "GET", path: item, status: 404, body: apiErrorJSON("not_found")},
		exchange{method: "GET", path: collection, query: "consumer=trigger&limit=5", status: 404, body: apiErrorJSON("not_found")},
		exchange{method: "GET", path: collection, query: "consumer=trigger&limit=5", status: 403, body: apiErrorJSON("forbidden")},
		exchange{method: "GET", path: item, body: fmt.Sprintf(`{"proposal":%s}`, proposalJSON(second, "pending"))},
	)
	listInputs := map[string]any{"project_id": project}
	detailInputs := map[string]any{"project_id": project, "proposal_id": first}
	_, d := f.read("scion_rule_proposals", listInputs)
	requireNoDiagnostics(t, d)
	_, d = f.read("scion_rule_proposal", detailInputs)
	requireNoDiagnostics(t, d)
	_, d = f.read("scion_rule_proposal", detailInputs)
	requireDiagnostic(t, d, tfprotov6.DiagnosticSeverityError, "HTTP 404", "not_found", "caller visibility", "hub.rule_proposals", first)
	_, d = f.read("scion_rule_proposals", listInputs)
	requireDiagnostic(t, d, tfprotov6.DiagnosticSeverityError, "HTTP 404", "not_found", "hub.rule_proposals", project)
	_, d = f.read("scion_rule_proposals", listInputs)
	requireDiagnostic(t, d, tfprotov6.DiagnosticSeverityError, "HTTP 403", "forbidden", "permissions", "proposal-contract-id")
	_, d = f.read("scion_rule_proposal", detailInputs)
	requireDiagnostic(t, d, tfprotov6.DiagnosticSeverityError, "requested scope", first)
}

func proposalJSON(id, status string) string {
	decided := ""
	if status != "pending" {
		decided = `,"decidedAt":"` + stamp + `"`
	}
	return fmt.Sprintf(`{"id":%q,"projectId":%q,"consumer":"trigger","targetId":%q,"baseRevision":7,
		"verb":"update","status":%q,"contentDigest":%q,"createdAt":%q,"updatedAt":%q,"expiresAt":"2026-12-02T10:00:00Z",
		"content":%q,"summary":%q,"diff":{"task":%q},"proposerLabel":%q,"decisionRef":%q,
		"proposerDeleted":false,"governsProposer":true,"governsProposerReason":%q%s}`,
		id, project, target, status, digest, stamp, stamp, privateValue, privateValue, privateValue, privateValue, privateValue, privateValue, decided)
}

func pageJSON(scope, cursor string, count int, proposals ...string) string {
	return fmt.Sprintf(`{"scope":%q,"nextCursor":%q,"totalCount":%d,"serverTime":%q,"proposals":[%s]}`,
		scope, cursor, count, stamp, strings.Join(proposals, ","))
}

func apiErrorJSON(code string) string {
	return fmt.Sprintf(`{"error":{"code":%q,"message":%q,"details":%q}}`, code, privateValue, token)
}

type testProvider struct {
	client *hub.Client
}

func (testProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
}

func (testProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}

func (p testProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	resp.DataSourceData = p.client
	resp.ActionData = p.client
}

func (testProvider) Resources(context.Context) []func() resource.Resource { return nil }

func (testProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{NewListDataSource, NewDetailDataSource}
}

type exchange struct {
	method, path, query string
	requestBody         map[string]any
	status              int
	body                string
}

type fixture struct {
	t       *testing.T
	server  tfprotov6.ProviderServer
	schemas *tfprotov6.GetProviderSchemaResponse
}

func newFixture(t *testing.T, steps ...exchange) fixture {
	t.Helper()
	var mu sync.Mutex
	handled := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if handled >= len(steps) {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		step := steps[handled]
		handled++
		if r.Method != step.method || r.URL.Path != step.path || r.URL.RawQuery != step.query {
			t.Errorf("request %d = %s %s; want %s %s query %q", handled, r.Method, r.URL, step.method, step.path, step.query)
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("missing or incorrect authorization")
		}
		if step.requestBody != nil {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !reflect.DeepEqual(step.requestBody, body) {
				t.Errorf("unexpected request body for %s", step.path)
			}
		} else if r.ContentLength != 0 {
			t.Errorf("unexpected request body for %s", step.path)
		}
		if step.status == -1 {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-ID", "proposal-contract-id")
		if step.status != 0 {
			w.WriteHeader(step.status)
		}
		fmt.Fprint(w, step.body)
	}))
	t.Cleanup(func() {
		server.Close()
		mu.Lock()
		defer mu.Unlock()
		if handled != len(steps) {
			t.Errorf("handled %d Hub calls, want %d", handled, len(steps))
		}
	})
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL, token, roots)
	if err != nil {
		t.Fatal(err)
	}
	p := providerserver.NewProtocol6(testProvider{client: client})()
	schemas, err := p.GetProviderSchema(t.Context(), &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	requireNoDiagnostics(t, schemas.Diagnostics)
	configured, err := p.ConfigureProvider(t.Context(), &tfprotov6.ConfigureProviderRequest{
		Config: config(t, schemas.Provider, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	requireNoDiagnostics(t, configured.Diagnostics)
	return fixture{t: t, server: p, schemas: schemas}
}

func (f fixture) read(name string, inputs map[string]any) (tftypes.Value, []*tfprotov6.Diagnostic) {
	f.t.Helper()
	s := f.schemas.DataSourceSchemas[name]
	response, err := f.server.ReadDataSource(f.t.Context(), &tfprotov6.ReadDataSourceRequest{
		TypeName: name, Config: config(f.t, s, inputs),
	})
	if err != nil {
		f.t.Fatal(err)
	}
	if response.State == nil {
		return tftypes.Value{}, response.Diagnostics
	}
	value, err := response.State.Unmarshal(s.ValueType())
	if err != nil {
		f.t.Fatal(err)
	}
	return value, response.Diagnostics
}

func config(t *testing.T, s *tfprotov6.Schema, inputs map[string]any) *tfprotov6.DynamicValue {
	t.Helper()
	typ := s.ValueType().(tftypes.Object)
	values := make(map[string]tftypes.Value, len(typ.AttributeTypes))
	for name, attr := range typ.AttributeTypes {
		values[name] = tftypes.NewValue(attr, inputs[name])
	}
	result, err := tfprotov6.NewDynamicValue(typ, tftypes.NewValue(typ, values))
	if err != nil {
		t.Fatal(err)
	}
	return &result
}

func object(t *testing.T, value tftypes.Value) map[string]tftypes.Value {
	t.Helper()
	var data map[string]tftypes.Value
	if err := value.As(&data); err != nil {
		t.Fatal(err)
	}
	return data
}

func requireNoDiagnostics(t *testing.T, diagnostics []*tfprotov6.Diagnostic) {
	t.Helper()
	for _, diagnostic := range diagnostics {
		t.Errorf("unexpected diagnostic: %s: %s", diagnostic.Summary, diagnostic.Detail)
	}
	if len(diagnostics) != 0 {
		t.FailNow()
	}
}

func requireDiagnostic(t *testing.T, diagnostics []*tfprotov6.Diagnostic, severity tfprotov6.DiagnosticSeverity, snippets ...string) {
	t.Helper()
	if len(diagnostics) != 1 || diagnostics[0].Severity != severity {
		t.Fatalf("want one diagnostic with severity %v, got %v", severity, diagnostics)
	}
	output := diagnostics[0].Summary + ": " + diagnostics[0].Detail
	checkNoPrivateOutput(t, output)
	for _, snippet := range snippets {
		if !strings.Contains(output, snippet) {
			t.Errorf("diagnostic %q does not contain %q", output, snippet)
		}
	}
}

func checkNoPrivateOutput(t *testing.T, output string) {
	t.Helper()
	for _, value := range []string{token, privateValue} {
		if strings.Contains(output, value) {
			t.Error("output contains a private fixture value")
		}
	}
}
