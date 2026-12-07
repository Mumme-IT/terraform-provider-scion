// Package experiments implements Scion's experiment catalog and per-name overrides.
package experiments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

// Scion v0.4.0-preview.6 (8333e761), pkg/experiments/registry.go.
var experimentName = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)

type adminExperiment struct {
	Default  bool  `tfsdk:"default"`
	Override *bool `tfsdk:"override"`
	Enabled  bool  `tfsdk:"enabled"`
}

type adminSnapshot struct {
	Revision         int64
	Malformed        bool
	Experiments      map[string]adminExperiment
	UnknownOverrides map[string]bool
	RequestID        string
}

type adminResponse struct {
	Revision    *int64 `json:"revision"`
	Malformed   *bool  `json:"malformed"`
	Experiments []struct {
		Name     string          `json:"name"`
		Default  *bool           `json:"default"`
		Override json.RawMessage `json:"override"`
		Enabled  *bool           `json:"enabled"`
	} `json:"experiments"`
	UnknownOverrides map[string]*bool `json:"unknown_overrides"`
}

type overrideRequest struct {
	Overrides        map[string]*bool `json:"overrides"`
	ExpectedRevision int64            `json:"expected_revision"`
}

func readLimited(ctx context.Context, client *hub.Client) (map[string]bool, error) {
	var response struct {
		Experiments map[string]*bool `json:"experiments"`
	}
	requestID, err := experimentRequest(ctx, client, hub.Request{
		Method:   http.MethodGet,
		Segments: []string{"experiments"},
	}, &response)
	if err != nil {
		return nil, err
	}
	flags, err := readFlags(response.Experiments)
	return flags, withRequestID(err, requestID)
}

func readAdmin(ctx context.Context, client *hub.Client) (adminSnapshot, error) {
	return requestAdmin(ctx, client, http.MethodGet, nil)
}

func writeOverride(ctx context.Context, client *hub.Client, name string, value *bool, revision int64) (adminSnapshot, error) {
	snapshot, err := requestAdmin(ctx, client, http.MethodPut, overrideRequest{
		Overrides:        map[string]*bool{name: value},
		ExpectedRevision: revision,
	})
	if err != nil {
		var apiErr *hub.APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict && apiErr.Code == "revision_conflict" {
			return adminSnapshot{}, fmt.Errorf("%w. Refresh and create a new plan; the provider did not retry", err)
		}
		return adminSnapshot{}, err
	}

	entry, err := snapshot.registered(name)
	if err != nil {
		return adminSnapshot{}, err
	}
	matchesOverride := entry.Override == value ||
		(entry.Override != nil && value != nil && *entry.Override == *value)
	if snapshot.Revision <= revision || !matchesOverride {
		return adminSnapshot{}, withRequestID(errors.New("the write response did not confirm the requested override and a newer revision"), snapshot.RequestID)
	}
	return snapshot, nil
}

func requestAdmin(ctx context.Context, client *hub.Client, method string, body any) (adminSnapshot, error) {
	var response adminResponse
	requestID, err := experimentRequest(ctx, client, hub.Request{
		Method:   method,
		Segments: []string{"admin", "experiments"},
		Body:     body,
	}, &response)
	if err != nil {
		return adminSnapshot{}, err
	}
	if response.Revision == nil || *response.Revision < 0 || response.Malformed == nil || response.Experiments == nil {
		return adminSnapshot{}, withRequestID(errors.New("the Hub did not return a complete admin experiment snapshot"), requestID)
	}
	unknown, err := readFlags(response.UnknownOverrides)
	if err != nil {
		return adminSnapshot{}, withRequestID(err, requestID)
	}
	entries := make(map[string]adminExperiment, len(response.Experiments))
	for _, row := range response.Experiments {
		_, duplicate := entries[row.Name]
		_, listedAsUnknown := unknown[row.Name]
		if !experimentName.MatchString(row.Name) || duplicate || listedAsUnknown ||
			row.Default == nil || row.Enabled == nil || row.Override == nil {
			return adminSnapshot{}, withRequestID(errors.New("the Hub returned an incomplete or ambiguous admin experiment entry"), requestID)
		}
		var override *bool
		if err := json.Unmarshal(row.Override, &override); err != nil {
			return adminSnapshot{}, withRequestID(errors.New("the Hub returned an invalid experiment override"), requestID)
		}
		entries[row.Name] = adminExperiment{Default: *row.Default, Override: override, Enabled: *row.Enabled}
	}

	return adminSnapshot{
		Revision:         *response.Revision,
		Malformed:        *response.Malformed,
		Experiments:      entries,
		UnknownOverrides: unknown,
		RequestID:        requestID,
	}, nil
}

func (s adminSnapshot) registered(name string) (adminExperiment, error) {
	if s.Malformed {
		return adminExperiment{}, withRequestID(errors.New("the Hub's stored experiment settings are malformed; ask an administrator to inspect them"), s.RequestID)
	}
	entry, ok := s.Experiments[name]
	if !ok {
		return adminExperiment{}, withRequestID(errors.New("the name is not in the Hub's active experiment registry; override absence cannot be confirmed"), s.RequestID)
	}
	return entry, nil
}

func readFlags(flags map[string]*bool) (map[string]bool, error) {
	if flags == nil {
		return nil, errors.New("the Hub did not return an experiment flag map")
	}
	values := make(map[string]bool, len(flags))
	for name, value := range flags {
		if !experimentName.MatchString(name) || value == nil {
			return nil, errors.New("the Hub returned an invalid experiment flag")
		}
		values[name] = *value
	}
	return values, nil
}

func experimentRequest(ctx context.Context, client *hub.Client, request hub.Request, result any) (string, error) {
	if client == nil {
		return "", errors.New("configure the Scion provider before accessing experiments")
	}
	response, err := client.Do(ctx, request, result)
	if response.StatusCode >= 200 && response.StatusCode < 300 && response.StatusCode != http.StatusOK {
		err = fmt.Errorf("the Hub returned HTTP %d; expected HTTP 200", response.StatusCode)
	}
	var apiErr *hub.APIError
	if !errors.As(err, &apiErr) {
		err = withRequestID(err, response.RequestID)
	}
	return response.RequestID, err
}

func withRequestID(err error, requestID string) error {
	if err != nil && requestID != "" {
		return fmt.Errorf("%w; request ID %s", err, requestID)
	}
	return err
}
