package quota

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
)

type snapshot[T any] struct {
	name   string
	schema schema.Schema
	client *hub.Client
	load   func(context.Context, *hub.Client, *T) error
}

func (s *snapshot[T]) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + s.name
}

func (s *snapshot[T]) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = s.schema
}

func (s *snapshot[T]) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	s.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (s *snapshot[T]) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model T
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := s.load(ctx, s.client, &model); err != nil {
		resp.Diagnostics.AddError("Cannot read Scion "+s.name, err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
}

func gatedReadError(ctx context.Context, client *hub.Client, gate string, err error) error {
	var apiErr *hub.APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	if apiErr.StatusCode != http.StatusNotFound {
		return err
	}

	// This is an optional read after a 404, never an authorization prerequisite.
	// Both Tokenomics gates are in the authenticated Web experiment view.
	// On the pinned API the route 404 alone proves neither gate nor item absence.
	var flags struct {
		Experiments map[string]*bool `json:"experiments"`
	}
	probe := hub.Request{Method: http.MethodGet, Segments: []string{"experiments"}}
	if send(ctx, client, probe, http.StatusOK, &flags) == nil {
		if enabled := flags.Experiments[gate]; enabled != nil {
			if !*enabled {
				return fmt.Errorf("%w: the Hub reports %s disabled", err, gate)
			}
			return fmt.Errorf("%w: the Hub reports %s enabled, but the route or target could not be verified", err, gate)
		}
	}
	return fmt.Errorf("%w: cannot distinguish a disabled %s experiment from an unavailable route or target", err, gate)
}

// NewLimitDataSource reads one quota definition, including system-seeded limits.
func NewLimitDataSource() datasource.DataSource {
	return &snapshot[limitModel]{
		name: "limit",
		schema: schema.Schema{
			Description: "Reads one Hub quota definition by UUID, including a system-seeded definition.",
			Attributes: map[string]schema.Attribute{
				"id":            schema.StringAttribute{Required: true},
				"name":          schema.StringAttribute{Computed: true},
				"resource_type": schema.StringAttribute{Computed: true},
				"unit":          schema.StringAttribute{Computed: true},
				"description":   schema.StringAttribute{Computed: true},
				"default_value": schema.Int64Attribute{Computed: true, Description: "Zero means unlimited."},
				"system":        schema.BoolAttribute{Computed: true},
				"updated_at":    schema.StringAttribute{Computed: true},
			},
		},
		load: func(ctx context.Context, client *hub.Client, state *limitModel) error {
			item, err := readLimit(ctx, client, state.ID.ValueString())
			if err != nil {
				return err
			}
			*state = item.model()
			return nil
		},
	}
}

// NewEntitlementDataSource reads one entitlement by parent and binding UUID.
func NewEntitlementDataSource() datasource.DataSource {
	return &snapshot[entitlementModel]{
		name: "entitlement",
		schema: schema.Schema{
			Description: "Reads one entitlement binding for the requested quota definition.",
			Attributes: map[string]schema.Attribute{
				"id":           schema.StringAttribute{Required: true},
				"limit_id":     schema.StringAttribute{Required: true},
				"subject_type": schema.StringAttribute{Computed: true},
				"subject_id":   schema.StringAttribute{Computed: true},
				"scope_type":   schema.StringAttribute{Computed: true},
				"scope_id":     schema.StringAttribute{Computed: true},
				"value":        schema.Int64Attribute{Computed: true, Description: "Zero means unlimited."},
				"token_action": schema.StringAttribute{Computed: true},
				"updated_at":   schema.StringAttribute{Computed: true},
			},
		},
		load: func(ctx context.Context, client *hub.Client, state *entitlementModel) error {
			item, err := readEntitlement(ctx, client, state.LimitID.ValueString(), state.ID.ValueString())
			if err != nil {
				return err
			}
			*state = item.model()
			return nil
		},
	}
}
