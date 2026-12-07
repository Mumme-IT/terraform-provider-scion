package adminsettings

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewInvitesDataSource returns the read-only Hub invitation-code inventory.
func NewInvitesDataSource() datasource.DataSource { return &invitesData{} }

type invitesData struct{ dataConnection }

func (*invitesData) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_invites"
}

func (*invitesData) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads Hub invitation metadata. Requires live user.invite authority and, for a Hub-scoped token, user:invite. Omits codes, prefixes, URLs, notes and creator data. A multi-page read is not a transactional snapshot.",
		Attributes: map[string]schema.Attribute{
			"invites": schema.MapNestedAttribute{Computed: true, Description: "Invitations keyed by UUID.", NestedObject: schema.NestedAttributeObject{
				Attributes: map[string]schema.Attribute{
					"expires_at": schema.StringAttribute{Computed: true, Description: "Expiry in UTC (RFC 3339)."},
					"max_uses":   schema.Int64Attribute{Computed: true, Description: "Maximum uses. Zero means unlimited."},
					"use_count":  schema.Int64Attribute{Computed: true},
					"revoked":    schema.BoolAttribute{Computed: true},
				},
			}},
			"total_count": schema.Int64Attribute{Computed: true},
		},
	}
}

type inviteRow struct {
	ID        string    `json:"id"`
	ExpiresAt time.Time `json:"expiresAt"`
	MaxUses   *int64    `json:"maxUses"`
	UseCount  *int64    `json:"useCount"`
	Revoked   *bool     `json:"revoked"`
}

type inviteSummary struct {
	ExpiresAt string `tfsdk:"expires_at"`
	MaxUses   int64  `tfsdk:"max_uses"`
	UseCount  int64  `tfsdk:"use_count"`
	Revoked   bool   `tfsdk:"revoked"`
}

func (row inviteRow) summary() (string, inviteSummary, error) {
	if row.ExpiresAt.IsZero() || row.MaxUses == nil || *row.MaxUses < 0 ||
		row.UseCount == nil || *row.UseCount < 0 || row.Revoked == nil {
		return "", inviteSummary{}, errors.New("the Hub did not return valid invitation metadata")
	}
	return row.ID, inviteSummary{
		ExpiresAt: row.ExpiresAt.UTC().Format(time.RFC3339Nano),
		MaxUses:   *row.MaxUses,
		UseCount:  *row.UseCount,
		Revoked:   *row.Revoked,
	}, nil
}

func (d *invitesData) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	fetch := func(query url.Values) ([]inviteRow, inventoryPage, error) {
		var body struct {
			inventoryPage
			Items []inviteRow `json:"items"`
		}
		err := d.call(ctx, http.MethodGet, []string{"admin", "invites"}, query, nil, &body, http.StatusOK)
		return body.Items, body.inventoryPage, err
	}
	// ListInviteCodes returns the UUID of the last row as its continuation cursor.
	invites, err := readInventory(fetch, inviteRow.summary, func(row inviteRow) string { return row.ID })
	if err != nil {
		resp.Diagnostics.AddError("Cannot read Hub invitations", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, struct {
		Invites    map[string]inviteSummary `tfsdk:"invites"`
		TotalCount int64                    `tfsdk:"total_count"`
	}{invites, int64(len(invites))})...)
}

// NewFederatedWorkloadsDataSource returns the read-only Hub workload inventory.
func NewFederatedWorkloadsDataSource() datasource.DataSource { return &federatedWorkloadsData{} }

type federatedWorkloadsData struct{ dataConnection }

func (*federatedWorkloadsData) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_federated_workloads"
}

func (*federatedWorkloadsData) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads Hub workload accounts. Requires federation.project_visitors and hub.config.read. A Hub-scoped token needs hub_config:read. Omits issuer, subject and display name. A multi-page read is not a transactional snapshot.",
		Attributes: map[string]schema.Attribute{
			"workloads": schema.MapNestedAttribute{Computed: true, Description: "Workload accounts keyed by UUID.", NestedObject: schema.NestedAttributeObject{
				Attributes: map[string]schema.Attribute{
					"class":  schema.StringAttribute{Computed: true, Description: "Agent or service class. Null if the Hub cannot resolve the class."},
					"status": schema.StringAttribute{Computed: true},
				},
			}},
			"total_count": schema.Int64Attribute{Computed: true},
		},
	}
}

