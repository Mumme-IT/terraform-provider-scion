// Package schedule implements Terraform's recurring Scion schedules.
package schedule

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
)

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func validUUID(id string) bool {
	return uuidPattern.MatchString(id) && id != "00000000-0000-0000-0000-000000000000"
}

type address struct {
	project string
	id      string
}

func (a address) segments(tail ...string) []string {
	parts := []string{"projects", a.project, "schedules"}
	if a.id != "" {
		parts = append(parts, a.id)
	}
	return append(parts, tail...)
}

func (a address) String() string {
	if a.id == "" {
		return "project " + a.project
	}
	return a.project + "/" + a.id
}

type clientConfig struct {
	client *hub.Client
}

func (c *clientConfig) configure(data any, diagnostics *diag.Diagnostics) {
	if data == nil {
		return
	}
	client, ok := data.(*hub.Client)
	if !ok || client == nil {
		diagnostics.AddError("Unexpected Scion provider configuration", "This operation requires a configured Hub client.")
		return
	}
	c.client = client
}

func addError(diagnostics *diag.Diagnostics, operation string, a address, err error) {
	diagnostics.AddError(operation, fmt.Sprintf("Schedule scope: %s. %s", a, err))
}

func request(ctx context.Context, client *hub.Client, req hub.Request, into any, success ...int) (hub.Response, error) {
	if client == nil {
		return hub.Response{}, errors.New("configure the Scion provider before using schedules")
	}
	response, err := client.Do(ctx, req, into)
	if err != nil {
		if !slices.Contains(success, response.StatusCode) || response.StatusCode == 0 {
			return response, err
		}
		return response, fmt.Errorf("%s: %w", responseLabel(response), err)
	}
	if !slices.Contains(success, response.StatusCode) {
		return response, fmt.Errorf("unexpected %s", responseLabel(response))
	}
	return response, nil
}

func responseLabel(response hub.Response) string {
	label := fmt.Sprintf("Hub HTTP %d", response.StatusCode)
	if response.RequestID != "" {
		label += " (request ID " + response.RequestID + ")"
	}
	return label
}

type metadata struct {
	ID            string     `json:"id"`
	Project       string     `json:"projectId"`
	Name          string     `json:"name"`
	Cron          string     `json:"cronExpr"`
	Zone          string     `json:"timeZone"`
	EventType     string     `json:"eventType"`
	Status        string     `json:"status"`
	StatusReason  string     `json:"statusReason"`
	NextRun       *time.Time `json:"nextRunAt"`
	LastRun       *time.Time `json:"lastRunAt"`
	LastRunStatus string     `json:"lastRunStatus"`
	RunCount      int64      `json:"runCount"`
	ErrorCount    int64      `json:"errorCount"`
}

func (m metadata) check(a address) error {
	if !validUUID(m.ID) || (a.id != "" && a.id != m.ID) || m.Project != a.project {
		return errors.New("the Hub response did not identify a schedule in the requested scope")
	}
	if m.Name == "" || m.Cron == "" || m.EventType == "" {
		return errors.New("the Hub response omitted schedule definition metadata")
	}
	switch m.Status {
	case "active", "paused", "deleted":
	default:
		return errors.New("the Hub returned an unknown schedule status")
	}
	switch m.StatusReason {
	case "", "creator_deleted", "cron_zone_unsupported", "target_deleted":
	default:
		return errors.New("the Hub returned an unknown schedule status reason")
	}
	switch m.LastRunStatus {
	case "", "success", "error", "skipped":
	default:
		return errors.New("the Hub returned an unknown last-run status")
	}
	if m.RunCount < 0 || m.ErrorCount < 0 {
		return errors.New("the Hub returned invalid schedule counters")
	}
	return nil
}

type remoteSchedule struct {
	metadata
	Payload string `json:"payload"`
}

func getSchedule(ctx context.Context, client *hub.Client, a address, into any) (hub.Response, error) {
	return request(ctx, client, hub.Request{Method: http.MethodGet, Segments: a.segments()}, into, http.StatusOK)
}

func getMetadata(ctx context.Context, client *hub.Client, a address) (metadata, error) {
	var item metadata
	if _, err := getSchedule(ctx, client, a, &item); err != nil {
		return metadata{}, err
	}
	return item, item.check(a)
}

type page[T any] struct {
	items []T
	next  string
	total *int
	scope string
}

func collectPages[T any](load func(string) (page[T], error), identity func(T) (string, error)) ([]T, string, error) {
	var result []T
	ids, cursors := map[string]bool{}, map[string]bool{}
	cursor, scope := "", ""
	var total *int
	for range 1000 {
		current, err := load(cursor)
		if err != nil {
			return nil, "", err
		}
		if current.items == nil || (cursor != "" && current.scope != scope) ||
			(current.next != "" && len(current.items) == 0) ||
			(len(current.items) > 0 && current.total == nil) {
			return nil, "", errors.New("the Hub returned an incomplete or inconsistent list")
		}
		scope = current.scope
		if current.total != nil {
			if *current.total < 0 || (total != nil && *current.total != *total) {
				return nil, "", errors.New("the Hub changed the list count during pagination")
			}
			total = current.total
		}
		for _, item := range current.items {
			id, err := identity(item)
			if err != nil {
				return nil, "", err
			}
			if ids[id] {
				return nil, "", errors.New("the Hub returned a duplicate item across list pages")
			}
			ids[id] = true
			result = append(result, item)
		}
		if current.next == "" {
			if total != nil && *total != len(result) {
				return nil, "", errors.New("the Hub returned an incomplete list")
			}
			return result, scope, nil
		}
		if cursors[current.next] {
			return nil, "", errors.New("the Hub repeated a list cursor")
		}
		cursors[current.next] = true
		cursor = current.next
	}
	return nil, "", errors.New("the Hub list exceeded the pagination limit")
}

func listSchedules(ctx context.Context, client *hub.Client, a address, name string) ([]metadata, string, error) {
	return collectPages(func(cursor string) (page[metadata], error) {
		var result struct {
			Schedules []metadata `json:"schedules"`
			Next      string     `json:"nextCursor"`
			Total     *int       `json:"totalCount"`
			Scope     string     `json:"scope"`
		}
		query := url.Values{}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		if name != "" {
			query.Set("name", name)
		}
		_, err := request(ctx, client, hub.Request{Method: http.MethodGet, Segments: a.segments(), Query: query}, &result, http.StatusOK)
		return page[metadata]{result.Schedules, result.Next, result.Total, result.Scope}, err
	}, func(item metadata) (string, error) {
		return item.ID, item.check(a)
	})
}

func uncertainWrite(response hub.Response, err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	return response.StatusCode == 0 || response.StatusCode >= 500 ||
		response.StatusCode >= 200 && response.StatusCode < 300
}
