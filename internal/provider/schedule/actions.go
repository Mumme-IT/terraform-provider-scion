package schedule

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func NewRunAction() action.Action    { return &scheduleAction{operation: "run"} }
func NewPauseAction() action.Action  { return &scheduleAction{operation: "pause"} }
func NewResumeAction() action.Action { return &scheduleAction{operation: "resume"} }

type scheduleAction struct {
	clientConfig
	operation string
}

var _ action.ActionWithConfigure = (*scheduleAction)(nil)

func (a *scheduleAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_schedule_" + a.operation
}

func (a *scheduleAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.configure(req.ProviderData, &resp.Diagnostics)
}

func (a *scheduleAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	description := map[string]string{
		"run":    "Requests a single manual run, even if the schedule is paused. Use schedule history to verify the result.",
		"pause":  "Pauses an active schedule. Does not cancel previously started work.",
		"resume": "Resumes a paused schedule. The Hub rechecks authorization before arming future work.",
	}
	resp.Schema = schema.Schema{
		Description: description[a.operation],
		Attributes: map[string]schema.Attribute{
			"project_id":  schema.StringAttribute{Required: true, Description: "Canonical UUID of the Hub project."},
			"schedule_id": schema.StringAttribute{Required: true, Description: "Canonical UUID of the schedule within the project."},
		},
	}
}

func (a *scheduleAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var config struct {
		Project types.String `tfsdk:"project_id"`
		ID      types.String `tfsdk:"schedule_id"`
	}
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	target := address{config.Project.ValueString(), config.ID.ValueString()}
	if !validUUID(target.project) {
		resp.Diagnostics.AddAttributeError(pathProject, "Invalid project UUID", "Use the canonical lowercase UUID.")
	}
	if !validUUID(target.id) {
		resp.Diagnostics.AddAttributeError(pathScheduleID, "Invalid schedule UUID", "Use the canonical lowercase UUID.")
	}
	if resp.Diagnostics.HasError() {
		return
	}
	item, err := getMetadata(ctx, a.client, target)
	if err != nil {
		addError(&resp.Diagnostics, "Cannot verify schedule before "+a.operation, target, err)
		return
	}
	if item.Status == "deleted" {
		addError(&resp.Diagnostics, "Cannot "+a.operation+" a deleted schedule", target, errors.New("no action was sent"))
		return
	}
	switch item.EventType {
	case "message", "dispatch_agent", "exec":
	default:
		addError(&resp.Diagnostics, "Cannot "+a.operation+" schedule", target,
			errors.New("the schedule uses an unknown event type; no action was sent"))
		return
	}
	if a.operation == "run" {
		a.run(ctx, target, item.EventType, resp)
		return
	}
	a.transition(ctx, target, item.Status, resp)
}

func (a *scheduleAction) transition(ctx context.Context, target address, status string, resp *action.InvokeResponse) {
	from, to := "active", "paused"
	if a.operation == "resume" {
		from, to = to, from
	}
	if status != from {
		addError(&resp.Diagnostics, "Schedule is not ready to "+a.operation, target,
			fmt.Errorf("expected %s, observed %s; no action was sent", from, status))
		return
	}
	req := hub.Request{Method: http.MethodPost, Segments: target.segments(a.operation)}
	var updated metadata
	reply, err := request(ctx, a.client, req, &updated, http.StatusOK)
	if err == nil {
		err = updated.check(target)
		if err == nil && updated.Status != to {
			err = errors.New("the Hub response did not confirm the requested transition")
		}
	}
	if err != nil {
		if uncertainWrite(reply, err) || reply.StatusCode == http.StatusConflict || reply.StatusCode == http.StatusNotFound {
			after, readErr := getMetadata(ctx, a.client, target)
			if readErr != nil {
				err = fmt.Errorf("%w. Follow-up GET failed: %s", err, readErr)
			} else {
				err = fmt.Errorf("%w. Current status: %s", err, after.Status)
			}
		}
		addError(&resp.Diagnostics, "Schedule "+a.operation+" could not be confirmed", target, fmt.Errorf("%w. The action was not retried", err))
		return
	}
	progress(resp, fmt.Sprintf("Schedule %s changed from %s to %s. Refresh to read the current status.", target, from, to))
}

func (a *scheduleAction) run(ctx context.Context, target address, eventType string, resp *action.InvokeResponse) {
	req := hub.Request{Method: http.MethodPost, Segments: target.segments("run")}
	var event EventMetadata
	reply, err := request(ctx, a.client, req, &event, http.StatusOK, http.StatusAccepted)
	if err != nil {
		if uncertainWrite(reply, err) {
			err = fmt.Errorf("%w. The outcome is unknown. Check schedule history before invoking again", err)
		}
		addError(&resp.Diagnostics, "Cannot confirm manual schedule run", target, err)
		return
	}
	if event.Validate(target.project) != nil || event.ScheduleID != target.id || event.EventType != eventType || !event.Manual {
		addError(&resp.Diagnostics, "Cannot verify manual schedule event", target,
			errors.New("the response did not identify a valid manual event for the requested schedule. Check schedule history before invoking again"))
		return
	}
	correlation := fmt.Sprintf("Manual event %s (status %s)", event.ID, event.Status)
	if reply.StatusCode == http.StatusAccepted && (event.Status == "firing" || (eventType == "exec" && event.Status == "fired")) {
		progress(resp, fmt.Sprintf("%s accepted asynchronously. Check schedule history for the outcome.", correlation))
		return
	}
	if reply.StatusCode == http.StatusOK && event.Status == "fired" {
		switch event.outcome() {
		case "ok":
			progress(resp, correlation+".")
			return
		case "":
			if eventType != "exec" {
				progress(resp, correlation+".")
				return
			}
			progress(resp, correlation+". The Hub did not report an exec outcome. Check schedule history.")
			return
		case "starting", "running":
			progress(resp, correlation+". Exec is still running. Check schedule history for the outcome.")
			return
		}
	}
	addError(&resp.Diagnostics, "Manual schedule run did not confirm successful execution", target,
		fmt.Errorf("%s. Check schedule history for the outcome", correlation))
}

func progress(resp *action.InvokeResponse, message string) {
	if resp.SendProgress != nil {
		resp.SendProgress(action.InvokeProgressEvent{Message: message})
	}
}
