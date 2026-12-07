package credentials

import (
	"context"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewEnvVarsDataSource lists only unmasked plain environment variables.
func NewEnvVarsDataSource() datasource.DataSource { return &listDataSource{collection: envCollection} }

// NewSecretMetadataDataSource lists public metadata, never secret values.
func NewSecretMetadataDataSource() datasource.DataSource {
	return &listDataSource{collection: secretCollection}
}

type listDataSource struct {
	collection string
	client     *hub.Client
}

var _ datasource.DataSourceWithConfigure = (*listDataSource)(nil)

type listModel struct {
	Scope   types.String `tfsdk:"scope"`
	ScopeID types.String `tfsdk:"scope_id"`
	Items   types.Map    `tfsdk:"items"`
}

func (d *listDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	name := "secret_metadata"
	if d.collection == envCollection {
		name = "env_vars"
	}
	resp.TypeName = req.ProviderTypeName + "_" + name
}

func (d *listDataSource) itemAttributes() map[string]schema.Attribute {
	attributes := map[string]schema.Attribute{
		"description":    schema.StringAttribute{Computed: true},
		"injection_mode": schema.StringAttribute{Computed: true},
		"allow_progeny":  schema.BoolAttribute{Computed: true},
	}
	if d.collection == envCollection {
		attributes["value"] = schema.StringAttribute{Computed: true}
	} else {
		attributes["type"] = schema.StringAttribute{Computed: true}
		attributes["target"] = schema.StringAttribute{Computed: true}
		attributes["remote_version"] = schema.Int64Attribute{Computed: true}
		attributes["value_drift"] = schema.StringAttribute{Computed: true}
	}
	return attributes
}

func (d *listDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	description := "Lists secret metadata visible to the authenticated local user. Internal records and secret values are excluded."
	if d.collection == envCollection {
		description = "Lists visible plain environment variables. Masked and secret-backed entries are excluded."
	}
	resp.Schema = schema.Schema{Description: description, Attributes: map[string]schema.Attribute{
		"scope":    schema.StringAttribute{Required: true, Description: "One of hub, user, project, or broker."},
		"scope_id": schema.StringAttribute{Optional: true, Description: "Canonical scope UUID; omit for hub."},
		"items": schema.MapNestedAttribute{
			Computed: true, Description: "Visible records indexed by exact key.",
			NestedObject: schema.NestedAttributeObject{Attributes: d.itemAttributes()},
		},
	}}
}

func (d *listDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*hub.Client)
	if !ok || client == nil {
		resp.Diagnostics.AddError("Unexpected Scion provider configuration", "Credential data sources require a configured Hub client.")
		return
	}
	d.client = client
}

func (d *listDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model listModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	a := address{scope: model.Scope.ValueString(), scopeID: model.ScopeID.ValueString()}
	if err := a.validate(false); err != nil {
		resp.Diagnostics.AddError("Invalid credential scope", err.Error())
		return
	}
	if d.client == nil {
		resp.Diagnostics.AddError("Hub client not configured", "Configure the Scion provider before reading credentials.")
		return
	}
	if _, err := principal(ctx, d.client, a, false); err != nil {
		resp.Diagnostics.AddError("Cannot verify credential principal", err.Error())
		return
	}
	page, err := list(ctx, d.client, a, d.collection)
	if err != nil {
		resp.Diagnostics.AddError("Cannot list Scion credentials", err.Error())
		return
	}
	attributeTypes := map[string]attr.Type{}
	for name, attribute := range d.itemAttributes() {
		attributeTypes[name] = attribute.GetType()
	}
	items := map[string]attr.Value{}
	seen := map[string]bool{}
	for _, entry := range page.Items {
		a.key = entry.Key
		if a.key == "" || !entry.validIdentity(a, page.ScopeID) || seen[a.key] {
			resp.Diagnostics.AddError("Invalid credential list", "The Hub returned an incorrect scope, invalid identity, or duplicate key.")
			return
		}
		seen[a.key] = true
		if d.collection == envCollection && (entry.Sensitive || entry.Secret || entry.Value == nil) {
			continue
		}
		if d.collection == secretCollection && entry.Type == "internal" {
			continue
		}
		fields := map[string]attr.Value{
			"description":    types.StringValue(entry.Description),
			"injection_mode": types.StringValue(entry.InjectionMode),
			"allow_progeny":  types.BoolValue(entry.AllowProgeny),
		}
		if d.collection == envCollection {
			fields["value"] = types.StringValue(*entry.Value)
		} else {
			fields["type"] = types.StringValue(entry.Type)
			fields["target"] = types.StringNull()
			if entry.Target != "" {
				fields["target"] = types.StringValue(entry.Target)
			}
			fields["remote_version"] = types.Int64Null()
			if entry.Version != nil && *entry.Version > 0 {
				fields["remote_version"] = types.Int64Value(*entry.Version)
			}
			fields["value_drift"] = types.StringValue("unknown")
		}
		value, diagnostics := types.ObjectValue(attributeTypes, fields)
		resp.Diagnostics.Append(diagnostics...)
		items[a.key] = value
	}
	itemsMap, diagnostics := types.MapValue(types.ObjectType{AttrTypes: attributeTypes}, items)
	resp.Diagnostics.Append(diagnostics...)
	model.Items = itemsMap
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &model)...)
	}
}
