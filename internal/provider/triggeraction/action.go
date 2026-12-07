// Package triggeraction implements explicit Terraform actions for trigger status changes.
package triggeraction

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	pause  = "pause"
	resume = "resume"
	active = "active"
	paused = "paused"
)

type triggerResponse struct {
	hub.Response
	trigger     triggerSnapshot
	apiError    *hub.APIError
	exchangeErr error
}

// triggerSnapshot decodes only the fields needed to verify the transition.
type triggerSnapshot struct {
	ID                    string    `json:"id"`
	ProjectID             string    `json:"projectId"`
	Status                string    `json:"status"`
	StatusReason          string    `json:"statusReason"`
	AuthorizationRevision *int64    `json:"authorizationRevision"`
	ErrorEnvelope         *struct{} `json:"error"` // Reject error objects without retaining any fields.
}

// NewPause returns the action that pauses an active trigger.
func NewPause() action.Action {
	return &triggerAction{transition: pause, from: active, to: paused}
}

// NewResume returns the action that resumes a paused trigger.
func NewResume() action.Action {
	return &triggerAction{transition: resume, from: paused, to: active}
}

type triggerAction struct {
	transition string
	from       string
	to         string
	client     *hub.Client
}

var (
	_ action.ActionWithConfigure      = (*triggerAction)(nil)
	_ action.ActionWithValidateConfig = (*triggerAction)(nil)

	uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
)

func (a *triggerAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_trigger_" + a.transition
}

func (a *triggerAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: fmt.Sprintf("Changes a Scion trigger from %s to %s on explicit invocation. Run a separate refresh to update resource state.", a.from, a.to),
		Attributes: map[string]schema.Attribute{
			"project_id": schema.StringAttribute{Required: true, Description: "Project UUID."},
			"trigger_id": schema.StringAttribute{Required: true, Description: "Trigger UUID in that project."},
		},
	}
	if a.transition == resume {
		resp.Schema.Attributes["confirm"] = schema.BoolAttribute{
			Required:    true,
			Description: "Set to true to explicitly allow the trigger to start processing matching events again.",
		}
	}
}

func (a *triggerAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.client = nil
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*hub.Client)
	if !ok || client == nil {
		resp.Diagnostics.AddError("Scion trigger action configuration failed", "The provider did not supply a Hub client.")
		return
	}
	a.client = client
}

func (a *triggerAction) ValidateConfig(ctx context.Context, req action.ValidateConfigRequest, resp *action.ValidateConfigResponse) {
	a.readConfig(ctx, req.Config, true, &resp.Diagnostics)
}

func (a *triggerAction) readConfig(ctx context.Context, config tfsdk.Config, allowUnknown bool, diags *diag.Diagnostics) (projectID, triggerID string) {
	projectID = readUUID(ctx, config, "project_id", allowUnknown, diags)
	triggerID = readUUID(ctx, config, "trigger_id", allowUnknown, diags)
	if a.transition == resume {
		attribute := path.Root("confirm")
		var confirm types.Bool
		diags.Append(config.GetAttribute(ctx, attribute, &confirm)...)
		if !diags.HasError() && !confirm.ValueBool() && !(allowUnknown && confirm.IsUnknown()) {
			diags.AddAttributeError(attribute, "Trigger resume requires confirmation", "Set confirm = true to allow the trigger to resume.")
		}
	}
	return projectID, triggerID
}

func readUUID(ctx context.Context, config tfsdk.Config, name string, allowUnknown bool, diags *diag.Diagnostics) string {
	attribute := path.Root(name)
	var value types.String
	conversion := config.GetAttribute(ctx, attribute, &value)
	diags.Append(conversion...)
	if conversion.HasError() || (allowUnknown && value.IsUnknown()) {
		return ""
	}
	id := strings.ToLower(value.ValueString())
	if !uuidPattern.MatchString(id) {
		diags.AddAttributeError(attribute, "Invalid Scion UUID", "Supply a UUID in hyphenated form.")
	}
	return id
}

