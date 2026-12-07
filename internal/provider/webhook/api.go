// Package webhook manages webhook endpoint configuration and reads Hub metadata.
package webhook

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

const (
	hubTokenAuth = "hub_token"
	hmacAuth     = "hmac"
)

type routingHints struct {
	TypePath    string `json:"typePath,omitempty"`
	SubjectPath string `json:"subjectPath,omitempty"`
	DedupPath   string `json:"dedupPath,omitempty"`
}

type rateLimit struct {
	PerSecond int64 `json:"perSecond,omitempty"`
	Burst     int64 `json:"burst,omitempty"`
}

type endpointSettings struct {
	Name                string       `json:"name"`
	Description         string       `json:"description,omitempty"`
	AllowProjectAgents  bool         `json:"allowProjectAgents,omitempty"`
	SignatureMode       string       `json:"signatureMode"`
	RoutingHints        routingHints `json:"routingHints,omitzero"`
	MaxBodyBytes        int64        `json:"maxBodyBytes"`
	RateLimit           rateLimit    `json:"rateLimit,omitzero"`
	ReplayWindowSeconds int64        `json:"replayWindowSeconds"`
	BoundLifetime       string       `json:"boundLifetime,omitempty"`
}

// Keep request and response allowlists separate from upstream DTOs that carry
// one-time secrets or an atomically created trigger.
type createRequest struct {
	endpointSettings
	Auth         string `json:"auth"`
	BoundAgentID string `json:"boundAgentId,omitempty"`
}

