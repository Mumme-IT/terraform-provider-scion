package ruleproposal

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func TestApproveWritesOnlyOnInvokeAndOnlyOnce(t *testing.T) {
	const name = "scion_rule_proposal_approve"
	f := newFixture(t,
		exchange{method: "GET", path: item, body: detailJSON("pending")},
		exchange{method: "POST", path: item + "/approve", requestBody: map[string]any{"contentDigest": digest, "baseRevision": float64(7)},
			body: fmt.Sprintf(`{"proposal":%s,"trigger":{"task":%q}}`, proposalJSON(first, "approved"), privateValue)},
		exchange{method: "GET", path: item, body: detailJSON("approved")},
		exchange{method: "GET", path: item, body: detailJSON("approved")},
	)
	inputs := map[string]any{"project_id": project, "proposal_id": first, "content_digest": digest, "base_revision": 7}
	actionConfig := config(t, f.schemas.ActionSchemas[name].Schema, inputs)
	actions := f.server.(tfprotov6.ActionServer)
	validated, err := actions.ValidateActionConfig(t.Context(), &tfprotov6.ValidateActionConfigRequest{
		ActionType: name, Config: actionConfig,
	})
	if err != nil {
		t.Fatal(err)
	}
	requireNoDiagnostics(t, validated.Diagnostics)
	planned, err := actions.PlanAction(t.Context(), &tfprotov6.PlanActionRequest{
		ActionType: name, Config: actionConfig,
	})
	if err != nil {
		t.Fatal(err)
	}
	requireNoDiagnostics(t, planned.Diagnostics)

	progress, diagnostics := f.invoke(name, inputs)
	requireNoDiagnostics(t, diagnostics)
	if !strings.Contains(progress, "approved") {
		t.Errorf("missing success status in %q", progress)
	}
	progress, diagnostics = f.invoke(name, inputs)
	requireNoDiagnostics(t, diagnostics)
	if !strings.Contains(progress, "already approved") {
		t.Errorf("missing repeat decision status in %q", progress)
	}
}

func TestApproveCreateProposalOnlyOnceWithoutBaseRevision(t *testing.T) {
	body := func(status string) string {
		value := strings.Replace(detailJSON(status), fmt.Sprintf(`"targetId":%q,"baseRevision":7,`, target), "", 1)
		return strings.Replace(value, `"verb":"update"`, `"verb":"create"`, 1)
	}
	f := newFixture(t,
		exchange{method: "GET", path: item, body: body("pending")},
		exchange{method: "POST", path: item + "/approve", requestBody: map[string]any{"contentDigest": digest}, body: body("approved")},
		exchange{method: "GET", path: item, body: body("approved")},
		exchange{method: "GET", path: item, body: body("approved")},
	)
	inputs := map[string]any{"project_id": project, "proposal_id": first, "content_digest": digest}
	_, d := f.invoke("scion_rule_proposal_approve", inputs)
	requireNoDiagnostics(t, d)
	progress, d := f.invoke("scion_rule_proposal_approve", inputs)
	requireNoDiagnostics(t, d)
	if !strings.Contains(progress, "already approved") {
		t.Errorf("missing repeat decision status in %q", progress)
	}
}

func TestRejectAndWithdrawDecisions(t *testing.T) {
	for _, tt := range []struct {
		action, status string
		reason         string
		requestBody    map[string]any
	}{
		{"reject", "rejected", privateValue, map[string]any{"reason": privateValue}},
		{"withdraw", "withdrawn", "", nil},
	} {
		t.Run(tt.action, func(t *testing.T) {
			f := newFixture(t,
				exchange{method: "GET", path: item, body: detailJSON("pending")},
				exchange{method: "POST", path: item + "/" + tt.action, requestBody: tt.requestBody, body: detailJSON(tt.status)},
				exchange{method: "GET", path: item, body: detailJSON(tt.status)},
				exchange{method: "GET", path: item, body: detailJSON(tt.status)},
			)
			inputs := map[string]any{"project_id": project, "proposal_id": first}
			if tt.reason != "" {
				inputs["reason"] = tt.reason
			}
			_, d := f.invoke("scion_rule_proposal_"+tt.action, inputs)
			requireNoDiagnostics(t, d)
			progress, d := f.invoke("scion_rule_proposal_"+tt.action, inputs)
			requireNoDiagnostics(t, d)
			if !strings.Contains(progress, "already "+tt.status) {
				t.Errorf("missing repeat decision status in %q", progress)
			}
		})
	}
}

func TestWithdrawRequiresMoreThanReadAccess(t *testing.T) {
	f := newFixture(t,
		exchange{method: "GET", path: item, body: detailJSON("pending")},
		exchange{method: "POST", path: item + "/withdraw", status: 403, body: apiErrorJSON("forbidden")},
		exchange{method: "GET", path: item, body: detailJSON("pending")},
	)
	_, d := f.invoke("scion_rule_proposal_withdraw", map[string]any{"project_id": project, "proposal_id": first})
	requireDiagnostic(t, d, tfprotov6.DiagnosticSeverityError, "HTTP 403", "permissions", "pending instead of withdrawn")
}

