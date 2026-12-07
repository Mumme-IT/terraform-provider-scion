package scheduledevent

import (
	"context"
	"fmt"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/schedule"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func NewDataSource() datasource.DataSource     { return &eventDataSource{} }
func NewListDataSource() datasource.DataSource { return &eventDataSource{list: true} }

type eventDataSource struct {
	clientConfig
	list bool
}

var _ datasource.DataSourceWithConfigure = (*eventDataSource)(nil)

func (d *eventDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_scheduled_event"
	if d.list {
		resp.TypeName += "s"
	}
}

func (d *eventDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.configure(req.ProviderData, &resp.Diagnostics)
}

func (d *eventDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	project := schema.StringAttribute{Required: true, Description: "Canonical UUID of the Hub project."}
	if d.list {
		resp.Schema = schema.Schema{
			Description: "Lists scheduled events within the caller's authorized project view. Only event metadata is stored.",
			Attributes: map[string]schema.Attribute{
				"project_id": project,
				"scope":      schema.StringAttribute{Computed: true, Description: "List visibility: project, or caller for the rows held by the agent caller."},
				"events":     schema.ListNestedAttribute{Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: schedule.EventAttributes()}},
			},
		}
		return
	}
	attrs := schedule.EventAttributes()
	attrs["project_id"] = project
	attrs["id"] = schema.StringAttribute{Required: true, Description: "Canonical UUID of the scheduled event in the project."}
	resp.Schema = schema.Schema{
		Description: "Reads scheduled event status and metadata by project and event UUID. Does not read the event output.",
		Attributes:  attrs,
	}
}

type listState struct {
	Project types.String          `tfsdk:"project_id"`
	Scope   types.String          `tfsdk:"scope"`
	Events  []schedule.EventState `tfsdk:"events"`
}

func (d *eventDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var project, id types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("project_id"), &project)...)
	if !d.list {
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("id"), &id)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	validateUUID(&resp.Diagnostics, "project_id", project, false)
	if !d.list {
		validateUUID(&resp.Diagnostics, "id", id, false)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	target := address{project.ValueString(), id.ValueString()}
	if d.list {
		events, scope, err := d.listEvents(ctx, target)
		if err != nil {
			resp.Diagnostics.AddError("Cannot list scheduled events", fmt.Sprintf("Project %s: %s", target, err))
			return
		}
		resp.Diagnostics.Append(resp.State.Set(ctx, listState{Project: project, Scope: types.StringValue(scope), Events: events})...)
		return
	}
	event, err := d.get(ctx, target)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read scheduled event", fmt.Sprintf("Scheduled event %s: %s", target, err))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, event.State())...)
}
