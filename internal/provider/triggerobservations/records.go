package triggerobservations

import (
	"errors"
	"regexp"
	"slices"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
)

var (
	sourceKinds     = []string{"github", "webhook"}
	triggerStatuses = []string{"active", "paused"}
	eventStatuses   = []string{"pending", "processed", "failed"}
	fireStatuses    = []string{"coalescing", "deferred", "firing", "waiting", "fired", "failed", "refused", "skipped", "expired"}
	fireActions     = []string{"message", "dispatch_agent", "exec", "github.comment", "notify"}
	dialects        = []string{"cel", "system_one"}
	matchProgress   = regexp.MustCompile(`^[0-9]{1,3}/[0-9]{1,3}$`)
)

func allowed(value *string, options []string) *string {
	if value != nil && slices.Contains(options, *value) {
		return value
	}
	return nil
}

func filterStatus(queryValue string, options []string) error {
	if queryValue != "" && !slices.Contains(options, queryValue) {
		return errors.New("Specify a status supported by this data source.")
	}
	return nil
}

type recordIdentity struct {
	ID        string `json:"id" tfsdk:"id"`
	ProjectID string `json:"projectId" tfsdk:"project_id"`
}

func (i recordIdentity) valid(projectID string) bool {
	return uuidPattern.MatchString(i.ID) && sameID(i.ProjectID, projectID)
}

type sourceRef struct {
	Kind string  `json:"kind" tfsdk:"kind"`
	ID   *string `json:"id" tfsdk:"id"`
}

func sourceAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{Computed: true, Attributes: stringsAttr("kind", "id")}
}

func (s sourceRef) valid() bool {
	return slices.Contains(sourceKinds, s.Kind)
}

type triggerRecord struct {
	recordIdentity
	Name                  string    `json:"name" tfsdk:"name"`
	Source                sourceRef `json:"source" tfsdk:"source"`
	Status                string    `json:"status" tfsdk:"status"`
	StatusReason          *string   `json:"statusReason" tfsdk:"status_reason"`
	AuthorizationRevision int64     `json:"authorizationRevision" tfsdk:"authorization_revision"`
	LastFireAt            *string   `json:"lastFireAt" tfsdk:"last_fire_at"`
	LastFireStatus        *string   `json:"lastFireStatus" tfsdk:"last_fire_status"`
	FireCount             int64     `json:"fireCount" tfsdk:"fire_count"`
	ErrorCount            int64     `json:"errorCount" tfsdk:"error_count"`
	CreatedAt             string    `json:"createdAt" tfsdk:"created_at"`
	UpdatedAt             string    `json:"updatedAt" tfsdk:"updated_at"`
}

func triggerAttributes() map[string]schema.Attribute {
	attrs := stringsAttr("id", "project_id", "name", "status", "status_reason", "last_fire_at", "last_fire_status", "created_at", "updated_at")
	attrs["source"] = sourceAttribute()
	addInts(attrs, "authorization_revision", "fire_count", "error_count")
	return attrs
}

func (r triggerRecord) valid(projectID string) bool {
	return r.recordIdentity.valid(projectID) && r.Name != "" && r.Source.valid() && slices.Contains(triggerStatuses, r.Status) &&
		validTimestamp(r.CreatedAt) && validTimestamp(r.UpdatedAt)
}

func (r *triggerRecord) sanitize() {
	r.StatusReason = allowed(r.StatusReason, []string{"creator_deleted", "target_deleted", "source_deleted"})
	r.LastFireStatus = allowed(r.LastFireStatus, fireStatuses)
	r.LastFireAt = safeTimestamp(r.LastFireAt)
}

type eventRecord struct {
	recordIdentity
	Source       sourceRef `json:"source" tfsdk:"source"`
	Type         string    `json:"type" tfsdk:"type"`
	Status       string    `json:"status" tfsdk:"status"`
	OccurredAt   string    `json:"occurredAt" tfsdk:"occurred_at"`
	ReceivedAt   string    `json:"receivedAt" tfsdk:"received_at"`
	ProcessedAt  *string   `json:"processedAt" tfsdk:"processed_at"`
	CreatedAt    string    `json:"createdAt" tfsdk:"created_at"`
	PayloadBytes int64     `json:"payloadBytes" tfsdk:"payload_bytes"`
	MatchCount   int64     `json:"matchCount" tfsdk:"match_count"`
	FireCount    int64     `json:"fireCount" tfsdk:"fire_count"`
}