func TestDecisionPreflightBoundaries(t *testing.T) {
	for _, tt := range []struct {
		name, status, digest, diagnostic string
		base                             any
		httpStatus                       int
	}{
		{"digest mismatch", "pending", "sha256:" + strings.Repeat("a", 64), "does not match", nil, 0},
		{"base revision mismatch", "pending", digest, "does not match", 8, 0},
		{"unknown revision at invocation", "", digest, "must be known before contacting the Hub", tftypes.UnknownValue, 0},
		{"expired", "expired", digest, "expired; approve requires pending", nil, 0},
		{"different terminal decision", "rejected", digest, "rejected; approve requires pending", nil, 0},
		{"gate revoked or item masked", "not_found", digest, "hub.rule_proposals", nil, 404},
		{"credential not accepted", "unauthorized", digest, "HTTP 401", nil, 401},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var stepped []exchange
			switch {
			case tt.httpStatus != 0:
				stepped = append(stepped, exchange{method: "GET", path: item, status: tt.httpStatus, body: apiErrorJSON(tt.status)})
			case tt.status != "":
				stepped = append(stepped, exchange{method: "GET", path: item, body: detailJSON(tt.status)})
			}
			f := newFixture(t, stepped...)
			_, d := f.invoke("scion_rule_proposal_approve", map[string]any{
				"project_id": project, "proposal_id": first, "content_digest": tt.digest, "base_revision": tt.base,
			})
			requireDiagnostic(t, d, tfprotov6.DiagnosticSeverityError, tt.diagnostic)
		})
	}
}

func TestDecisionReadBackNeverWritesAgain(t *testing.T) {
	for _, tt := range []struct {
		name        string
		write, read exchange
		severity    tfprotov6.DiagnosticSeverity
		snippets    []string
	}{
		{
			name:  "commit before lost response",
			write: exchange{status: -1}, read: exchange{body: detailJSON("approved")},
			severity: tfprotov6.DiagnosticSeverityWarning, snippets: []string{"read-back observed approved", "did not confirm who decided it"},
		},
		{
			name:  "decision raced with another approval",
			write: exchange{status: 409, body: apiErrorJSON("proposal_not_pending")}, read: exchange{body: detailJSON("approved")},
			severity: tfprotov6.DiagnosticSeverityWarning, snippets: []string{"read-back observed approved", "proposal_not_pending"},
		},
		{
			name:  "permission refused despite concurrent decision",
			write: exchange{status: 403, body: apiErrorJSON("forbidden")}, read: exchange{body: detailJSON("approved")},
			severity: tfprotov6.DiagnosticSeverityError, snippets: []string{"HTTP 403", "does not establish that this request made it"},
		},
		{
			name:  "gate revoked before read-back",
			write: exchange{body: detailJSON("approved")}, read: exchange{status: 404, body: apiErrorJSON("not_found")},
			severity: tfprotov6.DiagnosticSeverityWarning, snippets: []string{"acknowledged approve", "read-back failed", "hub.rule_proposals"},
		},
		{
			name:  "read-back disagrees with acknowledgement",
			write: exchange{body: detailJSON("approved")}, read: exchange{body: detailJSON("pending")},
			severity: tfprotov6.DiagnosticSeverityError, snippets: []string{"read-back contradicted", "pending instead of approved"},
		},
		{
			name:  "success status hides API error",
			write: exchange{body: apiErrorJSON("proposal_stale")}, read: exchange{body: detailJSON("stale")},
			severity: tfprotov6.DiagnosticSeverityError, snippets: []string{"response contains a Hub error", "stale instead of approved"},
		},
		{
			name:  "transient server failure did not decide proposal",
			write: exchange{status: 503, body: apiErrorJSON("unavailable")}, read: exchange{body: detailJSON("pending")},
			severity: tfprotov6.DiagnosticSeverityError, snippets: []string{"HTTP 503", "pending instead of approved"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.write.method, tt.write.path = "POST", item+"/approve"
			tt.write.requestBody = map[string]any{"contentDigest": digest, "baseRevision": float64(7)}
			tt.read.method, tt.read.path = "GET", item
			f := newFixture(t, exchange{method: "GET", path: item, body: detailJSON("pending")}, tt.write, tt.read)
			_, d := f.invoke("scion_rule_proposal_approve", map[string]any{
				"project_id": project, "proposal_id": first, "content_digest": digest,
			})
			requireDiagnostic(t, d, tt.severity, append(tt.snippets, "did not repeat the request")...)
		})
	}
}

func detailJSON(status string) string {
	return fmt.Sprintf(`{"proposal":%s}`, proposalJSON(first, status))
}

func (testProvider) Actions(context.Context) []func() action.Action {
	return []func() action.Action{NewApprove, NewReject, NewWithdraw}
}

func (f fixture) invoke(name string, inputs map[string]any) (string, []*tfprotov6.Diagnostic) {
	f.t.Helper()
	stream, err := f.server.(tfprotov6.ActionServer).InvokeAction(f.t.Context(), &tfprotov6.InvokeActionRequest{
		ActionType: name,
		Config:     config(f.t, f.schemas.ActionSchemas[name].Schema, inputs),
	})
	if err != nil {
		f.t.Fatal(err)
	}
	var messages strings.Builder
	var completed bool
	var diagnostics []*tfprotov6.Diagnostic
	for event := range stream.Events {
		switch event := event.Type.(type) {
		case tfprotov6.ProgressInvokeActionEventType:
			messages.WriteString(event.Message)
		case tfprotov6.CompletedInvokeActionEventType:
			completed = true
			diagnostics = event.Diagnostics
		default:
			f.t.Errorf("unexpected action event type %T", event)
		}
	}
	if !completed {
		f.t.Fatal("no action completion event")
	}
	checkNoPrivateOutput(f.t, messages.String())
	for _, diagnostic := range diagnostics {
		checkNoPrivateOutput(f.t, diagnostic.Summary+" "+diagnostic.Detail)
	}
	return messages.String(), diagnostics
}
