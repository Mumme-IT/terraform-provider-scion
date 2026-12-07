package agent

import (
	"context"
	"slices"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewDataSource returns the single-agent lookup.
func NewDataSource() datasource.DataSource { return &agentDataSource{} }

// NewListDataSource returns the project agent list.
func NewListDataSource() datasource.DataSource { return &agentDataSource{list: true} }

type agentDataSource struct {
	client *hub.Client
	list   bool
}

var _ datasource.DataSourceWithConfigure = (*agentDataSource)(nil)

func (d *agentDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_agent"
	if d.list {
		resp.TypeName += "s"
	}
}

func (d *agentDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = configuredClient(req.ProviderData, &resp.Diagnostics)
}

func (d *agentDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	projectID := schema.StringAttribute{Required: true, Validators: []validator.String{uuidValidator{}}}
	item := map[string]schema.Attribute{
		"id":               schema.StringAttribute{Computed: true, Description: "Agent UUID assigned by the Hub."},
		"name":             schema.StringAttribute{Computed: true},
		"slug":             schema.StringAttribute{Computed: true},
		"labels":           schema.MapAttribute{Computed: true, ElementType: types.StringType, Description: "Non-system labels. Do not put secrets in labels."},
		"phase":            schema.StringAttribute{Computed: true, Description: "Observed lifecycle phase."},
		"activity":         schema.StringAttribute{Computed: true},
		"container_status": schema.StringAttribute{Computed: true},
	}
	if d.list {
		resp.Schema = schema.Schema{
			Description: "Lists agents visible to the configured Hub user in one project.",
			Attributes: map[string]schema.Attribute{
				"project_id": projectID,
				"agents": schema.ListNestedAttribute{
					Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: item},
				},
				"total_count_approximate": schema.BoolAttribute{Computed: true, Description: "The Hub could only estimate the authorized count on at least one page."},
			},
		}
		return
	}
	item["project_id"] = projectID
	item["id"] = schema.StringAttribute{Required: true, Validators: []validator.String{uuidValidator{}}}
	item["template_id"] = schema.StringAttribute{Computed: true, Description: "Applied template UUID, when the Hub reports one."}
	item["runtime_broker_id"] = schema.StringAttribute{Computed: true, Description: "Observed runtime broker UUID."}
	resp.Schema = schema.Schema{Description: "Reads one agent by project and agent UUID.", Attributes: item}
}

type listItem struct {
	ID              types.String `tfsdk:"id"`
	Name            types.String `tfsdk:"name"`
	Slug            types.String `tfsdk:"slug"`
	Labels          types.Map    `tfsdk:"labels"`
	Phase           types.String `tfsdk:"phase"`
	Activity        types.String `tfsdk:"activity"`
	ContainerStatus types.String `tfsdk:"container_status"`
}

type listModel struct {
	ProjectID   types.String `tfsdk:"project_id"`
	Agents      []listItem   `tfsdk:"agents"`
	Approximate types.Bool   `tfsdk:"total_count_approximate"`
}

func (d *agentDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.list {
		d.readList(ctx, req, resp)
		return
	}
	var config model
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	projectID := config.ProjectID.ValueString()
	if _, err := scope(ctx, d.client, projectID, ""); err != nil {
		resp.Diagnostics.AddError("Cannot verify agent project scope", err.Error())
		return
	}
	row, err := getLiveAgent(ctx, d.client, projectID, config.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Cannot read Scion agent", err.Error())
		return
	}
	state := snapshot(ctx, row, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (d *agentDataSource) readList(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var config listModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	projectID := config.ProjectID.ValueString()
	if _, err := scope(ctx, d.client, projectID, ""); err != nil {
		resp.Diagnostics.AddError("Cannot verify agent project scope", err.Error())
		return
	}
	rows, approximate, err := listAgents(ctx, d.client, projectID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot list Scion agents", err.Error())
		return
	}
	slices.SortFunc(rows, func(a, b agentRow) int { return strings.Compare(a.ID, b.ID) })
	state := listModel{ProjectID: config.ProjectID, Agents: make([]listItem, 0, len(rows)), Approximate: types.BoolValue(approximate)}
	for _, row := range rows {
		item := snapshot(ctx, row, &resp.Diagnostics)
		state.Agents = append(state.Agents, listItem{
			ID: item.ID, Name: item.Name, Slug: item.Slug, Labels: item.Labels,
			Phase: item.Phase, Activity: item.Activity, ContainerStatus: item.ContainerStatus,
		})
	}
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
	}
}