func eventAttributes() map[string]schema.Attribute {
	attrs := stringsAttr("id", "project_id", "type", "status", "occurred_at", "received_at", "processed_at", "created_at")
	attrs["source"] = sourceAttribute()
	addInts(attrs, "payload_bytes", "match_count", "fire_count")
	return attrs
}

func (r eventRecord) valid(projectID string, since time.Time) bool {
	return r.recordIdentity.valid(projectID) && r.Source.valid() && r.Type != "" && slices.Contains(eventStatuses, r.Status) &&
		validTimestamp(r.OccurredAt) && atOrAfter(r.ReceivedAt, since) && validTimestamp(r.CreatedAt)
}

func (r *eventRecord) sanitize() {
	r.ProcessedAt = safeTimestamp(r.ProcessedAt)
}

type fireRecord struct {
	recordIdentity
	TriggerID      string  `json:"triggerId" tfsdk:"trigger_id"`
	EventID        string  `json:"eventId" tfsdk:"event_id"`
	ActionIndex    int64   `json:"actionIndex" tfsdk:"action_index"`
	ActionType     *string `json:"actionType" tfsdk:"action_type"`
	Status         string  `json:"status" tfsdk:"status"`
	ResultRef      *string `json:"resultRef" tfsdk:"result_ref"`
	TargetAgentID  *string `json:"targetAgentId" tfsdk:"target_agent_id"`
	WaitUntil      *string `json:"waitUntil" tfsdk:"wait_until"`
	Attempts       *int64  `json:"attempts" tfsdk:"attempts"`
	MatchedThrough *string `json:"matchedThrough" tfsdk:"matched_through"`
	DecidedDialect *string `json:"decidedDialect" tfsdk:"decided_dialect"`
	NotBefore      *string `json:"notBefore" tfsdk:"not_before"`
	DeferredAt     *string `json:"deferredAt" tfsdk:"deferred_at"`
	StartedAt      string  `json:"startedAt" tfsdk:"started_at"`
	FinishedAt     *string `json:"finishedAt" tfsdk:"finished_at"`
}

func fireAttributes() map[string]schema.Attribute {
	attrs := stringsAttr("id", "project_id", "trigger_id", "event_id", "action_type", "status", "target_agent_id",
		"wait_until", "matched_through", "decided_dialect", "not_before", "deferred_at", "started_at", "finished_at")
	attrs["result_ref"] = schema.StringAttribute{Computed: true, Description: "Agent UUID returned by a dispatch_agent fire, when available."}
	addInts(attrs, "action_index", "attempts")
	return attrs
}

func (r fireRecord) valid(projectID string, since time.Time) bool {
	return r.recordIdentity.valid(projectID) && uuidPattern.MatchString(r.TriggerID) && uuidPattern.MatchString(r.EventID) &&
		slices.Contains(fireStatuses, r.Status) && atOrAfter(r.StartedAt, since)
}

func (r *fireRecord) sanitize() {
	r.ActionType = allowed(r.ActionType, fireActions)
	r.DecidedDialect = allowed(r.DecidedDialect, dialects)
	r.TargetAgentID = matchingText(r.TargetAgentID, uuidPattern)
	r.ResultRef = matchingText(r.ResultRef, uuidPattern)
	if r.ActionType == nil || *r.ActionType != "dispatch_agent" {
		r.ResultRef = nil
	}
	r.MatchedThrough = matchingText(r.MatchedThrough, matchProgress)
	r.WaitUntil = safeTimestamp(r.WaitUntil)
	r.NotBefore = safeTimestamp(r.NotBefore)
	r.DeferredAt = safeTimestamp(r.DeferredAt)
	r.FinishedAt = safeTimestamp(r.FinishedAt)
}

func matchingText(value *string, pattern *regexp.Regexp) *string {
	if value == nil || !pattern.MatchString(*value) {
		return nil
	}
	return value
}

func atOrAfter(value string, since time.Time) bool {
	t, err := time.Parse(time.RFC3339Nano, value)
	return err == nil && !t.Before(since)
}

func validTimestamp(value string) bool {
	_, err := time.Parse(time.RFC3339Nano, value)
	return err == nil
}

func safeTimestamp(value *string) *string {
	if value == nil || !validTimestamp(*value) {
		return nil
	}
	return value
}
