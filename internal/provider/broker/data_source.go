package broker

import (
	"context"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewRuntimeBrokerDataSource returns the UUID-based runtime broker lookup.
func NewRuntimeBrokerDataSource() datasource.DataSource {
	return &runtimeBrokerDataSource{}
}

// NewRuntimeBrokersDataSource returns the read-only runtime broker inventory.
func NewRuntimeBrokersDataSource() datasource.DataSource {
	return &runtimeBrokerDataSource{list: true}
}

type runtimeBrokerDataSource struct {
	client *hub.Client
	list   bool
}

var _ datasource.DataSourceWithConfigure = (*runtimeBrokerDataSource)(nil)

type runtimeBrokerState struct {
	BrokerID        string            `tfsdk:"broker_id"`
	Name            string            `tfsdk:"name"`
	Status          string            `tfsdk:"status"`
	ConnectionState string            `tfsdk:"connection_state"`
	LastHeartbeat   types.String      `tfsdk:"last_heartbeat"`
	Labels          map[string]string `tfsdk:"labels"`
	AutoProvide     bool              `tfsdk:"auto_provide"`
	AdminManaged    bool              `tfsdk:"admin_managed"`
	PolicyEligible  types.Bool        `tfsdk:"policy_eligible"`
}

func (d *runtimeBrokerDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_runtime_broker"
	if d.list {
		resp.TypeName += "s"
	}
}

func (d *runtimeBrokerDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attributes := map[string]schema.Attribute{
		"broker_id":        schema.StringAttribute{Computed: true, Description: "Runtime broker UUID."},
		"name":             schema.StringAttribute{Computed: true},
		"status":           schema.StringAttribute{Computed: true, Description: "Observed broker status, independent of any project link."},
		"connection_state": schema.StringAttribute{Computed: true},
		"last_heartbeat":   schema.StringAttribute{Computed: true, Description: "Last recorded heartbeat, in RFC 3339 format when available."},
		"labels":           schema.MapAttribute{Computed: true, ElementType: types.StringType, Description: "Observed broker labels. Do not store secrets in labels."},
		"auto_provide":     schema.BoolAttribute{Computed: true, Description: "Whether the broker can be offered without an explicit project link."},
		"admin_managed":    schema.BoolAttribute{Computed: true},
		"policy_eligible":  schema.BoolAttribute{Computed: true, Description: "Observed Hub broker policy eligibility; does not establish consent or dispatch readiness."},
	}
	if d.list {
		resp.Schema = schema.Schema{
			Description: "Lists all runtime brokers visible to the caller, including offline brokers. The Hub can omit inaccessible brokers.",
			Attributes: map[string]schema.Attribute{
				"brokers": schema.ListNestedAttribute{Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: attributes}},
			},
		}
		return
	}
	attributes["broker_id"] = schema.StringAttribute{
		Required: true, Validators: []validator.String{uuidValidator{}}, Description: "Canonical UUID of an existing runtime broker.",
	}
	resp.Schema = schema.Schema{
		Description: "Finds an existing runtime broker by UUID in the caller's visible Hub inventory.",
		Attributes:  attributes,
	}
}

func (d *runtimeBrokerDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = configuredClient(req.ProviderData, &resp.Diagnostics)
}

func (d *runtimeBrokerDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.list {
		brokers, err := listRuntimeBrokers(ctx, d.client)
		if err != nil {
			resp.Diagnostics.AddError("Cannot read runtime broker inventory", err.Error())
			return
		}
		state := struct {
			Brokers []runtimeBrokerState `tfsdk:"brokers"`
		}{Brokers: make([]runtimeBrokerState, 0, len(brokers))}
		for _, broker := range brokers {
			state.Brokers = append(state.Brokers, runtimeState(broker))
		}
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
		return
	}
	var id types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, pathBrokerID, &id)...)
	if resp.Diagnostics.HasError() {
		return
	}
	broker, err := LookupRuntimeBroker(ctx, d.client, id.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Cannot read runtime broker", err.Error())
		return
	}
	state := runtimeState(*broker)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func runtimeState(b RuntimeBroker) runtimeBrokerState {
	labels := b.Labels
	if labels == nil {
		labels = map[string]string{}
	}
	return runtimeBrokerState{
		BrokerID: b.ID, Name: b.Name, Status: b.Status, ConnectionState: b.ConnectionState,
		LastHeartbeat: timestampValue(b.LastHeartbeat), Labels: labels, AutoProvide: b.AutoProvide,
		AdminManaged: b.AdminManaged, PolicyEligible: types.BoolPointerValue(b.PolicyEligible),
	}
}
