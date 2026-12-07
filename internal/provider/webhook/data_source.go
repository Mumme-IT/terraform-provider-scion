package webhook

import (
	"context"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	rschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewDataSource returns the scion_webhook_endpoint data source.
func NewDataSource() datasource.DataSource { return &endpointDataSource{} }

// NewListDataSource returns the scion_webhook_endpoints data source.
func NewListDataSource() datasource.DataSource { return &endpointListDataSource{} }

type endpointDataSource struct {
	client *hub.Client
}

type endpointListDataSource struct {
	client *hub.Client
}

var (
	_ datasource.DataSourceWithConfigure = (*endpointDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*endpointListDataSource)(nil)
)

func (*endpointDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_webhook_endpoint"
}

func (*endpointListDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_webhook_endpoints"
}

func metadataAttributes() map[string]schema.Attribute {
	attributes := make(map[string]schema.Attribute)
	for name, attribute := range endpointAttributes() {
		switch attribute := attribute.(type) {
		case rschema.StringAttribute:
			attributes[name] = schema.StringAttribute{Description: attribute.Description, Computed: true}
		case rschema.Int64Attribute:
			attributes[name] = schema.Int64Attribute{Description: attribute.Description, Computed: true}
		case rschema.BoolAttribute:
			attributes[name] = schema.BoolAttribute{Description: attribute.Description, Computed: true}
		}
	}
	attributes["auth"] = schema.StringAttribute{Description: "Hub authentication mode: hub_token or hmac.", Computed: true}
	attributes["signature_mode"] = schema.StringAttribute{Description: "Signature mode stored by the Hub, including legacy body_only.", Computed: true}
	return attributes
}

func requiredUUID(description string) schema.StringAttribute {
	return schema.StringAttribute{Description: description, Required: true, Validators: []validator.String{uuidCheck}}
}

func (*endpointDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attributes := metadataAttributes()
	attributes["project_id"] = requiredUUID("Parent project UUID.")
	attributes["id"] = requiredUUID("Webhook endpoint UUID.")
	resp.Schema = schema.Schema{
		Description: "Reads metadata for a Hub webhook endpoint, including HMAC endpoints. Does not read the signing secret or call ingress.",
		Attributes:  attributes,
	}
}

func (*endpointListDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Lists the webhook endpoints visible to the caller, including HMAC endpoint metadata without secrets.",
		Attributes: map[string]schema.Attribute{
			"project_id": requiredUUID("Parent project UUID."),
			"scope":      schema.StringAttribute{Computed: true, Description: "Hub list visibility: project or caller. Caller means an agent-restricted view."},
			"endpoints": schema.ListNestedAttribute{
				Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: metadataAttributes()},
				Description: "Endpoint metadata ordered by endpoint UUID.",
			},
		},
	}
}

func (d *endpointDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (d *endpointListDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (d *endpointDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var config endpointModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() || !clientReady(d.client, &resp.Diagnostics) {
		return
	}
	projectID, id := config.ProjectID.ValueString(), config.ID.ValueString()
	if err := endpointIdentity(projectID, id); err != nil {
		resp.Diagnostics.AddError("Invalid webhook endpoint data source IDs", err.Error())
		return
	}
	row, err := readEndpoint(ctx, d.client, projectID, id)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read webhook endpoint metadata", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, row.model())...)
}

type endpointListModel struct {
	ProjectID types.String    `tfsdk:"project_id"`
	Scope     types.String    `tfsdk:"scope"`
	Endpoints []endpointModel `tfsdk:"endpoints"`
}

func (d *endpointListDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var state endpointListModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !clientReady(d.client, &resp.Diagnostics) {
		return
	}
	projectID := state.ProjectID.ValueString()
	if !canonicalUUID.MatchString(projectID) {
		resp.Diagnostics.AddError("Invalid webhook endpoint project", "Use a canonical lowercase project UUID.")
		return
	}
	list, err := listEndpoints(ctx, d.client, projectID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot list webhook endpoint metadata", err.Error())
		return
	}
	scope := list.Scope
	if scope == "" {
		scope = "project"
	}
	state.Scope = types.StringValue(scope)
	state.Endpoints = make([]endpointModel, 0, len(list.Rows))
	for _, row := range list.Rows {
		state.Endpoints = append(state.Endpoints, row.model())
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}
