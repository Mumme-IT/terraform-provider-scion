package membership

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var pathProjectID = path.Root("project_id")

// NewProjectMembersDataSource lists direct project membership bindings.
func NewProjectMembersDataSource() datasource.DataSource {
	return &projectCollection{
		suffix: "project_members", key: "members",
		description: "Lists all visible direct membership bindings, including protected owners and additive custom roles. Visitor grants are separate.",
		fields: map[string]schema.Attribute{
			"binding_id": observedString(), "principal_type": observedString(), "principal_id": observedString(),
			"role": observedString(), "role_kind": observedString(), "role_definition_id": observedString(),
			"not_before": observedString(), "expires_at": observedString(),
		},
		list: func(ctx context.Context, client *hub.Client, projectID string) (any, error) {
			rows, err := listMembers(ctx, client, projectID)
			out := make([]memberObservation, 0, len(rows))
			for _, row := range rows {
				out = append(out, memberObservation{
					BindingID: row.ID, PrincipalType: row.PrincipalType, PrincipalID: row.PrincipalID,
					Role: row.RoleName, RoleKind: row.RoleKind, RoleDefinitionID: row.RoleDefinitionID,
					NotBefore: timeValue(row.NotBefore), ExpiresAt: timeValue(row.ExpiresAt),
				})
			}
			return out, err
		},
	}
}

// NewProjectVisitorsDataSource lists direct and rule-derived project visitor grants.
func NewProjectVisitorsDataSource() datasource.DataSource {
	return &projectCollection{
		suffix: "project_visitors", key: "visitors",
		description: "Lists a project's direct and rule-derived visitor grants. Requires federation.project_visitors, project.manage_visitors, and a session or dev credential.",
		fields: map[string]schema.Attribute{
			"visitor_id": observedString(), "binding_id": observedString(), "principal": observedString(),
			"issuer": observedString(), "email": observedString(), "subject": observedString(),
			"status": observedString(), "issuer_accepted": schema.BoolAttribute{Computed: true}, "workload_class": observedString(),
			"source": observedString(), "source_rule_id": observedString(), "not_before": observedString(), "expires_at": observedString(),
		},
		list: func(ctx context.Context, client *hub.Client, projectID string) (any, error) {
			rows, err := listVisitors(ctx, client, projectID)
			out := make([]visitorObservation, 0, len(rows))
			for _, row := range rows {
				out = append(out, visitorObservation{
					VisitorID: row.ID, BindingID: row.BindingID, Principal: row.Principal,
					Issuer: row.Issuer, Email: stringValue(row.Email), Subject: stringValue(row.Subject),
					Status: row.Status, IssuerAccepted: types.BoolPointerValue(row.IssuerAccepted), WorkloadClass: stringValue(row.WorkloadClass),
					Source: row.Source, SourceRuleID: stringValue(row.SourceRuleID), NotBefore: timeValue(row.NotBefore), ExpiresAt: timeValue(row.ExpiresAt),
				})
			}
			return out, err
		},
	}
}

type memberObservation struct {
	BindingID        string       `tfsdk:"binding_id"`
	PrincipalType    string       `tfsdk:"principal_type"`
	PrincipalID      string       `tfsdk:"principal_id"`
	Role             string       `tfsdk:"role"`
	RoleKind         string       `tfsdk:"role_kind"`
	RoleDefinitionID string       `tfsdk:"role_definition_id"`
	NotBefore        types.String `tfsdk:"not_before"`
	ExpiresAt        types.String `tfsdk:"expires_at"`
}

type visitorObservation struct {
	VisitorID      string       `tfsdk:"visitor_id"`
	BindingID      string       `tfsdk:"binding_id"`
	Principal      string       `tfsdk:"principal"`
	Issuer         string       `tfsdk:"issuer"`
	Email          types.String `tfsdk:"email"`
	Subject        types.String `tfsdk:"subject"`
	Status         string       `tfsdk:"status"`
	IssuerAccepted types.Bool   `tfsdk:"issuer_accepted"`
	WorkloadClass  types.String `tfsdk:"workload_class"`
	Source         string       `tfsdk:"source"`
	SourceRuleID   types.String `tfsdk:"source_rule_id"`
	NotBefore      types.String `tfsdk:"not_before"`
	ExpiresAt      types.String `tfsdk:"expires_at"`
}

type projectCollection struct {
	client                   *hub.Client
	suffix, key, description string
	fields                   map[string]schema.Attribute
	list                     func(context.Context, *hub.Client, string) (any, error)
}

var _ datasource.DataSourceWithConfigure = (*projectCollection)(nil)

func observedString() schema.StringAttribute { return schema.StringAttribute{Computed: true} }

func (d *projectCollection) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + d.suffix
}

