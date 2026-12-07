package schedule

import (
	"errors"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// EventMetadata decodes the non-payload part of a Hub scheduled event. It
// deliberately has no fields for payload, command, error text or output.
type EventMetadata struct {
	ID          string     `json:"id"`
	ProjectID   string     `json:"projectId"`
	ScheduleID  string     `json:"scheduleId"`
	EventType   string     `json:"eventType"`
	Status      string     `json:"status"`
	FireAt      time.Time  `json:"fireAt"`
	CreatedAt   time.Time  `json:"createdAt"`
	FiredAt     *time.Time `json:"firedAt"`
	Manual      bool       `json:"manual"`
	ExecSummary *struct {
		Outcome string `json:"outcome"`
	} `json:"execSummary"`
}

// Validate checks event identity, scope and the pinned execution metadata.
// Callers also check the expected item or parent schedule ID if applicable.
func (e EventMetadata) Validate(projectID string) error {
	if !validUUID(projectID) || e.ProjectID != projectID || !validUUID(e.ID) ||
		(e.ScheduleID != "" && !validUUID(e.ScheduleID)) {
		return errors.New("the Hub returned an event outside the requested scope")
	}
	switch e.EventType {
	case "message", "dispatch_agent", "exec", "status_update":
	default:
		return errors.New("the Hub returned an unknown scheduled event type")
	}
	switch e.Status {
	case "pending", "firing", "fired", "cancelled", "expired", "failed", "skipped":
	default:
		return errors.New("the Hub returned an unknown scheduled event status")
	}
	if e.FireAt.IsZero() || e.CreatedAt.IsZero() {
		return errors.New("the Hub omitted scheduled event timestamps")
	}
	switch e.outcome() {
	case "", "starting", "running", "ok", "nonzero", "timeout", "skipped", "error", "abandoned":
	default:
		return errors.New("the Hub returned an unknown exec outcome")
	}
	return nil
}

func (e EventMetadata) outcome() string {
	if e.ExecSummary == nil {
		return ""
	}
	return e.ExecSummary.Outcome
}

// EventState is the Terraform state projection shared by recurring history
// and one-time scheduled event data sources.
type EventState struct {
	ID          types.String `tfsdk:"id"`
	ProjectID   types.String `tfsdk:"project_id"`
	ScheduleID  types.String `tfsdk:"schedule_id"`
	EventType   types.String `tfsdk:"event_type"`
	Status      types.String `tfsdk:"status"`
	FireAt      types.String `tfsdk:"fire_at"`
	CreatedAt   types.String `tfsdk:"created_at"`
	FiredAt     types.String `tfsdk:"fired_at"`
	Manual      types.Bool   `tfsdk:"manual"`
	ExecOutcome types.String `tfsdk:"exec_outcome"`
}

// State projects validated event metadata into Terraform values.
func (e EventMetadata) State() EventState {
	return EventState{
		ID: types.StringValue(e.ID), ProjectID: types.StringValue(e.ProjectID), ScheduleID: optionalString(e.ScheduleID),
		EventType: types.StringValue(e.EventType), Status: types.StringValue(e.Status), FireAt: timeString(&e.FireAt),
		CreatedAt: timeString(&e.CreatedAt), FiredAt: timeString(e.FiredAt),
		Manual: types.BoolValue(e.Manual), ExecOutcome: optionalString(e.outcome()),
	}
}

// EventAttributes returns fresh computed attributes for EventState.
func EventAttributes() map[string]schema.Attribute {
	attrs := map[string]schema.Attribute{"manual": schema.BoolAttribute{Computed: true}}
	for _, field := range []string{"id", "project_id", "schedule_id", "event_type", "status", "fire_at", "created_at", "fired_at", "exec_outcome"} {
		attrs[field] = schema.StringAttribute{Computed: true}
	}
	return attrs
}

func optionalString(value string) types.String {
	if value == "" {
		return types.StringNull()
	}
	return types.StringValue(value)
}

func timeString(value *time.Time) types.String {
	if value == nil || value.IsZero() {
		return types.StringNull()
	}
	return types.StringValue(value.UTC().Format(time.RFC3339Nano))
}
