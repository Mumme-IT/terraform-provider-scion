package triggeraction

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const (
	testProjectID = "9cd51e95-7ac7-448d-9861-01f7f71e0158"
	testTriggerID = "a22cded0-92e2-427a-a047-d5e8a4c26d08"
	otherID       = "7e84ea93-7c4c-4010-9cc2-4c0a53865462"
)

func TestPauseInvokesOneScopedTransition(t *testing.T) {
	active := triggerResult("active", "", 0)
	paused := triggerResult("paused", "", 0)
	client := &scriptedClient{
		steps: []clientStep{
			{call: "read", result: active},
			{call: "pause", result: paused},
			{call: "read", result: paused},
		},
	}

	progress, diagnostics := invoke(t, NewPause(), client, nil)

	if diagnostics.HasError() || len(progress) != 1 || !strings.Contains(progress[0], "active to paused") {
		t.Fatalf("want confirmed active to paused, got progress %v and diagnostics %v", progress, diagnostics)
	}
	client.checkCalls(t, "read", "pause", "read")
}

func TestResumeRequiresExplicitConfirmation(t *testing.T) {
	tests := []struct {
		name        string
		value       any
		validConfig bool
	}{
		{name: "false", value: false},
		{name: "null", value: nil},
		{name: "unknown", value: tftypes.UnknownValue, validConfig: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := NewResume()
			values := map[string]any{"confirm": tt.value}
			var validation action.ValidateConfigResponse
			target.(action.ActionWithValidateConfig).ValidateConfig(t.Context(), action.ValidateConfigRequest{
				Config: actionConfig(t, target, values),
			}, &validation)
			if validation.Diagnostics.HasError() == tt.validConfig {
				t.Fatalf("unexpected validation diagnostics: %v", validation.Diagnostics)
			}

			client := &scriptedClient{}
			progress, diagnostics := invoke(t, target, client, values)
			assertError(t, progress, diagnostics, "requires confirmation")
			client.checkCalls(t)
		})
	}
}

func TestResumeReportsSourcePauseAndAllowsHubReauthorization(t *testing.T) {
	active := triggerResult("active", "", 4)
	client := &scriptedClient{steps: []clientStep{
		{call: "read", result: triggerResult("paused", "source_deleted", 3)},
		{call: "resume", result: active},
		{call: "read", result: active},
	}}
	progress, diagnostics := invoke(t, NewResume(), client, map[string]any{"confirm": true})
	if diagnostics.HasError() || len(progress) != 1 || !strings.Contains(progress[0], "paused (source_deleted) to active") {
		t.Fatalf("want confirmed resume from source pause, got progress %v and diagnostics %v", progress, diagnostics)
	}
	client.checkCalls(t, "read", "resume", "read")
}

func TestPauseChecksIdentityAndStartingStatusBeforeWriting(t *testing.T) {
	wrongProject := triggerResult("active", "", 3)
	wrongProject.Trigger.ProjectID = otherID
	wrongTrigger := triggerResult("active", "", 3)
	wrongTrigger.Trigger.ID = otherID
	tests := []struct {
		name   string
		result Result
		detail string
	}{
		{name: "different project", result: wrongProject, detail: "did not identify the requested project and trigger"},
		{name: "different trigger", result: wrongTrigger, detail: "did not identify the requested project and trigger"},
		{name: "already paused", result: triggerResult("paused", "source_deleted", 3), detail: "paused (source_deleted); pause requires active"},
		{name: "forbidden", result: Result{StatusCode: 403}, detail: "HTTP 403"},
		{name: "unknown status", result: triggerResult("new status", "", 3), detail: "unsupported trigger status"},
		{name: "unknown reason", result: triggerResult("paused", "new reason", 3), detail: "unsupported trigger status reason"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &scriptedClient{steps: []clientStep{{call: "read", result: tt.result}}}
			progress, diagnostics := invoke(t, NewPause(), client, nil)
			assertError(t, progress, diagnostics, tt.detail, "No status request was sent")
			client.checkCalls(t, "read")
		})
	}
}