func (d *projectCollection) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: d.description,
		Attributes: map[string]schema.Attribute{
			"project_id": schema.StringAttribute{Required: true, Validators: []validator.String{uuidCheck}},
			d.key:        schema.ListNestedAttribute{Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: d.fields}},
		},
	}
}

func (d *projectCollection) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = configuredClient(req.ProviderData, &resp.Diagnostics)
}

func (d *projectCollection) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var projectID string
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, pathProjectID, &projectID)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !canonicalUUID.MatchString(projectID) {
		resp.Diagnostics.AddError("Invalid project UUID", uuidCheck.description)
		return
	}
	rows, err := d.list(ctx, d.client, projectID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read project "+d.key, fmt.Sprintf("Project %s: %s", projectID, err))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, pathProjectID, projectID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(d.key), rows)...)
}

// NewVisitorGrantsDataSource lists the authenticated visitor's own grants.
func NewVisitorGrantsDataSource() datasource.DataSource { return &visitorGrantsDataSource{} }

type visitorGrantsDataSource struct{ client *hub.Client }

var _ datasource.DataSourceWithConfigure = (*visitorGrantsDataSource)(nil)

type ownGrant struct {
	ProjectID   string     `json:"projectId"`
	ProjectSlug string     `json:"projectSlug"`
	ProjectName string     `json:"projectName"`
	Status      string     `json:"status"`
	NotBefore   *time.Time `json:"notBefore"`
	ExpiresAt   *time.Time `json:"expiresAt"`
}

type ownGrantObservation struct {
	ProjectID   string       `tfsdk:"project_id"`
	ProjectSlug string       `tfsdk:"project_slug"`
	ProjectName string       `tfsdk:"project_name"`
	Status      string       `tfsdk:"status"`
	NotBefore   types.String `tfsdk:"not_before"`
	ExpiresAt   types.String `tfsdk:"expires_at"`
}

func (d *visitorGrantsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_visitor_grants"
}

func (d *visitorGrantsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Lists only the authenticated federated visitor's own grants across projects. Requires federation.project_visitors and a visitor identity. Status describes the time window: active, scheduled, or expired.",
		Attributes: map[string]schema.Attribute{
			"visitor_id": observedString(),
			"grants": schema.ListNestedAttribute{
				Computed: true,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"project_id": observedString(), "project_slug": observedString(), "project_name": observedString(),
					"status": observedString(), "not_before": observedString(), "expires_at": observedString(),
				}},
			},
		},
	}
}

func (d *visitorGrantsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = configuredClient(req.ProviderData, &resp.Diagnostics)
}

func (d *visitorGrantsDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	id, rows, err := listOwnGrants(ctx, d.client)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read own visitor grants", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("visitor_id"), id)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("grants"), rows)...)
}

func listOwnGrants(ctx context.Context, client *hub.Client) (string, []ownGrantObservation, error) {
	me, err := caller(ctx, client)
	if err != nil {
		return "", nil, err
	}
	if me.PrincipalKind != "visitor" {
		return "", nil, errors.New("the Hub credential must identify a federated visitor; this is not an administrative grant list")
	}
	var list struct {
		resultFlags
		Grants []ownGrant `json:"grants"`
	}
	resp, err := request(ctx, client, hub.Request{Method: http.MethodGet, Segments: []string{"users", "me", "visitor-grants"}}, http.StatusOK, &list)
	if err != nil {
		return "", nil, fmt.Errorf("%w; check the visitor credential and federation.project_visitors", err)
	}
	if list.incomplete() || list.Grants == nil {
		return "", nil, responseError(resp, "the Hub did not return a complete own-grant list")
	}
	out := make([]ownGrantObservation, 0, len(list.Grants))
	projects := make(map[string]bool)
	for _, row := range list.Grants {
		if !canonicalUUID.MatchString(row.ProjectID) || projects[row.ProjectID] || row.ProjectName == "" || row.ProjectSlug == "" ||
			(row.Status != "active" && row.Status != "scheduled" && row.Status != "expired") || !orderedWindow(row.NotBefore, row.ExpiresAt) {
			return "", nil, responseError(resp, "the own-grant list contains an invalid or duplicate project")
		}
		projects[row.ProjectID] = true
		out = append(out, ownGrantObservation{
			ProjectID: row.ProjectID, ProjectSlug: row.ProjectSlug, ProjectName: row.ProjectName, Status: row.Status,
			NotBefore: timeValue(row.NotBefore), ExpiresAt: timeValue(row.ExpiresAt),
		})
	}
	slices.SortFunc(out, func(a, b ownGrantObservation) int { return strings.Compare(a.ProjectID, b.ProjectID) })
	return me.ID, out, nil
}
