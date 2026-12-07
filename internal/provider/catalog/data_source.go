package catalog

import (
	"context"
	"errors"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewHarnessConfigDataSource returns the scoped harness config lookup.
func NewHarnessConfigDataSource() datasource.DataSource {
	return &catalogDataSource{kind: harnessConfigKind, item: true}
}

// NewTemplatesDataSource returns the scoped template list.
func NewTemplatesDataSource() datasource.DataSource {
	return &catalogDataSource{kind: templateKind}
}

// NewHarnessConfigsDataSource returns the scoped harness config list.
func NewHarnessConfigsDataSource() datasource.DataSource {
	return &catalogDataSource{kind: harnessConfigKind}
}

type catalogDataSource struct {
	kind   catalogKind
	item   bool
	client *hub.Client
}

var (
	_ datasource.DataSourceWithConfigure      = (*catalogDataSource)(nil)
	_ datasource.DataSourceWithValidateConfig = (*catalogDataSource)(nil)
)

type collectionModel struct {
	scopeFields
	Status types.String `tfsdk:"status"`
	Items  types.List   `tfsdk:"items"`
}

type lookupModel struct {
	scopeFields
	Name     types.String `tfsdk:"name"`
	ObjectID types.String `tfsdk:"object_id"`
	Item     types.Object `tfsdk:"item"`
}

var manifestElementType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"path": types.StringType, "size": types.Int64Type, "hash": types.StringType, "mode": types.StringType,
}}

func scopeAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"scope":    schema.StringAttribute{Required: true, Description: scopeDescription},
		"scope_id": schema.StringAttribute{Optional: true, Description: scopeIDDescription},
	}
}

func (d *catalogDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + d.kind.typeName()
	if !d.item {
		resp.TypeName += "s"
	}
}

func (d *catalogDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = configuredClient(req.ProviderData, &resp.Diagnostics)
}

func (d *catalogDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attrs := scopeAttributes()
	if d.item {
		attrs["name"] = schema.StringAttribute{Optional: true, Description: "Exact name, not a slug; set either name or object_id."}
		attrs["object_id"] = schema.StringAttribute{Optional: true, Description: "Hub object UUID; set either name or object_id."}
		attrs["item"] = schema.SingleNestedAttribute{Computed: true, Attributes: itemAttributes(d.kind)}
		resp.Schema = schema.Schema{
			Description: "Reads one harness config in an explicit scope. A name lookup searches all statuses visible to the caller.",
			Attributes:  attrs,
		}
		return
	}
	attrs["status"] = schema.StringAttribute{
		Optional: true, Computed: true, Description: statusDescription + " Defaults to active.",
	}
	attrs["items"] = schema.ListNestedAttribute{
		Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: itemAttributes(d.kind)},
	}
	resp.Schema = schema.Schema{
		Description: "Lists " + d.kind.collection() + " visible to the caller in an explicit scope and lifecycle status.",
		Attributes:  attrs,
	}
}

func itemAttributes(kind catalogKind) map[string]schema.Attribute {
	attrs := map[string]schema.Attribute{
		"id":           schema.StringAttribute{Computed: true, Description: scopedIDDescription},
		"object_id":    schema.StringAttribute{Computed: true, Description: "Hub catalog object UUID."},
		"scope":        schema.StringAttribute{Computed: true, Description: scopeDescription},
		"scope_id":     schema.StringAttribute{Computed: true, Description: scopeIDDescription},
		"name":         schema.StringAttribute{Computed: true},
		"slug":         schema.StringAttribute{Computed: true},
		"display_name": schema.StringAttribute{Computed: true},
		"description":  schema.StringAttribute{Computed: true},
		"owner_id":     schema.StringAttribute{Computed: true},
		"status":       schema.StringAttribute{Computed: true, Description: statusDescription},
		"harness":      schema.StringAttribute{Computed: true},
		"content_hash": schema.StringAttribute{Computed: true, Description: contentHashDescription},
		"content_published": schema.BoolAttribute{
			Computed: true, Description: contentPublishedDescription,
		},
		"manifest": schema.ListNestedAttribute{
			Computed: true, Description: manifestDescription,
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"path": schema.StringAttribute{Computed: true},
				"hash": schema.StringAttribute{Computed: true},
				"size": schema.Int64Attribute{Computed: true},
				"mode": schema.StringAttribute{Computed: true},
			}},
		},
	}
	if kind == templateKind {
		attrs["default_harness_config"] = schema.StringAttribute{Computed: true}
		attrs["base_template"] = schema.StringAttribute{Computed: true}
	}
	return attrs
}

func itemType(kind catalogKind) types.ObjectType {
	attrs := itemAttributes(kind)
	attrTypes := make(map[string]attr.Type, len(attrs))
	for name, attribute := range attrs {
		attrTypes[name] = attribute.GetType()
	}
	return types.ObjectType{AttrTypes: attrTypes}
}