type workloadRow struct {
	ID        string    `json:"id"`
	Class     string    `json:"class"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"createdAt"`
}

type workloadSummary struct {
	Class  types.String `tfsdk:"class"`
	Status string       `tfsdk:"status"`
}

func (row workloadRow) summary() (string, workloadSummary, error) {
	if row.CreatedAt.IsZero() {
		return "", workloadSummary{}, errors.New("the Hub did not return a valid workload creation timestamp")
	}
	switch row.Status {
	case "active", "suspended", "invited", "pending", "deleting":
	default:
		return "", workloadSummary{}, errors.New("the Hub did not return a known workload status")
	}
	class := types.StringNull()
	switch row.Class {
	case "agent", "service":
		class = types.StringValue(row.Class)
	case "":
		// The Hub omits class if its trusted issuer cannot be resolved.
	default:
		return "", workloadSummary{}, errors.New("the Hub did not return a known workload class")
	}
	return row.ID, workloadSummary{Class: class, Status: row.Status}, nil
}

func (d *federatedWorkloadsData) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	fetch := func(query url.Values) ([]workloadRow, inventoryPage, error) {
		var body struct {
			inventoryPage
			Workloads []workloadRow `json:"workloads"`
		}
		err := d.call(ctx, http.MethodGet, []string{"admin", "federated-workloads"}, query, nil, &body, http.StatusOK)
		return body.Workloads, body.inventoryPage, err
	}
	// The pinned store encodes the last row's UTC timestamp and UUID. Compare
	// against that row before forwarding the server's cursor unchanged.
	workloads, err := readInventory(fetch, workloadRow.summary, func(row workloadRow) string {
		return base64.URLEncoding.EncodeToString([]byte(row.CreatedAt.UTC().Format(time.RFC3339Nano) + "," + row.ID))
	})
	if err != nil {
		resp.Diagnostics.AddError("Cannot read Hub federated workloads", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, struct {
		Workloads  map[string]workloadSummary `tfsdk:"workloads"`
		TotalCount int64                      `tfsdk:"total_count"`
	}{workloads, int64(len(workloads))})...)
}

type inventoryPage struct {
	TotalCount *int            `json:"totalCount"`
	NextCursor string          `json:"nextCursor"`
	Error      json.RawMessage `json:"error"`
}

func readInventory[Row, View any](
	fetch func(url.Values) ([]Row, inventoryPage, error),
	project func(Row) (string, View, error),
	cursorFor func(Row) string,
) (map[string]View, error) {
	// Invitations use a fixed size of 50. Workloads use the pinned default of
	// 50. A multi-page read is not a transactional snapshot.
	const pageSize, maxPages = 50, 1000
	views := make(map[string]View)
	query := make(url.Values)
	var total int
	for page := range maxPages {
		rows, info, err := fetch(query)
		if err != nil {
			return nil, err
		}
		if rows == nil || info.TotalCount == nil || *info.TotalCount < 0 || len(rows) > pageSize ||
			len(info.Error) != 0 || (page != 0 && *info.TotalCount != total) {
			return nil, errors.New("the Hub did not return a consistent inventory page")
		}
		total = *info.TotalCount
		if total > pageSize*maxPages {
			return nil, errors.New("the Hub inventory exceeds the supported page limit")
		}
		for _, row := range rows {
			id, view, err := project(row)
			if err != nil {
				return nil, err
			}
			if _, duplicate := views[id]; duplicate || !canonicalUUID.MatchString(id) {
				return nil, errors.New("the Hub inventory contains an invalid or repeated UUID")
			}
			views[id] = view
		}
		if info.NextCursor == "" && len(views) == total {
			return views, nil
		}
		if info.NextCursor == "" || len(rows) != pageSize || len(views) >= total ||
			info.NextCursor != cursorFor(rows[len(rows)-1]) {
			return nil, errors.New("the Hub inventory is incomplete or its cursor does not advance")
		}
		query.Set("cursor", info.NextCursor)
	}
	return nil, errors.New("the Hub inventory exceeds the supported page limit")
}
