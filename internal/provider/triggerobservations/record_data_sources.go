package triggerobservations

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
)

var errRecordScope = errors.New("The Hub returned an invalid row or a row outside the requested scope.")

type triggerState struct {
	projectInput
	TriggerID string         `tfsdk:"trigger_id"`
	Trigger   *triggerRecord `tfsdk:"trigger"`
}

// NewTriggerDataSource returns the data source for one trigger.
func NewTriggerDataSource() datasource.DataSource {
	attrs := projectAttributes()
	attrs["trigger_id"] = schema.StringAttribute{Required: true, Description: "Hub trigger UUID."}
	attrs["trigger"] = schema.SingleNestedAttribute{Computed: true, Attributes: triggerAttributes()}
	return &dataSource[triggerState]{
		schema: schema.Schema{Description: "Reads metadata for one trigger.", Attributes: attrs},
		read: func(ctx context.Context, client *hub.Client, state *triggerState) error {
			if err := validateID(state.TriggerID, "trigger_id"); err != nil {
				return err
			}
			route, err := state.route("triggers", strings.ToLower(state.TriggerID))
			if err != nil {
				return err
			}
			if err := get(ctx, client, route, nil, &state.Trigger); err != nil {
				return err
			}
			if state.Trigger == nil || !state.Trigger.valid(state.ProjectID) || !sameID(state.TriggerID, state.Trigger.ID) {
				return errRecordScope
			}
			state.Trigger.sanitize()
			return nil
		},
	}
}

type sourceFilters struct {
	Source   *string `tfsdk:"source"`
	SourceID *string `tfsdk:"source_id"`
	Status   *string `tfsdk:"status"`
}

func sourceFilterAttributes(attrs map[string]schema.Attribute) {
	attrs["source"] = schema.StringAttribute{Optional: true, Description: "Filter by source kind: github or webhook."}
	attrs["source_id"] = schema.StringAttribute{Optional: true, Description: "Filter by source identifier."}
	attrs["status"] = schema.StringAttribute{Optional: true, Description: "Filter by Hub status."}
}

type triggersState struct {
	projectInput
	pageState
	sourceFilters
	Name     *string         `tfsdk:"name"`
	Triggers []triggerRecord `tfsdk:"triggers"`
}

// NewTriggersDataSource returns the paginated trigger catalog data source.
func NewTriggersDataSource() datasource.DataSource {
	attrs := pagedAttributes()
	sourceFilterAttributes(attrs)
	attrs["name"] = schema.StringAttribute{Optional: true, Description: "Filter by exact trigger name."}
	attrs["triggers"] = listOfObjects(triggerAttributes())
	return &dataSource[triggersState]{
		name: "s", schema: schema.Schema{Description: "Lists trigger metadata visible to the caller.", Attributes: attrs},
		read: readTriggers,
	}
}

func readTriggers(ctx context.Context, client *hub.Client, state *triggersState) error {
	route, err := state.route("triggers")
	if err != nil {
		return err
	}
	query := filterQuery(map[string]*string{"name": state.Name, "source": state.Source, "sourceId": state.SourceID, "status": state.Status})
	if err := filterStatus(query.Get("status"), triggerStatuses); err != nil {
		return err
	}
	state.Triggers, err = collect(ctx, client, route, query, &state.pageState, triggersPage, func(row triggerRecord) (string, error) {
		if !row.valid(state.ProjectID) || !matches(query.Get("name"), row.Name) || !matches(query.Get("source"), row.Source.Kind) ||
			!matches(query.Get("sourceId"), optionalText(row.Source.ID)) || !matches(query.Get("status"), row.Status) {
			return "", errRecordScope
		}
		return row.ID, nil
	})
	for i := range state.Triggers {
		state.Triggers[i].sanitize()
	}
	return err
}

func triggersPage(ctx context.Context, client *hub.Client, route []string, query url.Values) (pageInfo, []triggerRecord, error) {
	var page struct {
		pageInfo
		Rows []triggerRecord `json:"triggers"`
	}
	err := get(ctx, client, route, query, &page)
	return page.pageInfo, page.Rows, err
}

type eventState struct {
	projectInput
	EventID string       `tfsdk:"event_id"`
	Event   *eventRecord `tfsdk:"event"`
}