func (d *catalogDataSource) ValidateConfig(ctx context.Context, req datasource.ValidateConfigRequest, resp *datasource.ValidateConfigResponse) {
	if d.item {
		var model lookupModel
		resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
		if !resp.Diagnostics.HasError() {
			model.validate(&resp.Diagnostics)
		}
		return
	}
	var model collectionModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if !resp.Diagnostics.HasError() {
		model.validate(&resp.Diagnostics)
	}
}

func (model collectionModel) validate(diags *diag.Diagnostics) {
	validateScope(model.scopeFields, diags)
	if !model.Status.IsNull() && !model.Status.IsUnknown() && !validStatus(model.Status.ValueString()) {
		diags.AddAttributeError(path.Root("status"), "Invalid Catalog Status", "Use active, pending, or archived.")
	}
}

func (model lookupModel) validate(diags *diag.Diagnostics) {
	validateScope(model.scopeFields, diags)
	if model.Name.IsUnknown() || model.ObjectID.IsUnknown() {
		return
	}
	if model.Name.IsNull() == model.ObjectID.IsNull() {
		diags.AddError("Invalid Catalog Lookup", "Specify exactly one of name and object_id.")
	} else if !model.Name.IsNull() && !validName(model.Name.ValueString()) {
		diags.AddAttributeError(path.Root("name"), "Invalid Catalog Name", "Use a nonempty single path component as the name.")
	} else if !model.ObjectID.IsNull() && !uuidPattern.MatchString(model.ObjectID.ValueString()) {
		diags.AddAttributeError(path.Root("object_id"), "Invalid Catalog Object UUID", "Use a canonical lowercase UUID.")
	}
}

func (d *catalogDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.item {
		d.readItem(ctx, req, resp)
		return
	}
	var model collectionModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	model.validate(&resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	scope := model.catalogScope()
	if err := verifyScope(ctx, d.client, scope, false); err != nil {
		catalogError(&resp.Diagnostics, "Verify scope for listing", d.kind, scope, err)
		return
	}
	if model.Status.IsNull() {
		model.Status = types.StringValue("active")
	}
	items, err := (catalogAPI{d.client, d.kind}).list(ctx, scope, model.Status.ValueString(), "")
	if err != nil {
		catalogError(&resp.Diagnostics, "List", d.kind, scope, err)
		return
	}
	values := make([]attr.Value, 0, len(items))
	for _, item := range items {
		values = append(values, d.object(ctx, item, &resp.Diagnostics))
	}
	list, diags := types.ListValue(itemType(d.kind), values)
	resp.Diagnostics.Append(diags...)
	model.Items = list
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
	}
}

func (d *catalogDataSource) readItem(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model lookupModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	model.validate(&resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	scope := model.catalogScope()
	if err := verifyScope(ctx, d.client, scope, false); err != nil {
		catalogError(&resp.Diagnostics, "Verify scope for lookup of", d.kind, scope, err)
		return
	}
	api := catalogAPI{d.client, d.kind}
	id := catalogID{scope, model.ObjectID.ValueString()}
	if !model.Name.IsNull() {
		var err error
		id.object, err = api.findByName(ctx, scope, model.Name.ValueString())
		if err != nil {
			catalogError(&resp.Diagnostics, "Look up", d.kind, scope, err)
			return
		}
	}
	item, err := api.read(ctx, id)
	if err == nil && !model.Name.IsNull() && item.Name != model.Name.ValueString() {
		err = errors.New("catalog name changed during lookup; retry the read")
	}
	if err != nil {
		catalogError(&resp.Diagnostics, "Read", d.kind, scope, err)
		return
	}
	model.Item = d.object(ctx, item, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
	}
}

func (api catalogAPI) findByName(ctx context.Context, scope catalogScope, name string) (string, error) {
	matches := map[string]bool{}
	for _, status := range catalogStatuses {
		items, err := api.list(ctx, scope, status, name)
		if err != nil {
			return "", err
		}
		for _, item := range items {
			matches[item.ID] = true
		}
	}
	switch len(matches) {
	case 0:
		return "", errors.New("no catalog object with the exact name is visible in the requested scope")
	case 1:
		for id := range matches {
			return id, nil
		}
	}
	return "", errors.New("catalog name is ambiguous in the requested scope; use object_id")
}

func (d *catalogDataSource) object(ctx context.Context, item catalogItem, diags *diag.Diagnostics) types.Object {
	fields, manifestDiags := item.fields(ctx, d.kind)
	diags.Append(manifestDiags...)
	objectType := itemType(d.kind)
	var value types.Object
	var objectDiags diag.Diagnostics
	if d.kind == templateKind {
		value, objectDiags = types.ObjectValueFrom(ctx, objectType.AttrTypes, templateModel{
			itemFields: fields, DefaultHarnessConfig: types.StringValue(item.DefaultHarnessConfig),
			BaseTemplate: types.StringValue(item.BaseTemplate),
		})
	} else {
		value, objectDiags = types.ObjectValueFrom(ctx, objectType.AttrTypes, fields)
	}
	diags.Append(objectDiags...)
	return value
}

func stringList(ctx context.Context, values []string) (types.List, diag.Diagnostics) {
	if values == nil {
		values = []string{}
	}
	return types.ListValueFrom(ctx, types.StringType, values)
}
