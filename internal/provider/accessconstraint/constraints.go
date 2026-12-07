package accessconstraint

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

type constraintWire struct {
	ID                     string  `json:"id"`
	Name                   *string `json:"name"`
	Purpose                *string `json:"purpose"`
	Revision               string  `json:"revision"`
	MaximumPermissionCount *int64  `json:"maximumPermissionCount"`
	Status                 string  `json:"status"`
	Subject                *struct {
		Kind          *string `json:"kind"`
		PrincipalType *string `json:"principalType"`
		PrincipalID   *string `json:"principalId"`
		GroupID       *string `json:"groupId"`
	} `json:"subject"`
	Scope *struct {
		Type      *string `json:"type"`
		ProjectID *string `json:"projectId"`
	} `json:"scope"`
	Health *struct {
		State string `json:"state"`
	} `json:"health"`
	AppliesWhen *struct {
		NotBefore json.RawMessage `json:"notBefore"`
		ExpiresAt json.RawMessage `json:"expiresAt"`
	} `json:"appliesWhen"`
}

func readConstraints(ctx context.Context, client *hub.Client, projectID *string, pageSize int) ([]constraintSummary, error) {
	query := make(url.Values)
	if projectID != nil {
		query.Set("scopeType", "project")
		query.Set("scopeId", *projectID)
	}
	return readPages(ctx, client, []string{"admin", "access-constraints"}, query, pageSize, 0,
		func(row constraintWire) (string, constraintSummary, error) {
			value, err := row.summary(projectID)
			return row.ID, value, err
		})
}

func (r constraintWire) summary(projectID *string) (constraintSummary, error) {
	if !validUUID(r.ID) || r.Name == nil || r.Purpose == nil || !validRevision(r.Revision) ||
		r.MaximumPermissionCount == nil || *r.MaximumPermissionCount < 0 ||
		r.Subject == nil || r.Subject.Kind == nil || r.Scope == nil || r.Scope.Type == nil ||
		r.Health == nil || r.AppliesWhen == nil {
		return constraintSummary{}, errors.New("the Hub returned an incomplete or invalid access constraint summary")
	}
	switch r.Status {
	case "active", "scheduled", "expired", "recovery_disabled":
	default:
		return constraintSummary{}, errors.New("the Hub returned an unknown access constraint status")
	}
	if r.Health.State != "healthy" && r.Health.State != "degraded" {
		return constraintSummary{}, errors.New("the Hub returned an unknown access constraint health state")
	}
	subject := constraintSubject{
		Kind: *r.Subject.Kind, PrincipalType: r.Subject.PrincipalType, PrincipalID: r.Subject.PrincipalID, GroupID: r.Subject.GroupID,
	}
	scope := constraintScope{Type: *r.Scope.Type, ProjectID: r.Scope.ProjectID}
	if projectID != nil && (scope.Type != "project" || scope.ProjectID == nil || *scope.ProjectID != *projectID) {
		return constraintSummary{}, errors.New("the Hub returned an access constraint outside the requested project filter")
	}
	// The Hub intentionally keeps malformed stored selectors and scopes visible as degraded.
	if r.Health.State == "healthy" && (!subject.valid() || !scope.valid()) {
		return constraintSummary{}, errors.New("the Hub returned an invalid selector or scope for a healthy access constraint")
	}
	var notBefore, expiresAt *time.Time
	if json.Unmarshal(r.AppliesWhen.NotBefore, &notBefore) != nil || json.Unmarshal(r.AppliesWhen.ExpiresAt, &expiresAt) != nil {
		return constraintSummary{}, errors.New("the Hub returned an incomplete or invalid access constraint time window")
	}
	return constraintSummary{
		ID: r.ID, Name: *r.Name, Purpose: *r.Purpose, Revision: r.Revision, Subject: subject, Scope: scope,
		MaximumPermissionCount: *r.MaximumPermissionCount, Status: r.Status, Health: r.Health.State,
		NotBefore: utcString(notBefore), ExpiresAt: utcString(expiresAt),
	}, nil
}

func (s constraintSubject) valid() bool {
	switch s.Kind {
	case "principal":
		return s.PrincipalType != nil && (*s.PrincipalType == "user" || *s.PrincipalType == "agent") &&
			s.PrincipalID != nil && *s.PrincipalID != "" && s.GroupID == nil
	case "group_closure":
		return s.PrincipalType == nil && s.PrincipalID == nil && s.GroupID != nil && *s.GroupID != ""
	case "all_principals":
		return s.PrincipalType == nil && s.PrincipalID == nil && s.GroupID == nil
	default:
		return false
	}
}

func (s constraintScope) valid() bool {
	return (s.Type == "system" && s.ProjectID == nil) || (s.Type == "project" && s.ProjectID != nil && *s.ProjectID != "")
}

func utcString(value *time.Time) *string {
	if value == nil {
		return nil
	}
	text := value.UTC().Format(time.RFC3339Nano)
	return &text
}