// NewTriggerEventDataSource returns the data source for one trigger event.
func NewTriggerEventDataSource() datasource.DataSource {
	attrs := projectAttributes()
	attrs["event_id"] = schema.StringAttribute{Required: true, Description: "Hub trigger event UUID."}
	attrs["event"] = schema.SingleNestedAttribute{Computed: true, Attributes: eventAttributes()}
	return &dataSource[eventState]{
		name: "_event", schema: schema.Schema{Description: "Reads one trigger event's metadata. Payload and headers are discarded.", Attributes: attrs},
		read: func(ctx context.Context, client *hub.Client, state *eventState) error {
			if err := validateID(state.EventID, "event_id"); err != nil {
				return err
			}
			route, err := state.route("trigger-events", strings.ToLower(state.EventID))
			if err != nil {
				return err
			}
			if err := get(ctx, client, route, nil, &state.Event); err != nil {
				return err
			}
			if state.Event == nil || !state.Event.valid(state.ProjectID, time.Time{}) || !sameID(state.EventID, state.Event.ID) {
				return errRecordScope
			}
			state.Event.sanitize()
			return nil
		},
	}
}

type eventsState struct {
	projectInput
	pageState
	sourceFilters
	Since  *string       `tfsdk:"since"`
	Events []eventRecord `tfsdk:"events"`
}

// NewTriggerEventsDataSource returns the paginated trigger event data source.
func NewTriggerEventsDataSource() datasource.DataSource {
	attrs := pagedAttributes()
	sourceFilterAttributes(attrs)
	attrs["source_id"] = schema.StringAttribute{Optional: true, Description: "Filter by source identifier or webhook endpoint name."}
	attrs["since"] = schema.StringAttribute{Optional: true, Description: "Include events received at or after this RFC3339 timestamp."}
	attrs["events"] = listOfObjects(eventAttributes())
	return &dataSource[eventsState]{
		name: "_events", schema: schema.Schema{Description: "Lists event metadata visible to the caller.", Attributes: attrs},
		read: readEvents,
	}
}

func readEvents(ctx context.Context, client *hub.Client, state *eventsState) error {
	route, err := state.route("trigger-events")
	if err != nil {
		return err
	}
	query := filterQuery(map[string]*string{"source": state.Source, "sourceId": state.SourceID, "status": state.Status, "since": state.Since})
	if err := filterStatus(query.Get("status"), eventStatuses); err != nil {
		return err
	}
	since, err := sinceFilter(query)
	if err != nil {
		return err
	}
	sourceID := query.Get("sourceId")
	canResolveEndpoint := !uuidPattern.MatchString(sourceID)
	var resolvedSourceID string
	state.Events, err = collect(ctx, client, route, query, &state.pageState, eventsPage, func(row eventRecord) (string, error) {
		if !row.valid(state.ProjectID, since) || !matches(query.Get("source"), row.Source.Kind) ||
			!matches(query.Get("status"), row.Status) {
			return "", errRecordScope
		}
		if sourceID != "" {
			// The Hub may resolve a webhook endpoint name before applying its source ID filter.
			actual := optionalText(row.Source.ID)
			resolvedName := canResolveEndpoint && row.Source.Kind == "webhook" && uuidPattern.MatchString(actual)
			if (!sameID(sourceID, actual) && !resolvedName) || !matches(resolvedSourceID, actual) {
				return "", errRecordScope
			}
			resolvedSourceID = actual
		}
		return row.ID, nil
	})
	for i := range state.Events {
		state.Events[i].sanitize()
	}
	return err
}

func eventsPage(ctx context.Context, client *hub.Client, route []string, query url.Values) (pageInfo, []eventRecord, error) {
	var page struct {
		pageInfo
		Rows []eventRecord `json:"events"`
	}
	err := get(ctx, client, route, query, &page)
	return page.pageInfo, page.Rows, err
}

type historyState struct {
	projectInput
	pageState
	TriggerID string       `tfsdk:"trigger_id"`
	Fires     []fireRecord `tfsdk:"fires"`
}

