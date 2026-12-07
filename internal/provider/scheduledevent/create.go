package scheduledevent

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/schedule"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func NewCreateAction() action.Action { return &createAction{} }

type createAction struct{ clientConfig }

var (
	_ action.ActionWithConfigure      = (*createAction)(nil)
	_ action.ActionWithValidateConfig = (*createAction)(nil)
)

const dispatchAgent = "dispatch_agent"

// An explicit local template and a canonical agent name select the deferred
// work. The pinned convenience fields allow dispatch without an inline task.
// Terraform action attributes cannot be Sensitive or WriteOnly, so this
// action does not accept free-form tasks, messages, credentials or payloads.
type createConfig struct {
	ProjectID types.String `tfsdk:"project_id"`
	AgentName types.String `tfsdk:"agent_name"`
	Template  types.String `tfsdk:"template"`
	FireAt    types.String `tfsdk:"fire_at"`
	FireIn    types.String `tfsdk:"fire_in"`
}

type createRequest struct {
	EventType string `json:"eventType"`
	AgentName string `json:"agentName"`
	Template  string `json:"template"`
	FireAt    string `json:"fireAt,omitempty"`
	FireIn    string `json:"fireIn,omitempty"`
}

func (a *createAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_scheduled_event_create"
}

func (a *createAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.configure(req.ProviderData, &resp.Diagnostics)
}

func (a *createAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Schedules a one-shot dispatch from an explicit template. The Hub must authorize scheduling, dispatch, and reading the new event. Use only non-secret identifiers. Find the event ID and status in action progress or scheduled event data sources.",
		Attributes: map[string]schema.Attribute{
			"project_id": schema.StringAttribute{Required: true, Description: "Canonical UUID of the Hub project."},
			"agent_name": schema.StringAttribute{Required: true, Description: "New agent name in lowercase slug form."},
			"template":   schema.StringAttribute{Required: true, Description: "Explicit template slug or UUID. The action does not accept an inline task."},
			"fire_at":    schema.StringAttribute{Optional: true, Description: "Future RFC 3339 timestamp. Set exactly one of fire_at or fire_in."},
			"fire_in":    schema.StringAttribute{Optional: true, Description: "Positive Go duration relative to Hub receipt. Set exactly one of fire_at or fire_in."},
		},
	}
}

func (a *createAction) ValidateConfig(ctx context.Context, req action.ValidateConfigRequest, resp *action.ValidateConfigResponse) {
	var config createConfig
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if !resp.Diagnostics.HasError() {
		config.validate(&resp.Diagnostics, true)
	}
}

var slug = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

func (c createConfig) validate(diagnostics *diag.Diagnostics, allowUnknown bool) {
	validateUUID(diagnostics, "project_id", c.ProjectID, allowUnknown)
	if !(allowUnknown && c.AgentName.IsUnknown()) && (!slug.MatchString(c.AgentName.ValueString()) || len(c.AgentName.ValueString()) > 63) {
		diagnostics.AddAttributeError(path.Root("agent_name"), "Invalid agent name", "Use a lowercase slug with at most 63 characters.")
	}
	switch c.AgentName.ValueString() {
	case "user", "system", "hub", "scion", "admin":
		diagnostics.AddAttributeError(path.Root("agent_name"), "Invalid agent name", "Use a name that the Hub does not reserve.")
	}
	if !(allowUnknown && c.Template.IsUnknown()) && !slug.MatchString(c.Template.ValueString()) {
		diagnostics.AddAttributeError(path.Root("template"), "Invalid template reference", "Use a literal lowercase template slug or UUID.")
	}
	if !c.FireAt.IsUnknown() && !c.FireIn.IsUnknown() && c.FireAt.IsNull() == c.FireIn.IsNull() {
		diagnostics.AddError("Invalid scheduled event time", "Set exactly one of fire_at or fire_in.")
		return
	}
	if !c.FireAt.IsNull() && !(allowUnknown && c.FireAt.IsUnknown()) {
		fireAt, err := time.Parse(time.RFC3339, c.FireAt.ValueString())
		if err != nil {
			diagnostics.AddAttributeError(path.Root("fire_at"), "Invalid fire_at", "Use a valid RFC 3339 timestamp.")
		} else if !allowUnknown && !fireAt.After(time.Now()) {
			diagnostics.AddAttributeError(path.Root("fire_at"), "Invalid fire_at", "Use a timestamp in the future.")
		}
	}
	if !c.FireIn.IsNull() && !(allowUnknown && c.FireIn.IsUnknown()) {
		duration, err := time.ParseDuration(c.FireIn.ValueString())
		if err != nil || duration <= 0 {
			diagnostics.AddAttributeError(path.Root("fire_in"), "Invalid fire_in", "Use a positive Go duration, such as 30m.")
		}
	}
}

