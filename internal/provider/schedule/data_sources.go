package schedule

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func NewDataSource() datasource.DataSource        { return &dataSource{kind: "schedule"} }
func NewListDataSource() datasource.DataSource    { return &dataSource{kind: "schedules"} }
func NewHistoryDataSource() datasource.DataSource { return &dataSource{kind: "schedule_history"} }

type dataSource struct {
	clientConfig
	kind string
}

var _ datasource.DataSourceWithConfigure = (*dataSource)(nil)

func (d *dataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + d.kind
}

func (d *dataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.configure(req.ProviderData, &resp.Diagnostics)
}

type scheduleState struct {
	Project       types.String `tfsdk:"project_id"`
	ID            types.String `tfsdk:"id"`
	Name          types.String `tfsdk:"name"`
	Cron          types.String `tfsdk:"cron_expr"`
	Zone          types.String `tfsdk:"time_zone"`
	EventType     types.String `tfsdk:"event_type"`
	Status        types.String `tfsdk:"status"`
	StatusReason  types.String `tfsdk:"status_reason"`
	NextRun       types.String `tfsdk:"next_run_at"`
	LastRun       types.String `tfsdk:"last_run_at"`
	LastRunStatus types.String `tfsdk:"last_run_status"`
	RunCount      types.Int64  `tfsdk:"run_count"`
	ErrorCount    types.Int64  `tfsdk:"error_count"`
}

var metadataStrings = [...]string{
	"project_id", "id", "name", "cron_expr", "time_zone", "event_type", "status",
	"status_reason", "next_run_at", "last_run_at", "last_run_status",
}

var metadataCounters = [...]string{"run_count", "error_count"}

func (m metadata) state() scheduleState {
	return scheduleState{
		Project: types.StringValue(m.Project), ID: types.StringValue(m.ID),
		Name: types.StringValue(m.Name), Cron: types.StringValue(m.Cron), Zone: types.StringValue(normalizeZone(m.Zone)),
		EventType: types.StringValue(m.EventType), Status: types.StringValue(m.Status), StatusReason: optionalString(m.StatusReason),
		NextRun: timeString(m.NextRun), LastRun: timeString(m.LastRun), LastRunStatus: optionalString(m.LastRunStatus),
		RunCount: types.Int64Value(m.RunCount), ErrorCount: types.Int64Value(m.ErrorCount),
	}
}

func metadataAttributes() map[string]schema.Attribute {
	attrs := make(map[string]schema.Attribute)
	for _, field := range metadataStrings {
		attrs[field] = schema.StringAttribute{Computed: true}
	}
	for _, field := range metadataCounters {
		attrs[field] = schema.Int64Attribute{Computed: true}
	}
	return attrs
}

func (d *dataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	project := schema.StringAttribute{Required: true, Description: "Canonical UUID of the Hub project."}
	id := schema.StringAttribute{Required: true, Description: "Canonical UUID of the schedule within the project."}
	switch d.kind {
	case "schedule":
		attrs := metadataAttributes()
		attrs["project_id"], attrs["id"] = project, id
		resp.Schema = schema.Schema{Description: "Reads schedule definition and run metadata without the execution payload.", Attributes: attrs}
	case "schedules":
		resp.Schema = schema.Schema{
			Description: "Lists schedules visible to the caller in a project. No execution payloads are stored.",
			Attributes: map[string]schema.Attribute{
				"project_id": project,
				"scope":      schema.StringAttribute{Computed: true, Description: "List visibility: project or caller (only rows held by the agent caller)."},
				"schedules":  schema.ListNestedAttribute{Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: metadataAttributes()}},
			},
		}
	case "schedule_history":
		resp.Schema = schema.Schema{
			Description: "Reads scheduled event history without payloads, commands, errors or output. A successful schedule write does not prove execution.",
			Attributes: map[string]schema.Attribute{
				"project_id":  project,
				"schedule_id": id,
				"events":      schema.ListNestedAttribute{Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: EventAttributes()}},
			},
		}
	}
}

type listState struct {
	Project   types.String    `tfsdk:"project_id"`
	Scope     types.String    `tfsdk:"scope"`
	Schedules []scheduleState `tfsdk:"schedules"`
}

type historyState struct {
	Project    types.String `tfsdk:"project_id"`
	ScheduleID types.String `tfsdk:"schedule_id"`
	Events     []EventState `tfsdk:"events"`
}

func (d *dataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var project types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, pathProject, &project)...)
	if resp.Diagnostics.HasError() {
		return
	}
	a := address{project: project.ValueString()}
	if !validUUID(a.project) {
		resp.Diagnostics.AddAttributeError(pathProject, "Invalid project UUID", "Use the canonical lowercase UUID.")
		return
	}
	if d.kind != "schedules" {
		idPath := pathID
		if d.kind == "schedule_history" {
			idPath = pathScheduleID
		}
		var id types.String
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, idPath, &id)...)
		if resp.Diagnostics.HasError() {
			return
		}
		a.id = id.ValueString()
		if !validUUID(a.id) {
			resp.Diagnostics.AddAttributeError(idPath, "Invalid schedule UUID", "Use the canonical lowercase UUID.")
			return
		}
	}
	var result any
	var err error
	switch d.kind {
	case "schedule":
		var item metadata
		item, err = getMetadata(ctx, d.client, a)
		result = item.state()
	case "schedules":
		result, err = d.readList(ctx, a)
	case "schedule_history":
		result, err = d.readHistory(ctx, a)
	}
	if err != nil {
		addError(&resp.Diagnostics, "Cannot read "+d.kind, a, err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, result)...)
}

func (d *dataSource) readList(ctx context.Context, a address) (listState, error) {
	items, scope, err := listSchedules(ctx, d.client, a, "")
	if err != nil {
		return listState{}, err
	}
	switch scope {
	case "":
		scope = "project"
	case "caller":
	default:
		return listState{}, errors.New("the Hub returned an unknown schedule list scope")
	}
	state := listState{Project: types.StringValue(a.project), Scope: types.StringValue(scope), Schedules: make([]scheduleState, 0, len(items))}
	for _, item := range items {
		state.Schedules = append(state.Schedules, item.state())
	}
	return state, nil
}

func (d *dataSource) readHistory(ctx context.Context, a address) (historyState, error) {
	events, _, err := collectPages(func(cursor string) (page[EventMetadata], error) {
		var result struct {
			Events []EventMetadata `json:"events"`
			Next   string          `json:"nextCursor"`
			Total  *int            `json:"totalCount"`
		}
		query := url.Values{}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		_, err := request(ctx, d.client, hub.Request{Method: http.MethodGet, Segments: a.segments("history"), Query: query}, &result, http.StatusOK)
		return page[EventMetadata]{items: result.Events, next: result.Next, total: result.Total}, err
	}, func(event EventMetadata) (string, error) {
		if err := event.Validate(a.project); err != nil {
			return "", err
		}
		if event.ScheduleID != a.id {
			return "", errors.New("the Hub returned a history event for a different schedule")
		}
		return event.ID, nil
	})
	if err != nil {
		return historyState{}, err
	}
	state := historyState{Project: types.StringValue(a.project), ScheduleID: types.StringValue(a.id), Events: make([]EventState, 0, len(events))}
	for _, event := range events {
		state.Events = append(state.Events, event.State())
	}
	return state, nil
}