func TestTransitionFailuresNeverSendASecondWrite(t *testing.T) {
	ack := triggerResult("paused", "", 3)
	badETag := ack
	badETag.ETag = `"4"`
	wrongIdentity := ack
	wrongIdentity.Trigger.ID = otherID
	wrongStatus := triggerResult("active", "", 3)
	const unknownOutcome = "This does not establish whether the request changed it"
	tests := []struct {
		name     string
		write    clientStep
		readback Result
		want     []string
	}{
		{
			name:     "lost response, desired state observed",
			write:    clientStep{err: errors.New("private upstream error")},
			readback: ack,
			want:     []string{"Read-back observed paused", unknownOutcome},
		},
		{
			name:     "lost response, original state observed",
			write:    clientStep{result: Result{StatusCode: 502, RequestID: "req-proxy-123"}},
			readback: triggerResult("active", "", 3),
			want:     []string{"HTTP 502", "req-proxy-123", "Read-back observed active", unknownOutcome},
		},
		{
			name:     "validation race",
			write:    clientStep{result: Result{StatusCode: 400, ErrorCode: "validation_error"}},
			readback: ack,
			want:     []string{"HTTP 400 (validation_error)", unknownOutcome},
		},
		{
			name:     "server revision race",
			write:    clientStep{result: Result{StatusCode: 409, ErrorCode: "revision_conflict"}},
			readback: ack,
			want:     []string{"HTTP 409 (revision_conflict)", unknownOutcome},
		},
		{
			name:     "mismatched ETag",
			write:    clientStep{result: badETag},
			readback: ack,
			want:     []string{"did not contain an ETag matching its revision", unknownOutcome},
		},
		{
			name:     "unexpected write identity",
			write:    clientStep{result: wrongIdentity},
			readback: ack,
			want:     []string{"did not identify the requested project and trigger", unknownOutcome},
		},
		{
			name:     "unexpected write status",
			write:    clientStep{result: wrongStatus},
			readback: ack,
			want:     []string{"write response reported active instead of paused", unknownOutcome},
		},
		{
			name:     "positive acknowledgement, read forbidden",
			write:    clientStep{result: ack},
			readback: Result{StatusCode: 403},
			want:     []string{"acknowledged the transition", "Read-back did not verify", "HTTP 403"},
		},
		{
			name:     "positive acknowledgement, wrong read identity",
			write:    clientStep{result: ack},
			readback: wrongIdentity,
			want:     []string{"acknowledged the transition", "Read-back did not verify", "did not identify the requested project and trigger"},
		},
		{
			name:     "positive acknowledgement, concurrent change observed",
			write:    clientStep{result: ack},
			readback: triggerResult("paused", "source_deleted", 4),
			want:     []string{"acknowledged the transition", "paused (source_deleted) at revision 4", "paused at revision 3"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			write := tt.write
			write.call = "pause"
			client := &scriptedClient{steps: []clientStep{
				{call: "read", result: triggerResult("active", "", 3)},
				write,
				{call: "read", result: tt.readback},
			}}
			progress, diagnostics := invoke(t, NewPause(), client, nil)
			assertError(t, progress, diagnostics, append(tt.want, "did not repeat the request")...)
			client.checkCalls(t, "read", "pause", "read")
		})
	}
}

func TestProposalAndSourceRefusalDoNotReportSuccess(t *testing.T) {
	tests := []struct {
		name   string
		result Result
		detail string
	}{
		{name: "proposal", result: Result{StatusCode: 202}, detail: "An accepted proposal does not confirm a trigger transition"},
		{name: "repository", result: Result{StatusCode: 409, ErrorCode: "repo_not_accessible"}, detail: "HTTP 409 (repo_not_accessible)"},
		{name: "GitHub association", result: Result{StatusCode: 409, ErrorCode: "github_not_associated"}, detail: "HTTP 409 (github_not_associated)"},
		{name: "quota", result: Result{StatusCode: 409, ErrorCode: "limit_exceeded"}, detail: "HTTP 409 (limit_exceeded)"},
		{name: "feature gate", result: Result{StatusCode: 400, ErrorCode: "experiment_disabled"}, detail: "HTTP 400 (experiment_disabled)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &scriptedClient{steps: []clientStep{
				{call: "read", result: triggerResult("paused", "source_deleted", 3)},
				{call: "resume", result: tt.result},
			}}
			progress, diagnostics := invoke(t, NewResume(), client, map[string]any{"confirm": true})
			assertError(t, progress, diagnostics, tt.detail, "was paused (source_deleted) before the request")
			client.checkCalls(t, "read", "resume")
		})
	}
}

