package agent

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewStart returns the explicit start action.
func NewStart() action.Action {
	return &agentAction{operation: "start", from: []string{"created", "stopped", "suspended", "error", "halted"}, to: "running"}
}

// NewStop returns the explicit stop action.
func NewStop() action.Action {
	return &agentAction{operation: "stop", from: []string{"running"}, to: "stopped"}
}

// NewRestart returns the explicit restart action.
func NewRestart() action.Action {
	return &agentAction{operation: "restart", from: []string{"running"}, to: "running"}
}

type agentAction struct {
	client    *hub.Client
	operation string
	from      []string
	to        string
}

var _ action.ActionWithConfigure = (*agentAction)(nil)

func (a *agentAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_agent_" + a.operation
}

func (a *agentAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Explicitly requests agent " + a.operation + " from the Hub. This action does not write Terraform state.",
		Attributes: map[string]schema.Attribute{
			"project_id": schema.StringAttribute{Required: true, Validators: []validator.String{uuidValidator{}}},
			"agent_id":   schema.StringAttribute{Required: true, Validators: []validator.String{uuidValidator{}}},
		},
	}
}

func (a *agentAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.client = configuredClient(req.ProviderData, &resp.Diagnostics)
}

func (a *agentAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var config struct {
		ProjectID types.String `tfsdk:"project_id"`
		AgentID   types.String `tfsdk:"agent_id"`
	}
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	projectID, id := config.ProjectID.ValueString(), config.AgentID.ValueString()
	if err := verifyProjectScope(ctx, a.client, projectID); err != nil {
		resp.Diagnostics.AddError("Cannot verify agent action scope", err.Error()+". No lifecycle request was sent.")
		return
	}
	before, err := getLiveAgent(ctx, a.client, projectID, id)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify agent before action", err.Error()+". No lifecycle request was sent.")
		return
	}
	if !validUUID(before.RuntimeBrokerID) || before.pendingLifecycle() || !slices.Contains(a.from, before.Phase) {
		resp.Diagnostics.AddError("Agent is not eligible for "+a.operation,
			"The Hub reported phase "+before.Phase+", but the action also requires an assigned broker and no pending launch or queued stop. No lifecycle request was sent.")
		return
	}

	var reply struct {
		agentRow
		Warnings []string `json:"warnings"`
	}
	// The pinned Hub's lifecycle routes do not accept a version precondition.
	err = exchange(ctx, a.client, hub.Request{Method: http.MethodPost, Segments: append(agentPath(id), a.operation)}, http.StatusOK, &reply)
	if err == nil {
		err = reply.verify(projectID, id)
	}
	if err == nil && (!a.reportsTarget(reply.agentRow) || slices.Contains(reply.Warnings, "agent is launching; restart not performed")) {
		err = errors.New("the Hub response did not confirm the requested lifecycle operation")
	}

	observation := ""
	if ctx.Err() == nil {
		current, readErr := getLiveAgent(ctx, a.client, projectID, id)
		switch {
		case readErr != nil:
			observation = " Read-back failed: " + readErr.Error() + "."
		case !a.reportsTarget(current):
			observation = " Read-back did not confirm the requested phase without pending lifecycle work."
		case err == nil:
			if len(reply.Warnings) != 0 {
				resp.Diagnostics.AddWarning("Hub reported agent lifecycle warnings", "Verify the current runtime before relying on the result.")
			}
			if resp.SendProgress != nil {
				resp.SendProgress(action.InvokeProgressEvent{Message: "Hub acknowledged agent " + a.operation + " and reports phase " + current.Phase + ". Refresh separately to update Terraform state."})
			}
			return
		default:
			observation = " Read-back observed phase " + current.Phase + " but cannot attribute it to this request."
		}
	}
	detail := "The Hub acknowledged the request, but the result could not be verified."
	if err != nil {
		detail = err.Error() + "."
	}
	resp.Diagnostics.AddError("Agent "+a.operation+" not verified", detail+observation+
		" The provider did not repeat the lifecycle request. Verify the current agent before invoking another action.")
}

func (a *agentAction) reportsTarget(row agentRow) bool {
	return row.live() && validUUID(row.RuntimeBrokerID) && !row.pendingLifecycle() && row.Phase == a.to
}
