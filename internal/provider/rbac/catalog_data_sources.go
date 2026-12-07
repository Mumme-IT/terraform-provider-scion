package rbac

import (
	"context"
	"errors"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewRolesDataSource constructs scion_roles.
func NewRolesDataSource() datasource.DataSource { return &rolesDataSource{} }

// NewPermissionsDataSource constructs scion_permissions.
func NewPermissionsDataSource() datasource.DataSource { return &permissionsDataSource{} }

type readOnlyDataSource struct{ clientConfig }

func (d *readOnlyDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.configure(req.ProviderData, &resp.Diagnostics)
}

func computedString() schema.StringAttribute { return schema.StringAttribute{Computed: true} }
func computedBool() schema.BoolAttribute     { return schema.BoolAttribute{Computed: true} }

func computedStrings() schema.SetAttribute {
	return schema.SetAttribute{Computed: true, ElementType: types.StringType}
}

type rolesDataSource struct{ readOnlyDataSource }

type roleCatalogEntry struct {
	Name              string   `tfsdk:"name"`
	Description       string   `tfsdk:"description"`
	Scope             string   `tfsdk:"scope_type"`
	System            bool     `tfsdk:"system"`
	ConfersMembership bool     `tfsdk:"confers_membership"`
	Permissions       []string `tfsdk:"permissions"`
}

func (*rolesDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_roles"
}

func (*rolesDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Liest den für role.read autorisierten Hub-Rollenkatalog. Scion zeigt die eingebaute Besucherrolle nur mit federation.project_visitors.",
		Attributes: map[string]schema.Attribute{
			"roles": schema.MapNestedAttribute{
				Computed: true, Description: "Sichtbare Definitionen nach Rollen-UUID.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"name": computedString(), "description": computedString(), "scope_type": computedString(),
					"system": computedBool(), "confers_membership": computedBool(), "permissions": computedStrings(),
				}},
			},
		},
	}
}

func (d *rolesDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	items, err := listRoles(ctx, d.client)
	if err != nil {
		resp.Diagnostics.AddError("Rollenkatalog nicht lesbar", err.Error())
		return
	}
	roles := make(map[string]roleCatalogEntry, len(items))
	for _, item := range items {
		def, _ := item.definition() // listRoles validates each row.
		roles[item.ID] = roleCatalogEntry{def.Name, def.Description, item.Scope, *item.System, item.confersMembership(), def.Permissions}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, struct {
		Roles map[string]roleCatalogEntry `tfsdk:"roles"`
	}{roles})...)
}

type permissionsDataSource struct{ readOnlyDataSource }

// The registry Permission struct has no JSON tags: the wire uses Go field names.
type registryPermission struct {
	ID             string
	Resource       string
	Action         string
	CapabilityKind string
	UATScope       string
	AgentScopes    []string
	Description    string
	Reserved       string
}

type permissionCatalogEntry struct {
	Resource       string   `tfsdk:"resource"`
	Action         string   `tfsdk:"action"`
	CapabilityKind string   `tfsdk:"capability_kind"`
	UATScope       string   `tfsdk:"uat_scope"`
	AgentScopes    []string `tfsdk:"agent_scopes"`
	Description    string   `tfsdk:"description"`
	Reserved       string   `tfsdk:"reserved"`
}

func (*permissionsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_permissions"
}

func (*permissionsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Liest den Berechtigungskatalog des Hubs mit role.read. Der Katalog beschreibt verfügbare Begriffe und keine erteilten Rechte.",
		Attributes: map[string]schema.Attribute{
			"permissions": schema.MapNestedAttribute{
				Computed: true, Description: "Katalogeinträge nach Permission-ID. Bei reservierten IDs nennt reserved den Grund.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"resource": computedString(), "action": computedString(), "capability_kind": computedString(),
					"uat_scope": computedString(), "agent_scopes": computedStrings(), "description": computedString(),
					"reserved": computedString(),
				}},
			},
		},
	}
}

func (d *permissionsDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	entries, err := listPermissions(ctx, d.client)
	if err != nil {
		resp.Diagnostics.AddError("Berechtigungskatalog nicht lesbar", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, struct {
		Permissions map[string]permissionCatalogEntry `tfsdk:"permissions"`
	}{entries})...)
}

func listPermissions(ctx context.Context, client *hub.Client) (map[string]permissionCatalogEntry, error) {
	var response catalogResponse[registryPermission]
	if err := request(ctx, client, hub.Request{
		Method: http.MethodGet, Segments: []string{"admin", "permissions"},
	}, &response, http.StatusOK); err != nil {
		return nil, err
	}
	if !response.complete() {
		return nil, errors.New("der Hub lieferte keinen vollständigen Berechtigungskatalog")
	}
	entries := make(map[string]permissionCatalogEntry, len(response.Items))
	for _, item := range response.Items {
		_, duplicate := entries[item.ID]
		if duplicate || !permissionID.MatchString(item.ID) || item.Resource == "" || item.Action == "" || item.CapabilityKind == "" {
			return nil, errors.New("der Hub lieferte einen ungültigen oder mehrdeutigen Katalogeintrag")
		}
		if item.AgentScopes == nil {
			item.AgentScopes = []string{}
		}
		entries[item.ID] = permissionCatalogEntry{
			item.Resource, item.Action, item.CapabilityKind, item.UATScope, item.AgentScopes, item.Description, item.Reserved,
		}
	}
	return entries, nil
}
