// Package ruleproposal observes and decides trigger rule proposals in a Hub project.
package ruleproposal

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

const (
	consumer = "trigger"

	pending   = "pending"
	approved  = "approved"
	rejected  = "rejected"
	withdrawn = "withdrawn"
)

var (
	uuidPattern   = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// Decode only metadata. Content, diffs, and trigger objects can contain tasks
// and commands, even when the Hub applies its display redaction.
type proposal struct {
	ID              string     `json:"id"`
	ProjectID       string     `json:"projectId"`
	Consumer        string     `json:"consumer"`
	TargetID        *string    `json:"targetId"`
	BaseRevision    *int64     `json:"baseRevision"`
	Verb            string     `json:"verb"`
	ContentDigest   string     `json:"contentDigest"`
	Status          string     `json:"status"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
	ExpiresAt       time.Time  `json:"expiresAt"`
	DecidedAt       *time.Time `json:"decidedAt"`
	ProposerDeleted bool       `json:"proposerDeleted"`
	GovernsProposer bool       `json:"governsProposer"`
}

type reply struct {
	Proposal proposal  `json:"proposal"`
	Error    *struct{} `json:"error"`
}

type page struct {
	Scope      string     `json:"scope"`
	Proposals  []proposal `json:"proposals"`
	NextCursor string     `json:"nextCursor"`
	TotalCount *int64     `json:"totalCount"`
	Error      *struct{}  `json:"error"`
}

func validUUID(id string) bool {
	return id != "00000000-0000-0000-0000-000000000000" && uuidPattern.MatchString(id)
}

func validStatus(status string) bool {
	switch status {
	case pending, approved, rejected, withdrawn, "stale", "expired":
		return true
	default:
		return false
	}
}

func (p proposal) validate(projectID, proposalID string) error {
	if p.ProjectID != projectID || !validUUID(p.ID) || (proposalID != "" && p.ID != proposalID) || p.Consumer != consumer {
		return errors.New("the response did not identify a trigger proposal in the requested scope")
	}
	if !validStatus(p.Status) || !digestPattern.MatchString(p.ContentDigest) {
		return errors.New("the proposal has an unsupported status or an invalid content digest")
	}
	if p.CreatedAt.IsZero() || p.UpdatedAt.IsZero() || !p.ExpiresAt.After(p.CreatedAt) {
		return errors.New("the proposal has incomplete or invalid timestamps")
	}
	switch p.Verb {
	case "create":
		if p.TargetID != nil || p.BaseRevision != nil {
			return errors.New("a create proposal must not have a target or base revision")
		}
	case "update", "enable", "delete":
		if p.TargetID == nil || !validUUID(*p.TargetID) || p.BaseRevision == nil || *p.BaseRevision < 1 {
			return errors.New("the proposal lacks a valid target or base revision")
		}
	default:
		return errors.New("the proposal has an unsupported trigger change")
	}
	return nil
}

func collectionPath(projectID string) []string {
	return []string{"projects", projectID, "rule-proposals"}
}

func itemPath(projectID, proposalID string) []string {
	return append(collectionPath(projectID), proposalID)
}

func readProposal(ctx context.Context, client *hub.Client, projectID, proposalID string) (proposal, error) {
	result, _, err := requestProposal(ctx, client, hub.Request{
		Method:   http.MethodGet,
		Segments: itemPath(projectID, proposalID),
	}, projectID, proposalID)
	return result, err
}

func requestProposal(ctx context.Context, client *hub.Client, request hub.Request, projectID, proposalID string) (proposal, hub.Response, error) {
	var result reply
	response, err := client.Do(ctx, request, &result)
	if err := responseError(response, err); err != nil {
		return proposal{}, response, err
	}
	if result.Error != nil {
		return proposal{}, response, withRequestID(errors.New("the response contains a Hub error"), response)
	}
	if err := result.Proposal.validate(projectID, proposalID); err != nil {
		return proposal{}, response, withRequestID(err, response)
	}
	return result.Proposal, response, nil
}

// readList preserves the Hub's scope and filter on each page. The Hub includes
// the full proposal view on each page, so keep pages small.
func readList(ctx context.Context, client *hub.Client, projectID, status, targetID string) ([]proposal, string, error) {
	query := url.Values{"consumer": {consumer}, "limit": {"5"}}
	if status != "" {
		query.Set("status", status)
	}
	if targetID != "" {
		query.Set("targetId", targetID)
	}
	var (
		total int64
		scope string
	)
	proposals := make([]proposal, 0)
	cursors := make(map[string]bool)
	ids := make(map[string]bool)
	for {
		var result page
		response, err := client.Do(ctx, hub.Request{
			Method:   http.MethodGet,
			Segments: collectionPath(projectID),
			Query:    query,
		}, &result)
		if err := responseError(response, err); err != nil {
			return nil, "", err
		}
		if result.Error != nil || result.Proposals == nil || result.TotalCount == nil || *result.TotalCount < 0 ||
			(result.Scope != "" && result.Scope != "caller") {
			return nil, "", withRequestID(errors.New("the Hub returned an incomplete proposal page or an unsupported scope"), response)
		}
		if len(cursors) == 0 {
			scope, total = result.Scope, *result.TotalCount
		} else if scope != result.Scope || total != *result.TotalCount {
			return nil, "", withRequestID(errors.New("the Hub changed scope or total count during pagination"), response)
		}
		for _, p := range result.Proposals {
			if err := p.validate(projectID, ""); err != nil {
				return nil, "", withRequestID(err, response)
			}
			if (status != "" && p.Status != status) || (targetID != "" && (p.TargetID == nil || *p.TargetID != targetID)) {
				return nil, "", withRequestID(errors.New("the Hub returned a proposal outside the requested filters"), response)
			}
			if ids[p.ID] {
				return nil, "", withRequestID(errors.New("the Hub repeated a proposal during pagination"), response)
			}
			ids[p.ID] = true
			proposals = append(proposals, p)
		}
		count := int64(len(proposals))
		if result.NextCursor == "" && count == total {
			if scope == "" {
				scope = "project"
			}
			return proposals, scope, nil
		}
		if result.NextCursor == "" || count >= total || len(result.Proposals) == 0 {
			return nil, "", withRequestID(errors.New("the Hub returned inconsistent pagination and total count"), response)
		}
		if cursors[result.NextCursor] {
			return nil, "", withRequestID(errors.New("the Hub repeated a pagination cursor"), response)
		}
		cursors[result.NextCursor] = true
		query.Set("cursor", result.NextCursor)
	}
}

func responseError(response hub.Response, err error) error {
	var apiError *hub.APIError
	if errors.As(err, &apiError) {
		if apiError.StatusCode == http.StatusNotFound {
			return fmt.Errorf("%w; check the project, caller visibility and hub.rule_proposals gate", apiError)
		}
		return apiError
	}
	if response.StatusCode != 0 && response.StatusCode != http.StatusOK {
		return withRequestID(fmt.Errorf("the Hub returned HTTP %d; expected HTTP 200", response.StatusCode), response)
	}
	if err != nil {
		return withRequestID(err, response)
	}
	return nil
}

func withRequestID(err error, response hub.Response) error {
	if response.RequestID != "" {
		return fmt.Errorf("%w; request ID %s", err, response.RequestID)
	}
	return err
}