// NewTriggerHistoryDataSource returns the fire history data source for one trigger.
func NewTriggerHistoryDataSource() datasource.DataSource {
	attrs := pagedAttributes()
	attrs["trigger_id"] = schema.StringAttribute{Required: true, Description: "Hub trigger UUID."}
	attrs["fires"] = listOfObjects(fireAttributes())
	return &dataSource[historyState]{
		name: "_history", schema: schema.Schema{Description: "Lists fire metadata for one trigger.", Attributes: attrs},
		read: func(ctx context.Context, client *hub.Client, state *historyState) error {
			if err := validateID(state.TriggerID, "trigger_id"); err != nil {
				return err
			}
			route, err := state.route("triggers", strings.ToLower(state.TriggerID), "history")
			if err != nil {
				return err
			}
			state.Fires, err = readFirePages(ctx, client, route, make(url.Values), &state.pageState, state.ProjectID, state.TriggerID, time.Time{})
			return err
		},
	}
}

type firesState struct {
	projectInput
	pageState
	TriggerID *string      `tfsdk:"trigger_id"`
	EventID   *string      `tfsdk:"event_id"`
	Status    *string      `tfsdk:"status"`
	Since     *string      `tfsdk:"since"`
	Fires     []fireRecord `tfsdk:"fires"`
}

// NewTriggerFiresDataSource returns the paginated project fire data source.
func NewTriggerFiresDataSource() datasource.DataSource {
	attrs := pagedAttributes()
	attrs["trigger_id"] = schema.StringAttribute{Optional: true, Description: "Filter by trigger UUID or name."}
	attrs["event_id"] = schema.StringAttribute{Optional: true, Description: "Filter by trigger event UUID."}
	attrs["status"] = schema.StringAttribute{Optional: true, Description: "Filter by fire status."}
	attrs["since"] = schema.StringAttribute{Optional: true, Description: "Include fires started at or after this RFC3339 timestamp."}
	attrs["fires"] = listOfObjects(fireAttributes())
	return &dataSource[firesState]{
		name: "_fires", schema: schema.Schema{Description: "Lists fire metadata visible to the caller.", Attributes: attrs},
		read: readFires,
	}
}

func readFires(ctx context.Context, client *hub.Client, state *firesState) error {
	route, err := state.route("trigger-fires")
	if err != nil {
		return err
	}
	query := filterQuery(map[string]*string{"triggerId": state.TriggerID, "eventId": state.EventID, "status": state.Status, "since": state.Since})
	if eventID := query.Get("eventId"); eventID != "" {
		if err := validateID(eventID, "event_id"); err != nil {
			return err
		}
		query.Set("eventId", strings.ToLower(eventID))
	}
	triggerID := query.Get("triggerId")
	if uuidPattern.MatchString(triggerID) {
		query.Set("triggerId", strings.ToLower(triggerID))
	}
	if err := filterStatus(query.Get("status"), fireStatuses); err != nil {
		return err
	}
	since, err := sinceFilter(query)
	if err != nil {
		return err
	}
	state.Fires, err = readFirePages(ctx, client, route, query, &state.pageState, state.ProjectID, triggerID, since)
	return err
}

func readFirePages(ctx context.Context, client *hub.Client, route []string, query url.Values, state *pageState,
	projectID, triggerID string, since time.Time,
) ([]fireRecord, error) {
	byTriggerName := triggerID != "" && !uuidPattern.MatchString(triggerID)
	if byTriggerName {
		triggerID = ""
	}
	rows, err := collect(ctx, client, route, query, state, firesPage, func(row fireRecord) (string, error) {
		eventID := query.Get("eventId")
		if !row.valid(projectID, since) || !matches(query.Get("status"), row.Status) ||
			(eventID != "" && !sameID(eventID, row.EventID)) || (triggerID != "" && !sameID(triggerID, row.TriggerID)) {
			return "", errRecordScope
		}
		if byTriggerName {
			triggerID = row.TriggerID
		}
		return row.ID, nil
	})
	for i := range rows {
		rows[i].sanitize()
	}
	return rows, err
}

func firesPage(ctx context.Context, client *hub.Client, route []string, query url.Values) (pageInfo, []fireRecord, error) {
	var page struct {
		pageInfo
		Rows []fireRecord `json:"fires"`
	}
	err := get(ctx, client, route, query, &page)
	return page.pageInfo, page.Rows, err
}
