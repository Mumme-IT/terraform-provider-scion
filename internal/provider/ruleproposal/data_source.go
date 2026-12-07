package ruleproposal

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewListDataSource returns the project-scoped trigger rule proposal list.
func NewListDataSource() datasource.DataSource {
	return &proposalDataSource{list: true}
}

// NewDetailDataSource returns the trigger rule proposal item data source.
func NewDetailDataSource() datasource.DataSource {
	return &proposalDataSource{}
}

type proposalDataSource struct {
	list   bool
	client *hub.Client
}

var _ datasource.DataSourceWithConfigure = (*proposalDataSource)(nil)

type proposalModel struct {
	ProjectID       string  `tfsdk:"project_id"`
	ProposalID      string  `tfsdk:"proposal_id"`
	Consumer        string  `tfsdk:"consumer"`
	TargetID        *string `tfsdk:"target_id"`
	BaseRevision    *int64  `tfsdk:"base_revision"`
	Verb            string  `tfsdk:"verb"`
	ContentDigest   string  `tfsdk:"content_digest"`
	Status          string  `tfsdk:"status"`
	CreatedAt       string  `tfsdk:"created_at"`
	UpdatedAt       string  `tfsdk:"updated_at"`
	ExpiresAt       string  `tfsdk:"expires_at"`
	DecidedAt       *string `tfsdk:"decided_at"`
	ProposerDeleted bool    `tfsdk:"proposer_deleted"`
	GovernsProposer bool    `tfsdk:"governs_proposer"`
}

type listModel struct {
	ProjectID  string          `tfsdk:"project_id"`
	Status     types.String    `tfsdk:"status"`
	TargetID   types.String    `tfsdk:"target_id"`
	Scope      string          `tfsdk:"scope"`
	TotalCount int64           `tfsdk:"total_count"`
	Proposals  []proposalModel `tfsdk:"proposals"`
}

func (d *proposalDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_rule_proposal"
	if d.list {
		resp.TypeName += "s"
	}
}

func (d *proposalDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	fields := map[string]schema.Attribute{
		"project_id":       schema.StringAttribute{Computed: true, Description: "Project UUID."},
		"proposal_id":      schema.StringAttribute{Computed: true, Description: "Proposal UUID."},
		"consumer":         schema.StringAttribute{Computed: true, Description: "Rule consumer: trigger."},
		"target_id":        schema.StringAttribute{Computed: true, Description: "Target trigger UUID, absent for create proposals."},
		"base_revision":    schema.Int64Attribute{Computed: true, Description: "Target revision reviewed by this proposal, absent for create proposals."},
		"verb":             schema.StringAttribute{Computed: true, Description: "Proposed trigger change: create, update, enable, or delete."},
		"content_digest":   schema.StringAttribute{Computed: true, Description: "Hub digest identifying the proposed content. Review the content in the Hub before approval."},
		"status":           schema.StringAttribute{Computed: true, Description: "Current Hub status of the proposal."},
		"created_at":       schema.StringAttribute{Computed: true, Description: "Creation timestamp (RFC 3339)."},
		"updated_at":       schema.StringAttribute{Computed: true, Description: "Update timestamp (RFC 3339)."},
		"expires_at":       schema.StringAttribute{Computed: true, Description: "Expiry timestamp (RFC 3339)."},
		"decided_at":       schema.StringAttribute{Computed: true, Description: "Decision timestamp (RFC 3339), if available."},
		"proposer_deleted": schema.BoolAttribute{Computed: true, Description: "Whether the Hub reports the proposing agent as deleted."},
		"governs_proposer": schema.BoolAttribute{Computed: true, Description: "Whether the proposed rule governs the proposing agent."},
	}
	if d.list {
		resp.Schema = schema.Schema{
			Description: "Lists trigger rule proposal metadata in a project. Requires the hub.rule_proposals experiment. Users need trigger.create; agents can only see their own proposals.",
			Attributes: map[string]schema.Attribute{
				"project_id":  schema.StringAttribute{Required: true, Description: "Project UUID."},
				"status":      schema.StringAttribute{Optional: true, Description: "Filter by pending, approved, rejected, withdrawn, stale, or expired."},
				"target_id":   schema.StringAttribute{Optional: true, Description: "Filter by target trigger UUID."},
				"scope":       schema.StringAttribute{Computed: true, Description: "Caller visibility: project, or caller for a proposing agent's own proposals."},
				"total_count": schema.Int64Attribute{Computed: true, Description: "Number of matching proposals in the caller's scope."},
				"proposals": schema.ListNestedAttribute{
					Computed:     true,
					NestedObject: schema.NestedAttributeObject{Attributes: fields},
					Description:  "Visible proposals, in the order returned by the Hub.",
				},
			},
		}
		return
	}
	fields["project_id"] = schema.StringAttribute{Required: true, Description: "Project UUID."}
	fields["proposal_id"] = schema.StringAttribute{Required: true, Description: "Proposal UUID."}
	resp.Schema = schema.Schema{
		Description: "Reads trigger rule proposal metadata in a project. Requires the hub.rule_proposals experiment. Users need trigger.create; agents can only see their own proposals.",
		Attributes:  fields,
	}
}