func assertError(t *testing.T, progress []string, diagnostics diag.Diagnostics, expected ...string) {
	t.Helper()
	if len(progress) != 0 || !diagnostics.HasError() {
		t.Fatalf("want error without success progress, got progress %v and diagnostics %v", progress, diagnostics)
	}
	text := fmt.Sprint(diagnostics)
	for _, fragment := range expected {
		if !strings.Contains(text, fragment) {
			t.Errorf("diagnostics %q do not contain %q", text, fragment)
		}
	}
	if strings.Contains(text, "private upstream error") {
		t.Errorf("diagnostics expose an unsafe upstream error: %v", diagnostics)
	}
}

func triggerResult(status, reason string, revision int) Result {
	return Result{
		StatusCode: 200,
		ETag:       fmt.Sprintf("%q", fmt.Sprint(revision)),
		Trigger: Snapshot{
			ProjectID:             testProjectID,
			ID:                    testTriggerID,
			Status:                status,
			StatusReason:          reason,
			AuthorizationRevision: &revision,
		},
	}
}

type clientStep struct {
	call   string
	result Result
	err    error
}

type scriptedClient struct {
	steps []clientStep
	calls []string
}

func (c *scriptedClient) ReadTrigger(_ context.Context, projectID, triggerID string) (Result, error) {
	return c.next("read", projectID, triggerID)
}

func (c *scriptedClient) TransitionTrigger(_ context.Context, projectID, triggerID string, transition Transition) (Result, error) {
	return c.next(string(transition), projectID, triggerID)
}

func (c *scriptedClient) next(call, projectID, triggerID string) (Result, error) {
	called := call
	if projectID != testProjectID || triggerID != testTriggerID {
		called += " with wrong identity"
	}
	c.calls = append(c.calls, called)
	if len(c.steps) == 0 || c.steps[0].call != call {
		return Result{}, errors.New("unexpected request")
	}
	step := c.steps[0]
	c.steps = c.steps[1:]
	return step.result, step.err
}

func (c *scriptedClient) checkCalls(t *testing.T, want ...string) {
	t.Helper()
	if !slices.Equal(c.calls, want) || len(c.steps) != 0 {
		t.Fatalf("client calls %v, want %v; %d steps remain", c.calls, want, len(c.steps))
	}
}

func invoke(t *testing.T, target action.Action, client Client, configValues map[string]any) ([]string, diag.Diagnostics) {
	t.Helper()
	ctx := t.Context()
	config := actionConfig(t, target, configValues)
	var configured action.ConfigureResponse
	target.(action.ActionWithConfigure).Configure(ctx, action.ConfigureRequest{ProviderData: client}, &configured)
	if configured.Diagnostics.HasError() {
		t.Fatalf("configure diagnostics: %v", configured.Diagnostics)
	}

	var progress []string
	response := action.InvokeResponse{SendProgress: func(event action.InvokeProgressEvent) {
		progress = append(progress, event.Message)
	}}
	target.Invoke(ctx, action.InvokeRequest{Config: config}, &response)
	return progress, response.Diagnostics
}

func actionConfig(t *testing.T, target action.Action, overrides map[string]any) tfsdk.Config {
	t.Helper()
	var schema action.SchemaResponse
	target.Schema(t.Context(), action.SchemaRequest{}, &schema)
	rawType := schema.Schema.Type().TerraformType(t.Context()).(tftypes.Object)
	values := map[string]any{"project_id": testProjectID, "trigger_id": testTriggerID}
	for name, value := range overrides {
		values[name] = value
	}
	rawValues := make(map[string]tftypes.Value, len(rawType.AttributeTypes))
	for name, attributeType := range rawType.AttributeTypes {
		rawValues[name] = tftypes.NewValue(attributeType, values[name])
	}
	return tfsdk.Config{Schema: schema.Schema, Raw: tftypes.NewValue(rawType, rawValues)}
}
