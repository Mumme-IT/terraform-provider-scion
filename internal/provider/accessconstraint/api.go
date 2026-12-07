package accessconstraint

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

func validUUID(id string) bool {
	return id != "00000000-0000-0000-0000-000000000000" && uuidPattern.MatchString(id)
}

func validRevision(raw string) bool {
	revision, err := strconv.ParseInt(raw, 10, 64)
	return err == nil && revision > 0 && strconv.FormatInt(revision, 10) == raw
}

func requireExperiment(ctx context.Context, client *hub.Client) error {
	const name = "hub.access_constraints"
	var response struct {
		Experiments map[string]*bool `json:"experiments"`
	}
	requestID, err := get(ctx, client, []string{"experiments"}, nil, &response)
	if err != nil {
		return fmt.Errorf("cannot verify %s: %w", name, err)
	}
	enabled := response.Experiments[name]
	if enabled == nil {
		return withRequestID("the authenticated Hub experiment view did not report "+name, requestID)
	}
	if !*enabled {
		return withRequestID(name+" is disabled; the Hub hides access constraint administration routes", requestID)
	}
	return nil
}

func get(ctx context.Context, client *hub.Client, segments []string, query url.Values, result any) (string, error) {
	if client == nil {
		return "", errors.New("configure the Scion provider before reading access constraints")
	}
	response, err := client.Do(ctx, hub.Request{Method: http.MethodGet, Segments: segments, Query: query}, result)
	switch response.StatusCode {
	case http.StatusNotFound:
		return response.RequestID, withRequestID("HTTP 404: the Hub route or target is unavailable, hidden, or absent", response.RequestID)
	case http.StatusOK:
		if err != nil {
			return response.RequestID, withRequestID(err.Error(), response.RequestID)
		}
		return response.RequestID, nil
	default:
		if err != nil {
			return response.RequestID, err
		}
		return response.RequestID, withRequestID(fmt.Sprintf("the Hub returned HTTP %d; expected HTTP 200", response.StatusCode), response.RequestID)
	}
}

func withRequestID(message, requestID string) error {
	if requestID != "" {
		message += "; request ID " + requestID
	}
	return errors.New(message)
}

type page[T any] struct {
	Items      []T             `json:"items"`
	NextToken  json.RawMessage `json:"nextPageToken"`
	TotalCount *int            `json:"totalCount"`
	CountExact *bool           `json:"totalCountExact"`
	Retention  *struct {
		MaxRows int `json:"maxRows"`
	} `json:"retention"`
}

// readPages checks consistency without assuming that cursors provide snapshot isolation.
func readPages[Wire, State any](
	ctx context.Context, client *hub.Client, segments []string, query url.Values, pageSize, retentionLimit int,
	convert func(Wire) (string, State, error),
) ([]State, error) {
	if err := requireExperiment(ctx, client); err != nil {
		return nil, err
	}
	rows := make([]State, 0)
	ids, tokens := make(map[string]bool), make(map[string]bool)
	total := -1
	query.Set("pageSize", strconv.Itoa(pageSize))
	for {
		var current page[Wire]
		requestID, err := get(ctx, client, segments, query, &current)
		if err != nil {
			return nil, err
		}
		if current.Items == nil || current.TotalCount == nil || *current.TotalCount < 0 || len(current.Items) > pageSize {
			return nil, withRequestID("the Hub returned an incomplete or invalid page", requestID)
		}
		if retentionLimit > 0 && (current.CountExact == nil || !*current.CountExact ||
			current.Retention == nil || current.Retention.MaxRows != retentionLimit || *current.TotalCount > retentionLimit) {
			return nil, withRequestID("the Hub did not confirm the retained audit count and limit", requestID)
		}
		if total == -1 {
			total = *current.TotalCount
		}
		if *current.TotalCount != total || len(current.Items) > total-len(rows) {
			return nil, withRequestID("the Hub returned an inconsistent total count across pages", requestID)
		}
		for _, item := range current.Items {
			id, row, err := convert(item)
			if err != nil {
				return nil, withRequestID(err.Error(), requestID)
			}
			if ids[id] {
				return nil, withRequestID("the Hub returned a duplicate row across pages", requestID)
			}
			ids[id] = true
			rows = append(rows, row)
		}
		var token *string
		if current.NextToken != nil && (json.Unmarshal(current.NextToken, &token) != nil || token == nil) {
			return nil, withRequestID("the Hub returned an invalid page cursor", requestID)
		}
		if token == nil || *token == "" {
			if len(rows) != total {
				return nil, withRequestID("the Hub ended pagination before the reported total count", requestID)
			}
			return rows, nil
		}
		if len(current.Items) == 0 || len(rows) == total || tokens[*token] {
			return nil, withRequestID("the Hub returned a nonprogressing page cursor", requestID)
		}
		tokens[*token] = true
		query.Set("pageToken", *token)
	}
}
