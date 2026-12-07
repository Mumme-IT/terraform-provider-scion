package triggeraction

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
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
	fixture := &scriptedHub{
		steps: []clientStep{
			{call: "read", result: active},
			{call: "pause", result: paused},
			{call: "read", result: paused},
		},
	}

	progress, diagnostics := invoke(t, NewPause(), fixture.start(t), map[string]any{
		"project_id": strings.ToUpper(testProjectID),
		"trigger_id": strings.ToUpper(testTriggerID),
	})

	if diagnostics.HasError() || len(progress) != 1 || !strings.Contains(progress[0], "active to paused") {
		t.Fatalf("want confirmed active to paused, got progress %v and diagnostics %v", progress, diagnostics)
	}
	fixture.checkCalls(t, "read", "pause", "read")
}

func TestPauseRejectsInvalidUUIDBeforeContactingHub(t *testing.T) {
	target := NewPause()
	values := map[string]any{"project_id": "project-name"}
	var validation action.ValidateConfigResponse
	target.(action.ActionWithValidateConfig).ValidateConfig(t.Context(), action.ValidateConfigRequest{
		Config: actionConfig(t, target, values),
	}, &validation)
	assertError(t, nil, validation.Diagnostics, "Invalid Scion UUID")

	fixture := &scriptedHub{}
	progress, diagnostics := invoke(t, target, fixture.start(t), values)
	assertError(t, progress, diagnostics, "Invalid Scion UUID")
	fixture.checkCalls(t)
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

			fixture := &scriptedHub{}
			progress, diagnostics := invoke(t, target, fixture.start(t), values)
			assertError(t, progress, diagnostics, "requires confirmation")
			fixture.checkCalls(t)
		})
	}
}

func TestResumeReportsSourcePauseAndAllowsHubReauthorization(t *testing.T) {
	active := triggerResult("active", "", 4)
	fixture := &scriptedHub{steps: []clientStep{
		{call: "read", result: triggerResult("paused", "source_deleted", 3)},
		{call: "resume", result: active},
		{call: "read", result: active},
	}}
	progress, diagnostics := invoke(t, NewResume(), fixture.start(t), map[string]any{"confirm": true})
	if diagnostics.HasError() || len(progress) != 1 || !strings.Contains(progress[0], "paused (source_deleted) to active") {
		t.Fatalf("want confirmed resume from source pause, got progress %v and diagnostics %v", progress, diagnostics)
	}
	fixture.checkCalls(t, "read", "resume", "read")
}

func TestPauseChecksIdentityAndStartingStatusBeforeWriting(t *testing.T) {
	wrongProject := triggerResult("active", "", 3)
	wrongProject.Trigger.ProjectID = otherID
	wrongTrigger := triggerResult("active", "", 3)
	wrongTrigger.Trigger.ID = otherID
	mismatchedETag := triggerResult("active", "", 3)
	mismatchedETag.ETag = `"4"`
	missingRevision := triggerResult("active", "", 3)
	missingRevision.Trigger.AuthorizationRevision = nil
	tests := []struct {
		name   string
		result fixtureResponse
		detail string
	}{
		{name: "different project", result: wrongProject, detail: "did not identify the requested project and trigger"},
		{name: "different trigger", result: wrongTrigger, detail: "did not identify the requested project and trigger"},
		{name: "already paused", result: triggerResult("paused", "source_deleted", 3), detail: "paused (source_deleted); pause requires active"},
		{name: "forbidden", result: fixtureResponse{StatusCode: 403}, detail: "HTTP 403"},
		{name: "unknown status", result: triggerResult("new status", "", 3), detail: "unsupported trigger status"},
		{name: "unknown reason", result: triggerResult("paused", "new reason", 3), detail: "unsupported trigger status reason"},
		{name: "mismatched ETag", result: mismatchedETag, detail: "did not contain an ETag matching its revision"},
		{name: "missing revision", result: missingRevision, detail: "did not contain a valid authorization revision"},
		{
			name:   "unexpected body type",
			result: fixtureResponse{StatusCode: 200, ETag: `"3"`, Body: `"fixture-body-secret"`},
			detail: "no usable Hub response",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := &scriptedHub{steps: []clientStep{{call: "read", result: tt.result}}}
			progress, diagnostics := invoke(t, NewPause(), fixture.start(t), nil)
			assertError(t, progress, diagnostics, tt.detail, "No status request was sent")
			fixture.checkCalls(t, "read")
		})
	}
}

