package projectsettings

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type decisionsDataSource struct{ connection }

// NewMessagePolicyDecisionsDataSource reads bounded decision metadata without message content.
func NewMessagePolicyDecisionsDataSource() datasource.DataSource { return &decisionsDataSource{} }

type decision struct {
	ID             string `json:"id" tfsdk:"id"`
	PolicyID       string `json:"policy_id" tfsdk:"policy_id"`
	PolicyRevision int64  `json:"policy_revision" tfsdk:"policy_revision"`
	Mode           string `json:"mode" tfsdk:"mode"`
	Surface        string `json:"surface" tfsdk:"surface"`
	Class          string `json:"class" tfsdk:"class"`
	Action         string `json:"action" tfsdk:"action"`
	CreatedAt      string `json:"created_at" tfsdk:"created_at"`
}

func (*decisionsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_message_policy_decisions"
}

func (*decisionsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads a bounded, newest-first snapshot of message policy decision metadata. Excludes messages, participants, reasons and evaluation payloads. Requires project.manage_message_policies and the hub.message_policies experiment.",
		Attributes: map[string]schema.Attribute{
			"project_id":  schema.StringAttribute{Required: true, Description: "Canonical project UUID."},
			"policy_id":   schema.StringAttribute{Optional: true, Description: "Canonical policy UUID. Includes historical decisions for a deleted policy."},
			"limit":       schema.Int64Attribute{Optional: true, Description: "Maximum number of decisions to return (1–200, default 50)."},
			"total_count": schema.Int64Attribute{Computed: true},
			"truncated":   schema.BoolAttribute{Computed: true, Description: "More decisions match than the configured limit."},
			"decisions": schema.ListNestedAttribute{
				Computed: true,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"id":              schema.StringAttribute{Computed: true},
					"policy_id":       schema.StringAttribute{Computed: true},
					"policy_revision": schema.Int64Attribute{Computed: true},
					"mode":            schema.StringAttribute{Computed: true},
					"surface":         schema.StringAttribute{Computed: true},
					"class":           schema.StringAttribute{Computed: true},
					"action":          schema.StringAttribute{Computed: true},
					"created_at":      schema.StringAttribute{Computed: true},
				}},
			},
		},
	}
}

func (d *decisionsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.configure(req.ProviderData, &resp.Diagnostics)
}

func (d *decisionsDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var state struct {
		ProjectID types.String `tfsdk:"project_id"`
		PolicyID  types.String `tfsdk:"policy_id"`
		Limit     types.Int64  `tfsdk:"limit"`
		Total     int          `tfsdk:"total_count"`
		Truncated bool         `tfsdk:"truncated"`
		Decisions []decision   `tfsdk:"decisions"`
	}
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, projectIDPath, &state.ProjectID)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("policy_id"), &state.PolicyID)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("limit"), &state.Limit)...)
	if resp.Diagnostics.HasError() || !validProject(state.ProjectID.ValueString(), &resp.Diagnostics) {
		return
	}
	policy := state.PolicyID.ValueString()
	if !state.PolicyID.IsNull() && !isUUID(policy) {
		resp.Diagnostics.AddError("Invalid message policy ID", "Use a canonical lowercase policy UUID.")
		return
	}
	limit := 50
	if !state.Limit.IsNull() {
		if state.Limit.ValueInt64() < 1 || state.Limit.ValueInt64() > 200 {
			resp.Diagnostics.AddError("Invalid decision limit", "Use an integer from 1 to 200.")
			return
		}
		limit = int(state.Limit.ValueInt64())
	}
	var err error
	state.Decisions, state.Total, err = d.snapshot(ctx, state.ProjectID.ValueString(), policy, limit)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read message policy decisions", err.Error())
		return
	}
	state.Truncated = len(state.Decisions) < state.Total
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (d *decisionsDataSource) snapshot(ctx context.Context, project, policy string, limit int) ([]decision, int, error) {
	query := url.Values{}
	if policy != "" {
		query.Set("policy_id", policy)
	}
	items := make([]decision, 0)
	total := -1
	seenCursors, seenIDs := make(map[string]bool), make(map[string]bool)
	for {
		pageSize := min(50, limit-len(items))
		query.Set("limit", strconv.Itoa(pageSize))
		var page struct {
			Rows []struct {
				decision
				ProjectID string `json:"project_id"`
			} `json:"decisions"`
			Cursor string `json:"next_cursor"`
			Total  *int   `json:"total_count"`
		}
		err := d.request(ctx, hub.Request{Method: http.MethodGet, Segments: policyRoute(project, "decisions"), Query: query}, http.StatusOK, &page)
		if err != nil {
			return nil, 0, err
		}
		if page.Rows == nil || page.Total == nil || *page.Total < len(items)+len(page.Rows) ||
			(total >= 0 && *page.Total != total) || len(page.Rows) > pageSize {
			return nil, 0, errors.New("the Hub returned an incomplete or changing decision list")
		}
		total = *page.Total
		for _, row := range page.Rows {
			timestamp, err := time.Parse(time.RFC3339Nano, row.CreatedAt)
			if row.ProjectID != project || !isUUID(row.ID) || seenIDs[row.ID] || !isUUID(row.PolicyID) ||
				(policy != "" && row.PolicyID != policy) || row.PolicyRevision <= 0 ||
				!validMode(row.Mode) || !validSurface(row.Surface) || !validClass(row.Class) ||
				!validDecisionAction(row.Action) || err != nil || timestamp.IsZero() {
				return nil, 0, errors.New("the Hub returned invalid, duplicate or out-of-scope decision metadata")
			}
			seenIDs[row.ID] = true
			row.CreatedAt = timestamp.UTC().Format(time.RFC3339Nano)
			items = append(items, row.decision)
		}
		if page.Cursor == "" {
			if len(items) == total {
				return items, total, nil
			}
			return nil, 0, errors.New("the decision list ended before its reported total")
		}
		if seenCursors[page.Cursor] || len(page.Rows) == 0 || len(items) >= total {
			return nil, 0, errors.New("the Hub returned inconsistent decision pagination")
		}
		if len(items) == limit {
			return items, total, nil
		}
		seenCursors[page.Cursor] = true
		query.Set("cursor", page.Cursor)
	}
}
