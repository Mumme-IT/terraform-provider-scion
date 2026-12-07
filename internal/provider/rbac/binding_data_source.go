package rbac

import (
	"context"
	"maps"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewRoleBindingsDataSource constructs scion_role_bindings.
func NewRoleBindingsDataSource() datasource.DataSource { return &roleBindingsDataSource{} }

type roleBindingsDataSource struct{ clientConfig }

var _ datasource.DataSourceWithConfigure = (*roleBindingsDataSource)(nil)

type bindingItem struct {
	ID            string       `tfsdk:"id"`
	RoleID        string       `tfsdk:"role_definition_id"`
	RoleName      types.String `tfsdk:"role_name"`
	PrincipalType string       `tfsdk:"principal_type"`
	PrincipalID   string       `tfsdk:"principal_id"`
	Scope         string       `tfsdk:"scope_type"`
	ScopeID       types.String `tfsdk:"scope_id"`
	NotBefore     types.String `tfsdk:"not_before"`
	ExpiresAt     types.String `tfsdk:"expires_at"`
	ManagedBy     types.String `tfsdk:"managed_by"`
	SourceRuleID  types.String `tfsdk:"source_rule_id"`
	IssuanceID    types.String `tfsdk:"issuance_id"`
}

func (*roleBindingsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_role_bindings"
}

func (*roleBindingsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	fields := make(map[string]schema.Attribute)
	for _, name := range []string{
		"id", "role_definition_id", "role_name", "principal_type", "principal_id", "scope_type", "scope_id",
		"not_before", "expires_at", "managed_by", "source_rule_id", "issuance_id",
	} {
		fields[name] = schema.StringAttribute{Computed: true}
	}
	resp.Schema = schema.Schema{
		Description: "Liest direkte Bindungen über role_binding.read am Hub, einschließlich systemverwalteter Einträge. Keine geerbte oder principalgefilterte Sicht.",
		Attributes: map[string]schema.Attribute{
			"bindings": schema.ListNestedAttribute{
				Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: fields},
			},
		},
	}
}

func (d *roleBindingsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.configure(req.ProviderData, &resp.Diagnostics)
}

func (d *roleBindingsDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	rows, err := listBindings(ctx, d.client, bindingPageSize, "")
	if err != nil {
		resp.Diagnostics.AddError("Bindungsliste nicht verfügbar", err.Error())
		return
	}
	state := struct {
		Bindings []bindingItem `tfsdk:"bindings"`
	}{Bindings: make([]bindingItem, 0, len(rows))}
	for _, id := range slices.Sorted(maps.Keys(rows)) {
		row := rows[id]
		state.Bindings = append(state.Bindings, bindingItem{
			ID: id, RoleID: row.RoleID, RoleName: nullableString(row.RoleName),
			PrincipalType: row.PrincipalType, PrincipalID: row.PrincipalID,
			Scope: row.Scope, ScopeID: nullableString(row.ScopeID),
			NotBefore: nullableString(row.NotBefore), ExpiresAt: nullableString(row.ExpiresAt),
			ManagedBy: nullableString(row.ManagedBy), SourceRuleID: nullableString(row.SourceRuleID), IssuanceID: nullableString(row.IssuanceID),
		})
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}