func TestTransitionFailuresNeverSendASecondWrite(t *testing.T) {
	ack := triggerResult("paused", "", 3)
	badETag := ack
	badETag.ETag = `"4"`
	weakReadBack := ack
	weakReadBack.ETag = `W/"3"`
	mixedEnvelope := ack
	mixedEnvelope.Body = fmt.Sprintf(`{"id":%q,"projectId":%q,"status":"paused","authorizationRevision":3,"error":{"message":"fixture-body-secret"}}`, testTriggerID, testProjectID)
	wrongIdentity := ack
	wrongIdentity.Trigger.ID = otherID
	wrongStatus := triggerResult("active", "", 3)
	const unknownOutcome = "This does not establish whether the request changed it"
	tests := []struct {
		name     string
		write    clientStep
		readback fixtureResponse
		want     []string
	}{
		{
			name:     "lost response, desired state observed",
			write:    clientStep{dropResponse: true},
			readback: ack,
			want:     []string{"Read-back observed paused", unknownOutcome},
		},
		{
			name:     "lost response, original state observed",
			write:    clientStep{result: fixtureResponse{StatusCode: 502, RequestID: "req-proxy-123"}},
			readback: triggerResult("active", "", 3),
			want:     []string{"HTTP 502", "req-proxy-123", "Read-back observed active", unknownOutcome},
		},
		{
			name:     "validation race",
			write:    clientStep{result: fixtureResponse{StatusCode: 400, ErrorCode: "validation_error"}},
			readback: ack,
			want:     []string{"HTTP 400 (validation_error)", unknownOutcome},
		},
		{
			name:     "server revision race",
			write:    clientStep{result: fixtureResponse{StatusCode: 409, ErrorCode: "revision_conflict"}},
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
			name:     "trigger mixed with an error envelope",
			write:    clientStep{result: mixedEnvelope},
			readback: ack,
			want:     []string{"no usable Hub response", unknownOutcome},
		},
		{
			name:     "positive acknowledgement, weak read ETag",
			write:    clientStep{result: ack},
			readback: weakReadBack,
			want:     []string{"acknowledged the transition", "Read-back did not verify", "did not contain an ETag matching its revision"},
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
			readback: fixtureResponse{StatusCode: 403},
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
			fixture := &scriptedHub{steps: []clientStep{
				{call: "read", result: triggerResult("active", "", 3)},
				write,
				{call: "read", result: tt.readback},
			}}
			progress, diagnostics := invoke(t, NewPause(), fixture.start(t), nil)
			assertError(t, progress, diagnostics, append(tt.want, "did not repeat the request")...)
			fixture.checkCalls(t, "read", "pause", "read")
		})
	}
}

func TestProposalAndSourceRefusalDoNotReportSuccess(t *testing.T) {
	tests := []struct {
		name   string
		result fixtureResponse
		detail string
	}{
		{name: "proposal", result: fixtureResponse{StatusCode: 202, Body: `{"id":"fixture-body-secret"}`}, detail: "An accepted proposal does not confirm a trigger transition"},
		{name: "repository", result: fixtureResponse{StatusCode: 409, ErrorCode: "repo_not_accessible"}, detail: "HTTP 409 (repo_not_accessible)"},
		{name: "GitHub association", result: fixtureResponse{StatusCode: 409, ErrorCode: "github_not_associated"}, detail: "HTTP 409 (github_not_associated)"},
		{name: "quota", result: fixtureResponse{StatusCode: 409, ErrorCode: "limit_exceeded"}, detail: "HTTP 409 (limit_exceeded)"},
		{name: "feature gate", result: fixtureResponse{StatusCode: 400, ErrorCode: "experiment_disabled"}, detail: "HTTP 400 (experiment_disabled)"},
		{
			name:   "rate limit",
			result: fixtureResponse{StatusCode: http.StatusTooManyRequests, RetryAfter: "7", RequestID: fixtureToken},
			detail: "HTTP 429 [Retry-After: 7s]",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := &scriptedHub{steps: []clientStep{
				{call: "read", result: triggerResult("paused", "source_deleted", 3)},
				{call: "resume", result: tt.result},
			}}
			progress, diagnostics := invoke(t, NewResume(), fixture.start(t), map[string]any{"confirm": true})
			assertError(t, progress, diagnostics, tt.detail, "was paused (source_deleted) before the request")
			fixture.checkCalls(t, "read", "resume")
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
	for _, private := range []string{"fixture-body-secret", fixtureToken} {
		if strings.Contains(text, private) {
			t.Error("diagnostics expose unsafe upstream data")
		}
	}
}

func invoke(t *testing.T, target action.Action, client *hub.Client, configValues map[string]any) ([]string, diag.Diagnostics) {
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
