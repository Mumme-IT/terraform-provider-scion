// Package broker manages Scion runtime broker metadata and project provider links.
package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// RuntimeBroker contains read-only metadata from the Hub's runtime broker list.
type RuntimeBroker struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	Status          string            `json:"status"`
	ConnectionState string            `json:"connectionState"`
	LastHeartbeat   time.Time         `json:"lastHeartbeat"`
	Labels          map[string]string `json:"labels"`
	AutoProvide     bool              `json:"autoProvide"`
	AdminManaged    bool              `json:"adminManaged"`
	PolicyEligible  *bool             `json:"policyEligible"`
}

// ProjectProvider is one explicit link returned by the project providers list.
// The link does not prove that the broker is online or able to dispatch agents.
type ProjectProvider struct {
	ProjectID      string    `json:"projectId"`
	BrokerID       string    `json:"brokerId"`
	BrokerName     string    `json:"brokerName"`
	LocalPath      string    `json:"localPath"`
	Status         string    `json:"status"`
	LastSeen       time.Time `json:"lastSeen"`
	LinkedBy       string    `json:"linkedBy"`
	LinkedAt       time.Time `json:"linkedAt"`
	AdminManaged   bool      `json:"adminManaged"`
	PolicyEligible *bool     `json:"policyEligible"`
}

// LookupRuntimeBroker finds a broker by canonical UUID in the caller's visible
// runtime inventory. A missing row is an error because the list masks unreadable
// brokers. Offline brokers are returned normally.
func LookupRuntimeBroker(ctx context.Context, client *hub.Client, brokerID string) (*RuntimeBroker, error) {
	if !canonicalUUID.MatchString(brokerID) {
		return nil, errors.New("broker_id must be a canonical lowercase UUID")
	}
	brokers, err := listRuntimeBrokers(ctx, client)
	if err != nil {
		return nil, err
	}
	for _, broker := range brokers {
		if broker.ID == brokerID {
			return &broker, nil
		}
	}
	return nil, fmt.Errorf("runtime broker %s is not visible in the Hub list; it may be absent or inaccessible", brokerID)
}

type resultFlags struct {
	Error     json.RawMessage   `json:"error"`
	Warnings  []json.RawMessage `json:"warnings"`
	Partial   bool              `json:"partial"`
	Truncated bool              `json:"truncated"`
}

func (r resultFlags) incomplete() bool {
	return (r.Error != nil && string(r.Error) != "null") || len(r.Warnings) != 0 || r.Partial || r.Truncated
}

func listRuntimeBrokers(ctx context.Context, client *hub.Client) ([]RuntimeBroker, error) {
	result := make([]RuntimeBroker, 0)
	cursors := make(map[string]bool)
	ids := make(map[string]bool)
	query := make(url.Values)
	for {
		var page struct {
			resultFlags
			Brokers    []RuntimeBroker `json:"brokers"`
			NextCursor json.RawMessage `json:"nextCursor"`
		}
		err := request(ctx, client, hub.Request{
			Method: http.MethodGet, Segments: []string{"runtime-brokers"}, Query: query,
		}, http.StatusOK, &page)
		if err != nil {
			return nil, fmt.Errorf("cannot list runtime brokers: %w", err)
		}
		if page.Brokers == nil || page.incomplete() {
			return nil, errors.New("Hub returned an incomplete runtime broker list")
		}
		for _, broker := range page.Brokers {
			if !canonicalUUID.MatchString(broker.ID) || ids[broker.ID] {
				return nil, errors.New("Hub returned an invalid or duplicate runtime broker ID")
			}
			ids[broker.ID] = true
			result = append(result, broker)
		}

		if page.NextCursor == nil {
			return result, nil
		}
		var cursor *string
		if err := json.Unmarshal(page.NextCursor, &cursor); err != nil || cursor == nil {
			return nil, errors.New("Hub returned an invalid runtime broker cursor")
		}
		if *cursor == "" {
			return result, nil
		}
		if cursors[*cursor] {
			return nil, errors.New("Hub repeated a runtime broker cursor")
		}
		cursors[*cursor] = true
		query.Set("cursor", *cursor)
	}
}

// LookupProjectProvider reads the complete authorized list for one exact
// project. It returns nil, nil only when that list confirms no explicit link.
// An auto-provided broker can be eligible without an explicit link.
func LookupProjectProvider(ctx context.Context, client *hub.Client, projectID, brokerID string) (*ProjectProvider, error) {
	if !canonicalUUID.MatchString(projectID) || !canonicalUUID.MatchString(brokerID) {
		return nil, errors.New("project_id and broker_id must be canonical lowercase UUIDs")
	}
	var list struct {
		resultFlags
		Providers  []ProjectProvider `json:"providers"`
		NextCursor json.RawMessage   `json:"nextCursor"`
	}
	err := request(ctx, client, hub.Request{
		Method: http.MethodGet, Segments: providerCollection(projectID),
	}, http.StatusOK, &list)
	if err != nil {
		return nil, fmt.Errorf("cannot list providers for project %s: %w", projectID, err)
	}
	// This route verifies the parent and project.read before returning all
	// explicit links; it does not paginate or mask individual links.
	if list.Providers == nil || list.NextCursor != nil || list.incomplete() {
		return nil, fmt.Errorf("Hub returned an incomplete provider list for project %s", projectID)
	}
	var match *ProjectProvider
	ids := make(map[string]bool, len(list.Providers))
	for _, link := range list.Providers {
		if link.ProjectID != projectID || !canonicalUUID.MatchString(link.BrokerID) || ids[link.BrokerID] {
			return nil, fmt.Errorf("Hub returned a provider with an invalid, out-of-scope or duplicate identity for project %s", projectID)
		}
		ids[link.BrokerID] = true
		if link.BrokerID == brokerID {
			match = &link
		}
	}
	return match, nil
}

func providerCollection(projectID string) []string {
	return []string{"projects", projectID, "providers"}
}

func request(ctx context.Context, client *hub.Client, req hub.Request, want int, target any) error {
	if client == nil {
		return errors.New("configure the Scion provider before contacting the Hub")
	}
	resp, err := client.Do(ctx, req, target)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if resp.StatusCode != want {
			err = fmt.Errorf("unexpected Hub response: HTTP %d, expected %d", resp.StatusCode, want)
		}
		if err != nil && resp.RequestID != "" {
			return fmt.Errorf("%w (request ID: %s)", err, resp.RequestID)
		}
	}
	return err
}