type endpointResponse struct {
	endpointSettings
	ID              string `json:"id"`
	ProjectID       string `json:"projectId"`
	URL             string `json:"url"`
	Auth            string `json:"auth"`
	ConfigVersion   int64  `json:"configVersion"`
	SecretVersion   *int64 `json:"secretVersion"`
	SecretRotatedAt string `json:"secretRotatedAt"`
	Status          string `json:"status"`
	BoundAgent      struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"boundAgent"`
	LastReceivedAt string `json:"lastReceivedAt"`
	ReceiveCount   *int64 `json:"receiveCount"`
	RejectCount    *int64 `json:"rejectCount"`
	CreatedBy      string `json:"createdBy"`
	CreatedAt      string `json:"createdAt"`
	UpdatedAt      string `json:"updatedAt"`
}

func (row endpointResponse) validate(projectID, id string) error {
	if row.ProjectID != projectID || !canonicalUUID.MatchString(row.ID) || (id != "" && row.ID != id) {
		return errors.New("the Hub did not return the expected webhook endpoint identity")
	}
	if row.Auth != hubTokenAuth && row.Auth != hmacAuth {
		return errors.New("the Hub returned an unsupported webhook endpoint authentication mode")
	}
	if row.Status != "active" && row.Status != "disabled" {
		return errors.New("the Hub returned an unsupported webhook endpoint status")
	}
	if row.SignatureMode != "body_only" && !validSignature(row.SignatureMode) {
		return errors.New("the Hub returned an unsupported webhook signature mode")
	}
	if row.Name == "" || row.URL == "" || row.ConfigVersion < 1 ||
		row.CreatedAt == "" || row.UpdatedAt == "" || row.MaxBodyBytes < 1 || row.ReplayWindowSeconds < 1 ||
		row.SecretVersion == nil || *row.SecretVersion < 0 ||
		row.ReceiveCount == nil || *row.ReceiveCount < 0 || row.RejectCount == nil || *row.RejectCount < 0 {
		return errors.New("the Hub returned incomplete webhook endpoint metadata")
	}
	if !validBinding(row.BoundAgent.ID, row.BoundLifetime) {
		return errors.New("the Hub returned an unsupported webhook endpoint binding")
	}
	return nil
}

func (row endpointResponse) manageable() error {
	if row.Auth != hubTokenAuth {
		return errors.New("Terraform manages only hub_token webhook endpoints; use a webhook endpoint data source to read HMAC metadata")
	}
	return nil
}

type routingPatch struct {
	TypePath    *string `json:"typePath,omitempty"`
	SubjectPath *string `json:"subjectPath,omitempty"`
	DedupPath   *string `json:"dedupPath,omitempty"`
}

type updateRequest struct {
	Description         *string       `json:"description,omitempty"`
	AllowProjectAgents  *bool         `json:"allowProjectAgents,omitempty"`
	SignatureMode       *string       `json:"signatureMode,omitempty"`
	RoutingHints        *routingPatch `json:"routingHints,omitempty"`
	MaxBodyBytes        *int64        `json:"maxBodyBytes,omitempty"`
	RateLimit           *rateLimit    `json:"rateLimit,omitempty"`
	ReplayWindowSeconds *int64        `json:"replayWindowSeconds,omitempty"`
	BoundAgentID        *string       `json:"boundAgentId,omitempty"`
	BoundLifetime       *string       `json:"boundLifetime,omitempty"`
}

func changed[T comparable](before, after T) *T {
	if before == after {
		return nil
	}
	return &after
}

func endpointPatch(before, after createRequest) updateRequest {
	patch := updateRequest{
		Description:         changed(before.Description, after.Description),
		AllowProjectAgents:  changed(before.AllowProjectAgents, after.AllowProjectAgents),
		SignatureMode:       changed(before.SignatureMode, after.SignatureMode),
		MaxBodyBytes:        changed(before.MaxBodyBytes, after.MaxBodyBytes),
		RateLimit:           changed(before.RateLimit, after.RateLimit),
		ReplayWindowSeconds: changed(before.ReplayWindowSeconds, after.ReplayWindowSeconds),
	}
	routing := routingPatch{
		TypePath:    changed(before.RoutingHints.TypePath, after.RoutingHints.TypePath),
		SubjectPath: changed(before.RoutingHints.SubjectPath, after.RoutingHints.SubjectPath),
		DedupPath:   changed(before.RoutingHints.DedupPath, after.RoutingHints.DedupPath),
	}
	if routing != (routingPatch{}) {
		patch.RoutingHints = &routing
	}
	if before.BoundAgentID != after.BoundAgentID || before.BoundLifetime != after.BoundLifetime {
		patch.BoundAgentID, patch.BoundLifetime = &after.BoundAgentID, &after.BoundLifetime
	}
	return patch
}

func endpointRoute(projectID string, item ...string) []string {
	return append([]string{"projects", projectID, "webhook-endpoints"}, item...)
}

func expectStatus(response hub.Response, err error, expected int) error {
	if err != nil {
		return err
	}
	if response.StatusCode == expected {
		return nil
	}
	detail := fmt.Sprintf("unexpected Hub HTTP %d; expected HTTP %d", response.StatusCode, expected)
	if response.RequestID != "" {
		detail += "; request ID " + response.RequestID
	}
	return errors.New(detail)
}

func readEndpoint(ctx context.Context, client *hub.Client, projectID, id string) (endpointResponse, error) {
	var row endpointResponse
	response, err := client.Do(ctx, hub.Request{Method: http.MethodGet, Segments: endpointRoute(projectID, id)}, &row)
	if err := expectStatus(response, err, http.StatusOK); err != nil {
		return row, err
	}
	return row, row.validate(projectID, id)
}

type endpointList struct {
	Scope string
	Rows  []endpointResponse
}

func listEndpoints(ctx context.Context, client *hub.Client, projectID string) (endpointList, error) {
	// Pinned Hub quota is 20 endpoints per project.
	const maxEndpoints = 20
	result := endpointList{Rows: make([]endpointResponse, 0)}
	seenCursors, seenIDs := map[string]bool{}, map[string]bool{}
	query := make(url.Values)
	var total int
	for pageNumber := range maxEndpoints {
		var page struct {
			Scope      string             `json:"scope"`
			Endpoints  []endpointResponse `json:"endpoints"`
			NextCursor string             `json:"nextCursor"`
			TotalCount *int               `json:"totalCount"`
		}
		response, err := client.Do(ctx, hub.Request{
			Method: http.MethodGet, Segments: endpointRoute(projectID), Query: query,
		}, &page)
		if err := expectStatus(response, err, http.StatusOK); err != nil {
			return endpointList{}, err
		}
		if page.Endpoints == nil || page.TotalCount == nil || *page.TotalCount < 0 || *page.TotalCount > maxEndpoints ||
			(page.Scope != "" && page.Scope != "caller") {
			return endpointList{}, errors.New("the Hub returned an incomplete or unsupported webhook endpoint list")
		}
		if pageNumber == 0 {
			total, result.Scope = *page.TotalCount, page.Scope
		}
		if *page.TotalCount != total || page.Scope != result.Scope {
			return endpointList{}, errors.New("webhook endpoint list scope or count changed during pagination")
		}
		for _, row := range page.Endpoints {
			if err := row.validate(projectID, ""); err != nil {
				return endpointList{}, err
			}
			if seenIDs[row.ID] {
				return endpointList{}, errors.New("the Hub returned a repeated webhook endpoint during pagination")
			}
			seenIDs[row.ID] = true
			result.Rows = append(result.Rows, row)
		}
		if page.NextCursor == "" && len(result.Rows) == total {
			slices.SortFunc(result.Rows, func(a, b endpointResponse) int { return strings.Compare(a.ID, b.ID) })
			return result, nil
		}
		if page.NextCursor == "" || len(page.Endpoints) == 0 || len(result.Rows) >= total || seenCursors[page.NextCursor] {
			return endpointList{}, errors.New("the Hub returned an inconsistent webhook endpoint list cursor or count")
		}
		seenCursors[page.NextCursor] = true
		query.Set("cursor", page.NextCursor)
	}
	return endpointList{}, errors.New("webhook endpoint list exceeded the pinned Hub pagination bound")
}

func endpointNotFound(err error) bool {
	var apiError *hub.APIError
	return errors.As(err, &apiError) && apiError.WebhookEndpointNotFound
}