func (d *proposalDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = configuredClient(req.ProviderData, &resp.Diagnostics)
}

func configuredClient(data any, diags *diag.Diagnostics) *hub.Client {
	if data == nil {
		return nil
	}
	client, ok := data.(*hub.Client)
	if !ok || client == nil {
		diags.AddError("Scion rule proposal configuration failed", "The provider did not supply a Hub client.")
	}
	return client
}

func (d *proposalDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.client == nil {
		resp.Diagnostics.AddError("Cannot read Scion rule proposals", "Configure the Scion provider before reading rule proposals.")
		return
	}
	project := readString(ctx, req.Config, "project_id", validConfiguredUUID, false, false, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if d.list {
		d.readList(ctx, req.Config, resp, project.ValueString())
		return
	}
	id := readString(ctx, req.Config, "proposal_id", validConfiguredUUID, false, false, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	result, err := readProposal(ctx, d.client, strings.ToLower(project.ValueString()), strings.ToLower(id.ValueString()))
	if err != nil {
		resp.Diagnostics.AddError("Cannot read Scion rule proposal", fmt.Sprintf("Project %s, proposal %s: %s.", project.ValueString(), id.ValueString(), err))
		return
	}
	state := result.model()
	state.ProjectID, state.ProposalID = project.ValueString(), id.ValueString()
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (d *proposalDataSource) readList(ctx context.Context, config tfsdk.Config, resp *datasource.ReadResponse, projectID string) {
	status := readString(ctx, config, "status", configStatus, true, false, &resp.Diagnostics)
	targetID := readString(ctx, config, "target_id", validConfiguredUUID, true, false, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	proposals, scope, err := readList(ctx, d.client, strings.ToLower(projectID), status.ValueString(), strings.ToLower(targetID.ValueString()))
	if err != nil {
		resp.Diagnostics.AddError("Cannot list Scion rule proposals", fmt.Sprintf("Project %s: %s.", projectID, err))
		return
	}
	state := listModel{
		ProjectID:  projectID,
		Status:     status,
		TargetID:   targetID,
		Scope:      scope,
		TotalCount: int64(len(proposals)),
		Proposals:  make([]proposalModel, 0, len(proposals)),
	}
	for _, p := range proposals {
		state.Proposals = append(state.Proposals, p.model())
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (p proposal) model() proposalModel {
	model := proposalModel{
		ProjectID:       p.ProjectID,
		ProposalID:      p.ID,
		Consumer:        p.Consumer,
		TargetID:        p.TargetID,
		BaseRevision:    p.BaseRevision,
		Verb:            p.Verb,
		ContentDigest:   p.ContentDigest,
		Status:          p.Status,
		CreatedAt:       p.CreatedAt.Format(time.RFC3339Nano),
		UpdatedAt:       p.UpdatedAt.Format(time.RFC3339Nano),
		ExpiresAt:       p.ExpiresAt.Format(time.RFC3339Nano),
		ProposerDeleted: p.ProposerDeleted,
		GovernsProposer: p.GovernsProposer,
	}
	if p.DecidedAt != nil {
		decided := p.DecidedAt.Format(time.RFC3339Nano)
		model.DecidedAt = &decided
	}
	return model
}

func readString(ctx context.Context, config tfsdk.Config, name string, check func(string) string, optional, allowUnknown bool, diags *diag.Diagnostics) types.String {
	var value types.String
	attribute := path.Root(name)
	conversion := config.GetAttribute(ctx, attribute, &value)
	diags.Append(conversion...)
	if conversion.HasError() || (optional && value.IsNull()) || (allowUnknown && value.IsUnknown()) {
		return value
	}
	if value.IsUnknown() {
		diags.AddAttributeError(attribute, "Unknown rule proposal input", "The value must be known before contacting the Hub.")
	} else if check != nil {
		if detail := check(value.ValueString()); detail != "" {
			diags.AddAttributeError(attribute, "Invalid rule proposal input", detail)
		}
	}
	return value
}

func validConfiguredUUID(id string) string {
	if !validUUID(strings.ToLower(id)) {
		return "Supply a nonzero UUID in hyphenated form."
	}
	return ""
}

func configStatus(status string) string {
	if !validStatus(status) {
		return "Use pending, approved, rejected, withdrawn, stale, or expired."
	}
	return ""
}
