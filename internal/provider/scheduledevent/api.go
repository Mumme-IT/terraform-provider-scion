// Package scheduledevent implements project-scoped scheduled event observations
// and explicit one-shot scheduling actions.
package scheduledevent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/schedule"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func validUUID(id string) bool {
	return uuidPattern.MatchString(id) && id != "00000000-0000-0000-0000-000000000000"
}

func validateUUID(diagnostics *diag.Diagnostics, name string, value types.String, allowUnknown bool) {
	if !(allowUnknown && value.IsUnknown()) && !validUUID(value.ValueString()) {
		diagnostics.AddAttributeError(path.Root(name), "Invalid UUID", "Use a canonical lowercase UUID.")
	}
}

type address struct {
	project string
	id      string
}

func (a address) segments() []string {
	segments := []string{"projects", a.project, "scheduled-events"}
	if a.id != "" {
		segments = append(segments, a.id)
	}
	return segments
}

func (a address) String() string {
	if a.id == "" {
		return a.project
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

func (c *clientConfig) request(ctx context.Context, req hub.Request, into any, want int) (hub.Response, error) {
	if c.client == nil {
		return hub.Response{}, errors.New("configure the Scion provider before using scheduled events")
	}
	response, err := c.client.Do(ctx, req, into)
	if err != nil {
		return response, err
	}
	if response.StatusCode != want {
		return response, fmt.Errorf("unexpected Hub HTTP %d", response.StatusCode)
	}
	return response, nil
}

func (c *clientConfig) get(ctx context.Context, target address) (schedule.EventMetadata, error) {
	var event schedule.EventMetadata
	_, err := c.request(ctx, hub.Request{Method: http.MethodGet, Segments: target.segments()}, &event, http.StatusOK)
	if err != nil {
		return event, err
	}
	if err := event.Validate(target.project); err != nil {
		return event, err
	}
	if event.ID != target.id {
		return event, errors.New("the Hub returned a different scheduled event ID")
	}
	return event, nil
}

type eventPage struct {
	Events []schedule.EventMetadata `json:"events"`
	Next   string                   `json:"nextCursor"`
	Total  *int                     `json:"totalCount"`
	Scope  string                   `json:"scope"`
}

func (c *clientConfig) listEvents(ctx context.Context, target address) ([]schedule.EventState, string, error) {
	events := make([]schedule.EventState, 0)
	ids, cursors := map[string]bool{}, map[string]bool{}
	cursor, scope := "", ""
	var count *int
	countOmitted := false
	for {
		query := url.Values{"limit": {"200"}}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		var page eventPage
		_, err := c.request(ctx, hub.Request{Method: http.MethodGet, Segments: target.segments(), Query: query}, &page, http.StatusOK)
		if err != nil {
			return nil, "", err
		}
		if page.Scope == "" {
			page.Scope = "project"
		} else if page.Scope != "caller" {
			return nil, "", errors.New("the Hub returned an unknown scheduled event list scope")
		}
		if page.Events == nil || (cursor != "" && page.Scope != scope) {
			return nil, "", errors.New("the Hub returned an incomplete or inconsistent scheduled event list")
		}
		scope = page.Scope
		if scope == "project" && len(page.Events) == 0 && page.Next != "" {
			return nil, "", errors.New("the Hub returned an empty project scheduled event page with a continuation")
		}
		if page.Total == nil {
			// A zero count is omitted. For caller scope, the Hub also omits
			// the count when the per-row check filters out any store results.
			countOmitted = true
			if scope == "project" && (len(page.Events) != 0 || page.Next != "" || cursor != "") {
				return nil, "", errors.New("the Hub omitted the project scheduled event count")
			}
		} else {
			if *page.Total < 0 || (count != nil && *page.Total != *count) {
				return nil, "", errors.New("the Hub returned an inconsistent scheduled event count")
			}
			count = page.Total
		}
		for _, event := range page.Events {
			if err := event.Validate(target.project); err != nil {
				return nil, "", err
			}
			if ids[event.ID] {
				return nil, "", errors.New("the Hub returned a duplicate scheduled event across list pages")
			}
			ids[event.ID] = true
			events = append(events, event.State())
		}
		if count != nil && len(events) > *count {
			return nil, "", errors.New("the Hub returned more scheduled events than reported")
		}
		if page.Next == "" {
			if !countOmitted && count != nil && len(events) != *count {
				return nil, "", errors.New("the Hub returned an incomplete scheduled event list")
			}
			return events, scope, nil
		}
		if cursors[page.Next] {
			return nil, "", errors.New("the Hub repeated a scheduled event list cursor")
		}
		cursors[page.Next], cursor = true, page.Next
	}
}
