package accessconstraint

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
)

// NewAccessConstraintAuditDataSource returns the retained audit summary for a live constraint.
func NewAccessConstraintAuditDataSource() datasource.DataSource {
	return &auditDataSource{}
}

type auditDataSource struct{ readClient }

var _ datasource.DataSourceWithConfigure = (*auditDataSource)(nil)

const auditRetentionLimit = 1000

type auditModel struct {
	ConstraintID     string       `tfsdk:"constraint_id"`
	PageSize         *int64       `tfsdk:"page_size"`
	Visibility       string       `tfsdk:"visibility"`
	TotalCount       int64        `tfsdk:"total_count"`
	RetentionMaxRows int64        `tfsdk:"retention_max_rows"`
	Events           []auditEvent `tfsdk:"events"`
}

type auditEvent struct {
	Operation      string  `tfsdk:"operation"`
	Timestamp      string  `tfsdk:"timestamp"`
	BeforeRevision *string `tfsdk:"before_revision"`
	AfterRevision  string  `tfsdk:"after_revision"`
}

func (*auditDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_access_constraint_audit"
}

func (*auditDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads retained audit summaries for one live access constraint. Requires hub.access_constraints and the Hub permission hub.audit.read.",
		Attributes: map[string]schema.Attribute{
			"constraint_id":      schema.StringAttribute{Required: true, Description: "Canonical UUID of the live access constraint."},
			"page_size":          pageSizeAttribute,
			"visibility":         schema.StringAttribute{Computed: true, Description: "Always constraint_audit."},
			"total_count":        schema.Int64Attribute{Computed: true, Description: "Current number of retained events. Pages are not a snapshot, and this is not a lifetime count."},
			"retention_max_rows": schema.Int64Attribute{Computed: true, Description: "Maximum number of retained events for this constraint."},
			"events": schema.ListNestedAttribute{
				Computed: true, Description: "Retained event summaries, newest first. Identifiers, actors, and payloads are not stored.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"operation":       schema.StringAttribute{Computed: true},
					"timestamp":       schema.StringAttribute{Computed: true, Description: "UTC timestamp."},
					"before_revision": schema.StringAttribute{Computed: true, Description: "Decimal revision before the event; null for create."},
					"after_revision":  schema.StringAttribute{Computed: true, Description: "Decimal revision after the event."},
				}},
			},
		},
	}
}

func (d *auditDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model auditModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !validUUID(model.ConstraintID) {
		resp.Diagnostics.AddError("Invalid constraint_id", "Use a canonical lowercase constraint UUID.")
		return
	}
	pageSize, err := readPageSize(model.PageSize)
	if err != nil {
		resp.Diagnostics.AddError("Invalid page_size", err.Error())
		return
	}
	readCtx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	rows, err := readAudit(readCtx, d.client, model.ConstraintID, pageSize)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read Hub access constraint audit", err.Error())
		return
	}
	model.Events = rows
	model.TotalCount = int64(len(rows))
	model.RetentionMaxRows = auditRetentionLimit
	model.Visibility = "constraint_audit"
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
}

type auditEventWire struct {
	ID             string          `json:"id"`
	ConstraintID   string          `json:"constraintId"`
	Operation      string          `json:"operation"`
	Timestamp      time.Time       `json:"timestamp"`
	BeforeRevision json.RawMessage `json:"beforeRevision"`
	AfterRevision  string          `json:"afterRevision"`
}

func readAudit(ctx context.Context, client *hub.Client, id string, pageSize int) ([]auditEvent, error) {
	var previousTime time.Time
	var previousID string
	return readPages(ctx, client, []string{"admin", "access-constraints", id, "audit"}, make(url.Values), pageSize, auditRetentionLimit,
		func(row auditEventWire) (string, auditEvent, error) {
			value, err := row.summary(id)
			if err != nil {
				return "", auditEvent{}, err
			}
			if previousID != "" && (row.Timestamp.After(previousTime) || (row.Timestamp.Equal(previousTime) && row.ID >= previousID)) {
				return "", auditEvent{}, errors.New("the Hub returned audit events outside the expected timestamp and ID order")
			}
			previousTime, previousID = row.Timestamp, row.ID
			return row.ID, value, nil
		})
}

func (r auditEventWire) summary(id string) (auditEvent, error) {
	if !validUUID(r.ID) || r.ConstraintID != id || r.Timestamp.IsZero() || !validRevision(r.AfterRevision) {
		return auditEvent{}, errors.New("the Hub returned an invalid audit event or a different constraint")
	}
	var before *string
	if err := json.Unmarshal(r.BeforeRevision, &before); err != nil {
		return auditEvent{}, errors.New("the Hub returned an invalid beforeRevision for an audit event")
	}
	switch r.Operation {
	case "create":
		if before != nil || r.AfterRevision != "1" {
			return auditEvent{}, errors.New("the Hub returned invalid create revisions for an audit event")
		}
	case "update", "recovery_disable", "recovery_enable":
		if before == nil || !validRevision(*before) {
			return auditEvent{}, errors.New("the Hub did not report a valid prior revision for an audit event")
		}
		previous, _ := strconv.ParseInt(*before, 10, 64)
		after, _ := strconv.ParseInt(r.AfterRevision, 10, 64)
		if after-previous != 1 {
			return auditEvent{}, errors.New("the Hub returned nonconsecutive revisions for an audit event")
		}
	default:
		return auditEvent{}, errors.New("the Hub returned an unknown access constraint audit operation")
	}
	return auditEvent{
		Operation: r.Operation, Timestamp: r.Timestamp.UTC().Format(time.RFC3339Nano),
		BeforeRevision: before, AfterRevision: r.AfterRevision,
	}, nil
}