func (a *createAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var config createConfig
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	config.validate(&resp.Diagnostics, false)
	if resp.Diagnostics.HasError() {
		return
	}
	target := address{project: config.ProjectID.ValueString()}
	body := createRequest{
		EventType: dispatchAgent, AgentName: config.AgentName.ValueString(), Template: config.Template.ValueString(),
		FireAt: config.FireAt.ValueString(), FireIn: config.FireIn.ValueString(),
	}
	var receipt schedule.EventMetadata
	reply, err := a.request(ctx, hub.Request{Method: http.MethodPost, Segments: target.segments(), Body: body}, &receipt, http.StatusCreated)
	const uncertain = "The POST was not retried. Investigate in the same project before invoking again. A missing match does not prove that no event was created."
	if err != nil {
		switch reply.StatusCode {
		case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict,
			http.StatusUnprocessableEntity, http.StatusTooManyRequests:
			resp.Diagnostics.AddError("Scheduled event create rejected", fmt.Sprintf("Project %s: %s", target, err))
		default:
			resp.Diagnostics.AddError("Scheduled event create could not be confirmed", fmt.Sprintf("Project %s: %s. %s", target, err, uncertain))
		}
		return
	}
	// On a store read failure the Hub can return a 201 with a zero createdAt.
	// Accept the identity for readback, not the receipt as proof of status.
	if !validUUID(receipt.ID) || receipt.ProjectID != target.project || !isOneShotDispatch(receipt) || receipt.FireAt.IsZero() {
		resp.Diagnostics.AddError("Scheduled event create could not be confirmed",
			fmt.Sprintf("Project %s: the receipt did not identify a one-shot dispatch in the project. %s", target, uncertain))
		return
	}
	if body.FireAt != "" {
		requested, _ := time.Parse(time.RFC3339, body.FireAt) // Validated before POST.
		if !sameFireTime(requested, receipt.FireAt) {
			resp.Diagnostics.AddError("Scheduled event create could not be confirmed",
				fmt.Sprintf("Project %s: the receipt did not match the requested fire time. %s", target, uncertain))
			return
		}
	}
	target.id = receipt.ID
	current, err := a.get(ctx, target)
	if err != nil {
		resp.Diagnostics.AddError("Scheduled event status could not be verified",
			fmt.Sprintf("The Hub returned event ID %s. The item GET failed: %s. %s", target, err, uncertain))
		return
	}
	if !isOneShotDispatch(current) || (!receipt.CreatedAt.IsZero() && !current.CreatedAt.Equal(receipt.CreatedAt)) ||
		!sameFireTime(current.FireAt, receipt.FireAt) {
		resp.Diagnostics.AddError("Scheduled event status could not be verified",
			fmt.Sprintf("The item GET for event %s did not match the creation receipt. %s", target, uncertain))
		return
	}
	progress(resp, fmt.Sprintf("Scheduled event %s: status %s. Read scion_scheduled_event for subsequent status.", target, current.Status))
}

func isOneShotDispatch(event schedule.EventMetadata) bool {
	return event.EventType == dispatchAgent && event.ScheduleID == "" && !event.Manual
}

func sameFireTime(a, b time.Time) bool {
	// PostgreSQL stores timestamps at microsecond precision, unlike a
	// fallback receipt built from the unpersisted time.
	return a.Sub(b).Abs() < time.Microsecond
}
