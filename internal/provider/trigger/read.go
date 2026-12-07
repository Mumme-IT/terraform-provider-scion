package trigger

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Snapshot separates a confirmed item's definition from its observations.
type Snapshot struct {
	ProjectID    string
	ID           string
	Definition   Definition
	Revision     int64
	Status       string
	StatusReason string
	ActionRoles  []ActionRole
}

// ActionRole records the Hub's stored role, role source, and live effective
// role for the corresponding action. It describes observations only.
type ActionRole struct {
	Stored    string
	Source    string
	Effective string
}

func (role ActionRole) configured() (string, error) {
	if !validRole(role.Stored) || !validRole(role.Effective) {
		return "", errors.New("stored or effective agent role is unsupported")
	}
	if role.Source != "" && role.Stored == "" {
		return "", errors.New("agentRoleSource is present without agentRole")
	}
	switch role.Source {
	case "", "explicit":
		// A non-empty legacy role with no source is explicit.
		return role.Stored, nil
	case "installation_default", "ladder":
		return "", nil
	default:
		return "", errors.New("agentRoleSource is unsupported")
	}
}

type triggerResponse struct {
	// Override request fields whose response shape is different.
	Definition
	Source *struct {
		Kind string  `json:"kind"`
		ID   *string `json:"id"`
	} `json:"source"`
	Match *struct {
		Match
		Dialect     json.RawMessage `json:"dialect"`
		Expr        json.RawMessage `json:"expr"`
		RulesBroken bool            `json:"rulesBroken"`
	} `json:"match"`
	Subject *struct {
		Subject
		Dialect        string `json:"dialect"`
		Expr           string `json:"expr"`
		CoalesceWindow string `json:"coalesce_window"`
	} `json:"subject"`
	Actions []json.RawMessage `json:"actions"`

	ID            string          `json:"id"`
	ProjectID     string          `json:"projectId"`
	Action        json.RawMessage `json:"action"`
	ActionsBroken bool            `json:"actionsBroken"`
	Notify        json.RawMessage `json:"notify"`
	Status        string          `json:"status"`
	StatusReason  string          `json:"statusReason"`
	Revision      *int64          `json:"authorizationRevision"`

	// Operational history is not used to compute or write a definition.
	LastFireAt     json.RawMessage `json:"lastFireAt"`
	LastFireStatus json.RawMessage `json:"lastFireStatus"`
	LastFireError  json.RawMessage `json:"lastFireError"`
	FireCount      json.RawMessage `json:"fireCount"`
	ErrorCount     json.RawMessage `json:"errorCount"`
	CreatedBy      json.RawMessage `json:"createdBy"`
	CreatedAt      json.RawMessage `json:"createdAt"`
	UpdatedAt      json.RawMessage `json:"updatedAt"`
}

var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ParseImportID accepts only the projectUUID/triggerUUID import form.
func ParseImportID(value string) (projectID, triggerID string, err error) {
	projectID, triggerID, ok := strings.Cut(value, "/")
	if !ok || !canonicalUUID.MatchString(projectID) || !canonicalUUID.MatchString(triggerID) {
		return "", "", errors.New("import ID must be projectUUID/triggerUUID in canonical form")
	}
	return projectID, triggerID, nil
}

// DecodeResponse verifies the pinned TriggerResponse and numeric ETag.
// Pass an empty triggerID for a create response, when the Hub assigns the ID.
// Existing rows in legacy scalar storage already have canonical arrays in
// the pinned response. A missing array is not permission to read its mirror.
func DecodeResponse(body []byte, etag, projectID, triggerID string) (Snapshot, error) {
	if !canonicalUUID.MatchString(projectID) || (triggerID != "" && !canonicalUUID.MatchString(triggerID)) {
		return Snapshot{}, errors.New("expected project or trigger ID is not a canonical UUID")
	}
	var response triggerResponse
	if err := decodeStrict(body, &response); err != nil {
		return Snapshot{}, fmt.Errorf("trigger response: %w", err)
	}
	if response.ProjectID != projectID || !canonicalUUID.MatchString(response.ID) ||
		(triggerID != "" && response.ID != triggerID) {
		return Snapshot{}, errors.New("trigger response project or trigger ID does not match the requested item")
	}
	if response.Revision == nil || *response.Revision < 0 ||
		etag != fmt.Sprintf(`"%d"`, *response.Revision) {
		return Snapshot{}, errors.New("trigger response ETag must match authorizationRevision")
	}
	switch response.Status {
	case "active", "paused":
	default:
		return Snapshot{}, errors.New("trigger response status must be active or paused")
	}
	switch response.StatusReason {
	case "", "creator_deleted", "target_deleted", "source_deleted":
	default:
		return Snapshot{}, errors.New("trigger response statusReason is unsupported")
	}
	if triggerID == "" && response.Status != "active" {
		return Snapshot{}, errors.New("trigger create response is not active")
	}
	if response.Match == nil || response.Match.RulesBroken || response.Match.Rules == nil {
		return Snapshot{}, errors.New("trigger response match.rules is missing or broken")
	}
	if response.ActionsBroken || len(response.Actions) == 0 || len(response.Actions) > 8 {
		return Snapshot{}, errors.New("trigger response actions is missing or broken")
	}
	if response.Source == nil || response.Source.ID == nil {
		return Snapshot{}, errors.New("trigger response source.id is missing")
	}
	if response.Subject == nil || (response.Subject.Dialect != "" && response.Subject.Dialect != "cel") ||
		response.Subject.Expr != "" || response.Subject.CoalesceWindow != "" {
		return Snapshot{}, errors.New("trigger response subject is missing or unsupported")
	}
	if len(response.Notify) != 0 {
		return Snapshot{}, errors.New("trigger response notify is unsupported")
	}
	def := response.Definition
	def.Source = Source{Kind: response.Source.Kind, ID: *response.Source.ID}
	def.Match = response.Match.Match
	def.Subject = response.Subject.Subject
	roles := make([]ActionRole, 0, len(response.Actions))
	for i, raw := range response.Actions {
		action, role, err := decodeAction(raw)
		if err != nil {
			return Snapshot{}, fmt.Errorf("trigger response actions[%d]: %w", i, err)
		}
		def.Actions = append(def.Actions, action)
		roles = append(roles, role)
	}
	def, err := NormalizeDefinition(def)
	if err != nil {
		return Snapshot{}, fmt.Errorf("trigger response definition: %w", err)
	}
	return Snapshot{
		ProjectID: response.ProjectID, ID: response.ID, Definition: def,
		Revision: *response.Revision, Status: response.Status, StatusReason: response.StatusReason,
		ActionRoles: roles,
	}, nil
}

func decodeAction(raw json.RawMessage) (Action, ActionRole, error) {
	var response struct {
		Action
		Source          string `json:"agentRoleSource"`
		Effective       string `json:"effectiveAgentRole"`
		CommandRedacted bool   `json:"commandRedacted"`
	}
	if err := decodeStrict(raw, &response); err != nil {
		return Action{}, ActionRole{}, err
	}
	if response.CommandRedacted {
		return Action{}, ActionRole{}, errors.New("commandRedacted action is unsupported")
	}
	if response.GitHubToken == "" {
		return Action{}, ActionRole{}, errors.New("action githubToken is missing")
	}
	role := ActionRole{Stored: response.AgentRole, Source: response.Source, Effective: response.Effective}
	configured, err := role.configured()
	if err != nil {
		return Action{}, ActionRole{}, err
	}
	response.AgentRole = configured
	return response.Action, role, nil
}
