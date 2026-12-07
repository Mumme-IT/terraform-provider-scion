// Package accessconstraint implements read-only views of Scion access constraints.
package accessconstraint

import (
	"context"
	"errors"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
)

// NewAccessConstraintsDataSource returns the Hub access constraint inventory.
func NewAccessConstraintsDataSource() datasource.DataSource {
	return &constraintsDataSource{}
}

type readClient struct{ client *hub.Client }

func (d *readClient) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*hub.Client)
	if !ok || client == nil {
		resp.Diagnostics.AddError("Unexpected Scion provider configuration", "The access constraint data source requires a configured Hub client.")
		return
	}
	d.client = client
}

type constraintsDataSource struct{ readClient }

var _ datasource.DataSourceWithConfigure = (*constraintsDataSource)(nil)

type constraintsModel struct {
	ProjectID   *string             `tfsdk:"project_id"`
	PageSize    *int64              `tfsdk:"page_size"`
	Visibility  string              `tfsdk:"visibility"`
	TotalCount  int64               `tfsdk:"total_count"`
	Constraints []constraintSummary `tfsdk:"constraints"`
}

type constraintSummary struct {
	ID                     string            `tfsdk:"id"`
	Name                   string            `tfsdk:"name"`
	Purpose                string            `tfsdk:"purpose"`
	Revision               string            `tfsdk:"revision"`
	Subject                constraintSubject `tfsdk:"subject"`
	Scope                  constraintScope   `tfsdk:"scope"`
	MaximumPermissionCount int64             `tfsdk:"maximum_permission_count"`
	Status                 string            `tfsdk:"status"`
	Health                 string            `tfsdk:"health"`
	NotBefore              *string           `tfsdk:"not_before"`
	ExpiresAt              *string           `tfsdk:"expires_at"`
}

type constraintSubject struct {
	Kind          string  `tfsdk:"kind"`
	PrincipalType *string `tfsdk:"principal_type"`
	PrincipalID   *string `tfsdk:"principal_id"`
	GroupID       *string `tfsdk:"group_id"`
}

type constraintScope struct {
	Type      string  `tfsdk:"type"`
	ProjectID *string `tfsdk:"project_id"`
}

var pageSizeAttribute = schema.Int64Attribute{
	Optional: true, Description: "Hub page size from 1 through 200; defaults to 50. The data source reads all pages.",
}

func (*constraintsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_access_constraints"
}

func (*constraintsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads Hub access constraint summaries. Requires hub.access_constraints and the Hub permission access_constraint.read.",
		Attributes: map[string]schema.Attribute{
			"project_id": schema.StringAttribute{Optional: true, Description: "Filter to constraints scoped to this project UUID. This does not change the required Hub permission."},
			"page_size":  pageSizeAttribute,
			"visibility": schema.StringAttribute{Computed: true, Description: "Always hub, including for a project filter."},
			"total_count": schema.Int64Attribute{
				Computed: true, Description: "Number of matching constraints reported by the Hub. Pages are not a snapshot.",
			},
			"constraints": schema.ListNestedAttribute{
				Computed: true, Description: "Matching constraint summaries, including degraded constraints reported by the Hub.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"id":                       schema.StringAttribute{Computed: true},
					"name":                     schema.StringAttribute{Computed: true},
					"purpose":                  schema.StringAttribute{Computed: true},
					"revision":                 schema.StringAttribute{Computed: true, Description: "Decimal revision of the constraint record, not a Hub-wide revision."},
					"maximum_permission_count": schema.Int64Attribute{Computed: true},
					"status":                   schema.StringAttribute{Computed: true},
					"health":                   schema.StringAttribute{Computed: true},
					"not_before":               schema.StringAttribute{Computed: true, Description: "UTC timestamp, or null if unbounded."},
					"expires_at":               schema.StringAttribute{Computed: true, Description: "UTC timestamp, or null if unbounded."},
					"subject": schema.SingleNestedAttribute{
						Computed: true, Attributes: map[string]schema.Attribute{
							"kind":           schema.StringAttribute{Computed: true},
							"principal_type": schema.StringAttribute{Computed: true},
							"principal_id":   schema.StringAttribute{Computed: true},
							"group_id":       schema.StringAttribute{Computed: true},
						},
					},
					"scope": schema.SingleNestedAttribute{
						Computed: true, Attributes: map[string]schema.Attribute{
							"type":       schema.StringAttribute{Computed: true},
							"project_id": schema.StringAttribute{Computed: true},
						},
					},
				}},
			},
		},
	}
}

func (d *constraintsDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model constraintsModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if model.ProjectID != nil && !validUUID(*model.ProjectID) {
		resp.Diagnostics.AddError("Invalid project_id", "Use a canonical lowercase project UUID.")
		return
	}
	pageSize, err := readPageSize(model.PageSize)
	if err != nil {
		resp.Diagnostics.AddError("Invalid page_size", err.Error())
		return
	}
	readCtx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	rows, err := readConstraints(readCtx, d.client, model.ProjectID, pageSize)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read Hub access constraints", err.Error())
		return
	}
	model.Constraints = rows
	model.TotalCount = int64(len(rows))
	model.Visibility = "hub"
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
}

const (
	readTimeout = 2 * time.Minute
	maxPageSize = 200
)

func readPageSize(configured *int64) (int, error) {
	if configured == nil {
		return 50, nil
	}
	if *configured < 1 || *configured > maxPageSize {
		return 0, errors.New("page_size must be between 1 and 200")
	}
	return int(*configured), nil
}
