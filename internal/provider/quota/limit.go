package quota

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type limitModel struct {
	ID           types.String `tfsdk:"id"`
	Name         types.String `tfsdk:"name"`
	ResourceType types.String `tfsdk:"resource_type"`
	Unit         types.String `tfsdk:"unit"`
	Description  types.String `tfsdk:"description"`
	DefaultValue types.Int64  `tfsdk:"default_value"`
	System       types.Bool   `tfsdk:"system"`
	UpdatedAt    types.String `tfsdk:"updated_at"`
}

type limitSettings struct {
	Name         string `json:"name"`
	ResourceType string `json:"resourceType"`
	Unit         string `json:"unit"`
	Description  string `json:"description"`
	DefaultValue int64  `json:"defaultValue"`
}

type limitItem struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	ResourceType string    `json:"resourceType"`
	Unit         *string   `json:"unit"`
	Description  *string   `json:"description"`
	DefaultValue *int64    `json:"defaultValue"`
	System       *bool     `json:"system"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

func (item limitItem) model() limitModel {
	return limitModel{
		ID: types.StringValue(item.ID), Name: types.StringValue(item.Name),
		ResourceType: types.StringValue(item.ResourceType), Unit: types.StringPointerValue(item.Unit),
		Description: types.StringPointerValue(item.Description), DefaultValue: types.Int64PointerValue(item.DefaultValue),
		System: types.BoolPointerValue(item.System), UpdatedAt: types.StringValue(item.UpdatedAt.UTC().Format(time.RFC3339Nano)),
	}
}

func (m limitModel) settings() limitSettings {
	return limitSettings{
		Name: m.Name.ValueString(), ResourceType: m.ResourceType.ValueString(), Unit: m.Unit.ValueString(),
		Description: m.Description.ValueString(), DefaultValue: m.DefaultValue.ValueInt64(),
	}
}

func (m limitModel) validate() error {
	if m.DefaultValue.IsNull() || !allKnown(m.Name, m.ResourceType, m.Unit, m.Description, m.DefaultValue) {
		return errors.New("limit settings must be known, including default_value")
	}
	return validateLimitInput(m.settings())
}

func (item limitItem) valid(expectedID string) bool {
	return validID(item.ID) && (expectedID == "" || item.ID == expectedID) &&
		item.System != nil && item.Unit != nil && item.Description != nil && item.DefaultValue != nil && *item.DefaultValue >= 0 &&
		!item.UpdatedAt.IsZero() && item.Name != "" && item.ResourceType != ""
}

func readLimit(ctx context.Context, client *hub.Client, id string) (limitItem, error) {
	var item limitItem
	if !validID(id) {
		return item, errors.New("limit ID must be a canonical UUID")
	}
	err := send(ctx, client, hub.Request{Method: http.MethodGet, Segments: []string{"admin", "limits", id}}, http.StatusOK, &item)
	if err != nil {
		return item, itemError(err)
	}
	if !item.valid(id) {
		return item, errors.New("Hub did not return a complete limit definition with the requested ID")
	}
	return item, nil
}

// NewLimitResource manages a single custom limit definition.
func NewLimitResource() resource.Resource { return &limitResource{} }

type limitResource struct{ client *hub.Client }

var (
	_ resource.ResourceWithConfigure   = (*limitResource)(nil)
	_ resource.ResourceWithImportState = (*limitResource)(nil)
)

func (*limitResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_limit"
}

func (*limitResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages one custom Hub limit. Use a single writer. Remove its entitlements before destroying it. System-seeded limits are read-only.",
		Attributes: map[string]schema.Attribute{
			"id":            schema.StringAttribute{Computed: true},
			"name":          schema.StringAttribute{Required: true},
			"resource_type": schema.StringAttribute{Required: true},
			"unit":          schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("")},
			"description":   schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("")},
			"default_value": schema.Int64Attribute{Required: true, Description: "Nonnegative default. Zero means unlimited."},
			"system":        schema.BoolAttribute{Computed: true},
			"updated_at":    schema.StringAttribute{Computed: true},
		},
	}
}

func (r *limitResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *limitResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	item, err := r.readOwned(ctx, req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot import limit", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, item.model())...)
}

func (r *limitResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan limitModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := plan.validate(); err != nil {
		resp.Diagnostics.AddError("Invalid limit settings", err.Error())
		return
	}
	state, err := r.write(ctx, plan, http.MethodPost, "")
	if err != nil {
		writeError(&resp.Diagnostics, "Cannot create limit", http.MethodPost, err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (r *limitResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state limitModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	item, err := r.readOwned(ctx, state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Cannot read limit", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, item.model())...)
}

func (r *limitResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var state, plan limitModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := plan.validate(); err != nil {
		resp.Diagnostics.AddError("Invalid limit settings", err.Error())
		return
	}
	id := state.ID.ValueString()
	if err := r.checkCurrent(ctx, state); err != nil {
		resp.Diagnostics.AddError("Cannot update limit", err.Error())
		return
	}
	next, err := r.write(ctx, plan, http.MethodPut, id)
	if err != nil {
		writeError(&resp.Diagnostics, "Cannot update limit", http.MethodPut, err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, next)...)
}

func (r *limitResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state limitModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.checkCurrent(ctx, state); err != nil {
		resp.Diagnostics.AddError("Cannot delete limit", err.Error())
		return
	}
	id := state.ID.ValueString()
	var bindings struct {
		Items      []struct{} `json:"items"`
		TotalCount *int       `json:"totalCount"`
	}
	err := send(ctx, r.client, hub.Request{
		Method: http.MethodGet, Segments: []string{"admin", "limits", id, "entitlements"},
	}, http.StatusOK, &bindings)
	if err != nil {
		resp.Diagnostics.AddError("Cannot check limit entitlements", err.Error())
		return
	}
	if bindings.Items == nil || bindings.TotalCount == nil || *bindings.TotalCount != len(bindings.Items) {
		resp.Diagnostics.AddError("Cannot delete limit", "The Hub did not return a complete entitlement list.")
		return
	}
	if len(bindings.Items) != 0 {
		resp.Diagnostics.AddError("Cannot delete limit with entitlements", "Remove dependent entitlements through their own lifecycle first.")
		return
	}
	err = send(ctx, r.client, hub.Request{Method: http.MethodDelete, Segments: []string{"admin", "limits", id}}, http.StatusNoContent, nil)
	if err != nil {
		writeError(&resp.Diagnostics, "Cannot delete limit", http.MethodDelete, itemError(err))
	}
}

func (r *limitResource) readOwned(ctx context.Context, id string) (limitItem, error) {
	item, err := readLimit(ctx, r.client, id)
	if err != nil {
		return item, err
	}
	if *item.System {
		return item, errors.New("system-seeded limits cannot be managed; use the limit data source")
	}
	return item, nil
}

func (r *limitResource) checkCurrent(ctx context.Context, state limitModel) error {
	item, err := r.readOwned(ctx, state.ID.ValueString())
	if err != nil {
		return err
	}
	if current := item.model(); current.UpdatedAt != state.UpdatedAt || current.settings() != state.settings() {
		return errors.New("limit changed after it was read; refresh and plan again")
	}
	return nil
}

func (r *limitResource) write(ctx context.Context, plan limitModel, method, id string) (limitModel, error) {
	input := plan.settings()
	segments, status := []string{"admin", "limits"}, http.StatusCreated
	if id != "" {
		segments, status = append(segments, id), http.StatusOK
	}
	var result limitItem
	err := send(ctx, r.client, hub.Request{Method: method, Segments: segments, Body: input}, status, &result)
	if err != nil {
		return limitModel{}, err
	}
	if !result.valid(id) || *result.System {
		if validID(result.ID) && (id == "" || result.ID == id) {
			return limitModel{}, fmt.Errorf("Hub returned an incomplete or unexpected definition for limit %s after the write", result.ID)
		}
		return limitModel{}, errors.New("Hub did not return the expected custom limit after the write")
	}
	item, err := r.readOwned(ctx, result.ID)
	if err != nil {
		return limitModel{}, fmt.Errorf("readback of limit %s failed: %w", result.ID, err)
	}
	state := item.model()
	if state.settings() != input {
		return limitModel{}, fmt.Errorf("the returned definition of limit %s does not match the requested values", result.ID)
	}
	return state, nil
}
