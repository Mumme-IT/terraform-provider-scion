package agent

import (
	"context"
	"slices"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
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

type model struct {
	ID              types.String `tfsdk:"id"`
	ProjectID       types.String `tfsdk:"project_id"`
	Name            types.String `tfsdk:"name"`
	Slug            types.String `tfsdk:"slug"`
	TemplateID      types.String `tfsdk:"template_id"`
	Labels          types.Map    `tfsdk:"labels"`
	Phase           types.String `tfsdk:"phase"`
	Activity        types.String `tfsdk:"activity"`
	ContainerStatus types.String `tfsdk:"container_status"`
	RuntimeBrokerID types.String `tfsdk:"runtime_broker_id"`
}

func optionalString(value string) types.String {
	if value == "" {
		return types.StringNull()
	}
	return types.StringValue(value)
}

func snapshot(ctx context.Context, row agentRow, diags *diag.Diagnostics) model {
	labels, conversion := types.MapValueFrom(ctx, types.StringType, managedLabels(row.Labels))
	diags.Append(conversion...)
	return model{
		ID: types.StringValue(row.ID), ProjectID: types.StringValue(row.ProjectID),
		Name: types.StringValue(row.Name), Slug: types.StringValue(row.Slug),
		TemplateID: optionalString(row.AppliedConfig.TemplateID), Labels: labels,
		Phase: types.StringValue(row.Phase), Activity: optionalString(row.Activity),
		ContainerStatus: optionalString(row.ContainerStatus), RuntimeBrokerID: optionalString(row.RuntimeBrokerID),
	}
}

type uuidValidator struct{}

func (uuidValidator) Description(context.Context) string {
	return "Must be a nonzero, canonical lowercase UUID."
}

func (v uuidValidator) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v uuidValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() && !validUUID(req.ConfigValue.ValueString()) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid Scion UUID", v.Description(ctx))
	}
}

func configuredClient(data any, diags *diag.Diagnostics) *hub.Client {
	if data == nil {
		return nil
	}
	client, ok := data.(*hub.Client)
	if !ok || client == nil {
		diags.AddError("Unexpected Scion provider configuration", "This operation requires a configured Hub client.")
	}
	return client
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
	if err := verifyProjectScope(ctx, d.client, projectID); err != nil {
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
	if err := verifyProjectScope(ctx, d.client, projectID); err != nil {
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
