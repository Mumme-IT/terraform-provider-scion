package scheduledevent

import (
	"context"
	"fmt"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func NewCancelAction() action.Action { return &cancelAction{} }

type cancelAction struct{ clientConfig }

var (
	_ action.ActionWithConfigure      = (*cancelAction)(nil)
	_ action.ActionWithValidateConfig = (*cancelAction)(nil)
)

type cancelConfig struct {
	ProjectID types.String `tfsdk:"project_id"`
	ID        types.String `tfsdk:"id"`
}

func (a *cancelAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_scheduled_event_cancel"
}

func (a *cancelAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.configure(req.ProviderData, &resp.Diagnostics)
}

func (a *cancelAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Cancels a pending one-shot scheduled event. The Hub must authorize reading and cancelling the event. Cancellation does not undo dispatched work.",
		Attributes: map[string]schema.Attribute{
			"project_id": schema.StringAttribute{Required: true, Description: "Canonical UUID of the Hub project."},
			"id":         schema.StringAttribute{Required: true, Description: "Canonical UUID of the scheduled event in the project."},
		},
	}
}

func (a *cancelAction) ValidateConfig(ctx context.Context, req action.ValidateConfigRequest, resp *action.ValidateConfigResponse) {
	var config cancelConfig
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if !resp.Diagnostics.HasError() {
		validateUUID(&resp.Diagnostics, "project_id", config.ProjectID, true)
		validateUUID(&resp.Diagnostics, "id", config.ID, true)
	}
}

func (a *cancelAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var config cancelConfig
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	validateUUID(&resp.Diagnostics, "project_id", config.ProjectID, false)
	validateUUID(&resp.Diagnostics, "id", config.ID, false)
	if resp.Diagnostics.HasError() {
		return
	}
	target := address{config.ProjectID.ValueString(), config.ID.ValueString()}
	before, err := a.get(ctx, target)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify scheduled event before cancellation", fmt.Sprintf("Scheduled event %s: %s. No DELETE was sent.", target, err))
		return
	}
	if before.ScheduleID != "" || before.Manual {
		resp.Diagnostics.AddError("Scheduled event belongs to a recurring schedule",
			fmt.Sprintf("Scheduled event %s is not a one-shot event. No DELETE was sent.", target))
		return
	}
	if before.Status != "pending" {
		resp.Diagnostics.AddError("Scheduled event is not pending",
			fmt.Sprintf("Scheduled event %s has status %s. No DELETE was sent. Cancellation cannot undo work already started.", target, before.Status))
		return
	}

	reply, writeErr := a.request(ctx, hub.Request{Method: http.MethodDelete, Segments: target.segments()}, nil, http.StatusNoContent)
	if reply.StatusCode == http.StatusUnauthorized || reply.StatusCode == http.StatusForbidden ||
		reply.StatusCode == http.StatusTooManyRequests {
		resp.Diagnostics.AddError("Scheduled event cancel rejected", fmt.Sprintf("Scheduled event %s: %s", target, writeErr))
		return
	}
	// The pinned store changes only pending events. If firing wins the
	// race between GET and DELETE, the Hub can return a 404 for this ID.
	after, readErr := a.get(ctx, target)
	detail := ""
	switch {
	case readErr != nil:
		detail = fmt.Sprintf("Item GET failed: %s.", readErr)
	case before.EventType != after.EventType || before.ScheduleID != after.ScheduleID ||
		before.Manual != after.Manual || !before.CreatedAt.Equal(after.CreatedAt) || !before.FireAt.Equal(after.FireAt):
		detail = "Item GET did not match the event observed before DELETE."
	case writeErr == nil && after.Status == "cancelled":
		progress(resp, fmt.Sprintf("Scheduled event %s: status cancelled. Cancellation does not undo work already started.", target))
		return
	default:
		detail = fmt.Sprintf("Item GET observed status %s.", after.Status)
	}
	if writeErr != nil {
		detail = fmt.Sprintf("DELETE failed: %s. %s", writeErr, detail)
	}
	resp.Diagnostics.AddError("Scheduled event cancellation could not be confirmed",
		fmt.Sprintf("Scheduled event %s: %s The DELETE was not retried. Cancellation cannot undo work already started.", target, detail))
}

func progress(resp *action.InvokeResponse, message string) {
	if resp.SendProgress != nil {
		resp.SendProgress(action.InvokeProgressEvent{Message: message})
	}
}
