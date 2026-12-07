// Package triggeraction implements explicit Terraform actions for trigger status changes.
package triggeraction

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Transition identifies one Hub status endpoint.
type Transition string

const (
	Pause  Transition = "pause"
	Resume Transition = "resume"

	active = "active"
	paused = "paused"
)

// Client is supplied through Terraform's ActionData for the configured provider instance.
type Client interface {
	ReadTrigger(ctx context.Context, projectID, triggerID string) (Result, error)

	// TransitionTrigger sends one bodyless POST without a revision precondition or retry.
	TransitionTrigger(ctx context.Context, projectID, triggerID string, transition Transition) (Result, error)
}

// Result preserves response metadata even if the body cannot be read or decoded.
// The client must report transport and decoding failures as errors. It must not
// treat an error envelope in a success response as a decoded trigger.
type Result struct {
	StatusCode int
	ErrorCode  string
	RequestID  string // Filtered by the Hub client.
	ETag       string
	Trigger    Snapshot
}

// Snapshot contains only the trigger identity and observed status fields.
type Snapshot struct {
	ID                    string `json:"id"`
	ProjectID             string `json:"projectId"`
	Status                string `json:"status"`
	StatusReason          string `json:"statusReason,omitempty"`
	AuthorizationRevision *int   `json:"authorizationRevision"`
}

// NewPause returns the action that pauses an active trigger.
func NewPause() action.Action {
	return &triggerAction{transition: Pause, from: active, to: paused}
}

// NewResume returns the action that resumes a paused trigger.
func NewResume() action.Action {
	return &triggerAction{transition: Resume, from: paused, to: active}
}

type triggerAction struct {
	transition Transition
	from       string
	to         string
	client     Client
}

var (
	_ action.ActionWithConfigure      = (*triggerAction)(nil)
	_ action.ActionWithValidateConfig = (*triggerAction)(nil)

	uuidPattern      = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

func (a *triggerAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_trigger_" + string(a.transition)
}

func (a *triggerAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: fmt.Sprintf("Changes a Scion trigger from %s to %s on explicit invocation. Run a separate refresh to update resource state.", a.from, a.to),
		Attributes: map[string]schema.Attribute{
			"project_id": schema.StringAttribute{Required: true, Description: "Project UUID."},
			"trigger_id": schema.StringAttribute{Required: true, Description: "Trigger UUID in that project."},
		},
	}
	if a.transition == Resume {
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
	client, ok := req.ProviderData.(Client)
	if !ok {
		resp.Diagnostics.AddError("Scion trigger action configuration failed", "The provider did not supply a trigger action client.")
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
	if a.transition == Resume {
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

	result, exchangeErr := a.client.TransitionTrigger(ctx, projectID, triggerID, a.transition)
	if explanation := result.rejection(); explanation != "" {
		resp.Diagnostics.AddError("Scion trigger transition refused", fmt.Sprintf("%s was %s before the request%s. %s", identity, before.state(), result.requestReference(), explanation))
		return
	}

	acknowledged, err := result.snapshot(projectID, triggerID, exchangeErr)
	if err == nil {
		switch {
		case result.ETag != strconv.Quote(strconv.Itoa(*acknowledged.AuthorizationRevision)):
			err = errors.New("the write response did not contain an ETag matching its revision")
		case acknowledged.Status != a.to || acknowledged.StatusReason != "":
			err = fmt.Errorf("the write response reported %s instead of %s with no status reason", acknowledged.state(), a.to)
		}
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

func (a *triggerAction) readSnapshot(ctx context.Context, projectID, triggerID string) (Snapshot, error) {
	result, err := a.client.ReadTrigger(ctx, projectID, triggerID)
	snapshot, err := result.snapshot(projectID, triggerID, err)
	if reference := result.requestReference(); err != nil && reference != "" {
		return Snapshot{}, fmt.Errorf("%w%s", err, reference)
	}
	return snapshot, err
}

func (r Result) snapshot(projectID, triggerID string, exchangeErr error) (Snapshot, error) {
	s := r.Trigger
	switch {
	case r.StatusCode != 0 && r.StatusCode != http.StatusOK:
		return Snapshot{}, errors.New(r.failure())
	case r.StatusCode == 0 || exchangeErr != nil || r.ErrorCode != "":
		return Snapshot{}, errors.New("no usable Hub response")
	case !strings.EqualFold(s.ProjectID, projectID) || !strings.EqualFold(s.ID, triggerID):
		return Snapshot{}, errors.New("the response did not identify the requested project and trigger")
	case s.Status != active && s.Status != paused:
		return Snapshot{}, errors.New("the response contained an unsupported trigger status")
	case s.Status == active && s.StatusReason != "":
		return Snapshot{}, errors.New("the response contained an inconsistent trigger status reason")
	case s.StatusReason != "" && s.StatusReason != "creator_deleted" && s.StatusReason != "target_deleted" && s.StatusReason != "source_deleted":
		return Snapshot{}, errors.New("the response contained an unsupported trigger status reason")
	case s.AuthorizationRevision == nil || *s.AuthorizationRevision < 0:
		return Snapshot{}, errors.New("the response did not contain a valid authorization revision")
	default:
		return s, nil
	}
}

func (s Snapshot) state() string {
	if s.StatusReason == "" {
		return s.Status
	}
	return fmt.Sprintf("%s (%s)", s.Status, s.StatusReason)
}

// rejection reports statuses that do not need a read-back to diagnose refusal.
// A generic validation error can indicate a status race, so it remains ambiguous.
func (r Result) rejection() string {
	switch {
	case r.StatusCode == http.StatusAccepted:
		return "The Hub returned HTTP 202. An accepted proposal does not confirm a trigger transition."
	case r.StatusCode == http.StatusUnauthorized || r.StatusCode == http.StatusForbidden:
		return r.failure() + ". Check the credential and project permissions."
	case r.StatusCode == http.StatusTooManyRequests:
		return r.failure() + ". The Hub rate limit prevented this request."
	case r.StatusCode == http.StatusConflict && r.ErrorCode == "repo_not_accessible":
		return r.failure() + ". Check that the trigger repository is accessible in the project."
	case r.StatusCode == http.StatusConflict && r.ErrorCode == "github_not_associated":
		return r.failure() + ". Check the project's GitHub association."
	case r.StatusCode == http.StatusConflict && r.ErrorCode == "limit_exceeded":
		return r.failure() + ". Check the active-trigger limits for the source."
	case r.StatusCode == http.StatusBadRequest && r.ErrorCode == "experiment_disabled":
		return r.failure() + ". The Hub experiment required for this request is disabled."
	default:
		return ""
	}
}

func (r Result) failure() string {
	status := fmt.Sprintf("Hub returned HTTP %d", r.StatusCode)
	switch r.ErrorCode {
	case "validation_error", "revision_conflict", "repo_not_accessible", "github_not_associated", "experiment_disabled", "limit_exceeded", "not_found":
		return fmt.Sprintf("%s (%s)", status, r.ErrorCode)
	default:
		return status
	}
}

func (r Result) requestReference() string {
	if !requestIDPattern.MatchString(r.RequestID) {
		return ""
	}
	return " [request ID " + r.RequestID + "]"
}