func (a *triggerAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	projectID, triggerID := a.readConfig(ctx, req.Config, false, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if a.client == nil {
		resp.Diagnostics.AddError("Scion trigger action is not configured", "Configure the Scion provider before invoking this action.")
		return
	}

	identity := "Trigger " + projectID + "/" + triggerID
	before, err := a.readSnapshot(ctx, projectID, triggerID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify Scion trigger before transition", fmt.Sprintf("%s: %s. No status request was sent.", identity, err))
		return
	}
	if before.Status != a.from {
		resp.Diagnostics.AddError("Unexpected Scion trigger status", fmt.Sprintf("%s is %s; %s requires %s. No status request was sent.", identity, before.state(), a.transition, a.from))
		return
	}
	if ctx.Err() != nil {
		resp.Diagnostics.AddError("Scion trigger action canceled", identity+": no status request was sent.")
		return
	}

	// Transition routes take no body or client-side revision precondition.
	result := a.request(ctx, http.MethodPost, append(itemPath(projectID, triggerID), a.transition))
	if explanation := result.rejection(); explanation != "" {
		resp.Diagnostics.AddError("Scion trigger transition refused", fmt.Sprintf("%s was %s before the request%s. %s", identity, before.state(), result.requestReference(), explanation))
		return
	}

	acknowledged, err := result.snapshot(projectID, triggerID)
	if err == nil && (acknowledged.Status != a.to || acknowledged.StatusReason != "") {
		err = fmt.Errorf("the write response reported %s instead of %s with no status reason", acknowledged.state(), a.to)
	}

	observation := "No read-back was possible because invocation was canceled."
	if ctx.Err() == nil {
		current, readErr := a.readSnapshot(ctx, projectID, triggerID)
		switch {
		case readErr != nil:
			observation = fmt.Sprintf("Read-back did not verify the trigger: %s.", readErr)
		case err != nil:
			observation = fmt.Sprintf("Read-back observed %s. This does not establish whether the request changed it.", current.state())
		case current.Status != a.to || current.StatusReason != "" || *current.AuthorizationRevision != *acknowledged.AuthorizationRevision:
			observation = fmt.Sprintf("Read-back observed %s at revision %d; the write response reported %s at revision %d.", current.state(), *current.AuthorizationRevision, acknowledged.state(), *acknowledged.AuthorizationRevision)
		default:
			if resp.SendProgress != nil {
				resp.SendProgress(action.InvokeProgressEvent{Message: fmt.Sprintf("%s: %s to %s. Run a separate refresh to update resource state.", identity, before.state(), current.state())})
			}
			return
		}
	}

	writeOutcome := "The Hub acknowledged the transition."
	if err != nil {
		writeOutcome = fmt.Sprintf("The write response did not confirm the requested transition: %s%s.", err, result.requestReference())
	}
	resp.Diagnostics.AddError("Scion trigger transition not verified", fmt.Sprintf("%s was %s before the request. %s %s The provider did not repeat the request. Verify the current trigger before invoking another action.", identity, before.state(), writeOutcome, observation))
}

func itemPath(projectID, triggerID string) []string {
	return []string{"projects", projectID, "triggers", triggerID}
}

func (a *triggerAction) request(ctx context.Context, method string, segments []string) triggerResponse {
	var result triggerResponse
	result.Response, result.exchangeErr = a.client.Do(ctx, hub.Request{Method: method, Segments: segments}, &result.trigger)
	errors.As(result.exchangeErr, &result.apiError)
	return result
}

func (a *triggerAction) readSnapshot(ctx context.Context, projectID, triggerID string) (triggerSnapshot, error) {
	result := a.request(ctx, http.MethodGet, itemPath(projectID, triggerID))
	snapshot, err := result.snapshot(projectID, triggerID)
	if reference := result.requestReference(); err != nil && reference != "" {
		return triggerSnapshot{}, fmt.Errorf("%w%s", err, reference)
	}
	return snapshot, err
}

func (r triggerResponse) snapshot(projectID, triggerID string) (triggerSnapshot, error) {
	s := r.trigger
	switch {
	case r.StatusCode != 0 && r.StatusCode != http.StatusOK:
		return triggerSnapshot{}, errors.New(r.failure())
	case r.StatusCode == 0 || r.exchangeErr != nil || s.ErrorEnvelope != nil:
		return triggerSnapshot{}, errors.New("no usable Hub response")
	case !strings.EqualFold(s.ProjectID, projectID) || !strings.EqualFold(s.ID, triggerID):
		return triggerSnapshot{}, errors.New("the response did not identify the requested project and trigger")
	case s.Status != active && s.Status != paused:
		return triggerSnapshot{}, errors.New("the response contained an unsupported trigger status")
	case s.Status == active && s.StatusReason != "":
		return triggerSnapshot{}, errors.New("the response contained an inconsistent trigger status reason")
	case s.StatusReason != "" && s.StatusReason != "creator_deleted" && s.StatusReason != "target_deleted" && s.StatusReason != "source_deleted":
		return triggerSnapshot{}, errors.New("the response contained an unsupported trigger status reason")
	case s.AuthorizationRevision == nil || *s.AuthorizationRevision < 0:
		return triggerSnapshot{}, errors.New("the response did not contain a valid authorization revision")
	case r.ETag == nil || *r.ETag != *s.AuthorizationRevision:
		return triggerSnapshot{}, errors.New("the response did not contain an ETag matching its revision")
	default:
		return s, nil
	}
}

func (s triggerSnapshot) state() string {
	if s.StatusReason == "" {
		return s.Status
	}
	return fmt.Sprintf("%s (%s)", s.Status, s.StatusReason)
}

// rejection reports statuses that do not need a read-back to diagnose refusal.
// A generic validation error can indicate a status race, so it remains ambiguous.
func (r triggerResponse) rejection() string {
	code := r.errorCode()
	switch {
	case r.StatusCode == http.StatusAccepted:
		return "The Hub returned HTTP 202. An accepted proposal does not confirm a trigger transition."
	case r.StatusCode == http.StatusUnauthorized || r.StatusCode == http.StatusForbidden:
		return r.failure() + ". Check the credential and project permissions."
	case r.StatusCode == http.StatusTooManyRequests:
		return r.failure() + ". The Hub rate limit prevented this request."
	case r.StatusCode == http.StatusConflict && code == "repo_not_accessible":
		return r.failure() + ". Check that the trigger repository is accessible in the project."
	case r.StatusCode == http.StatusConflict && code == "github_not_associated":
		return r.failure() + ". Check the project's GitHub association."
	case r.StatusCode == http.StatusConflict && code == "limit_exceeded":
		return r.failure() + ". Check the active-trigger limits for the source."
	case r.StatusCode == http.StatusBadRequest && code == "experiment_disabled":
		return r.failure() + ". The Hub experiment required for this request is disabled."
	default:
		return ""
	}
}

func (r triggerResponse) errorCode() string {
	if r.apiError == nil {
		return ""
	}
	return r.apiError.Code
}

func (r triggerResponse) failure() string {
	status := fmt.Sprintf("Hub returned HTTP %d", r.StatusCode)
	switch code := r.errorCode(); code {
	case "validation_error", "revision_conflict", "repo_not_accessible", "github_not_associated", "experiment_disabled", "limit_exceeded", "not_found":
		status += " (" + code + ")"
	}
	if r.apiError != nil && r.apiError.RetryAfter != nil {
		status += " [Retry-After: " + r.apiError.RetryAfter.String() + "]"
	}
	return status
}

func (r triggerResponse) requestReference() string {
	if r.RequestID == "" {
		return ""
	}
	return " [request ID " + r.RequestID + "]"
}
