package quota

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type entitlementModel struct {
	ID          types.String `tfsdk:"id"`
	LimitID     types.String `tfsdk:"limit_id"`
	SubjectType types.String `tfsdk:"subject_type"`
	SubjectID   types.String `tfsdk:"subject_id"`
	ScopeType   types.String `tfsdk:"scope_type"`
	ScopeID     types.String `tfsdk:"scope_id"`
	Value       types.Int64  `tfsdk:"value"`
	TokenAction types.String `tfsdk:"token_action"`
	UpdatedAt   types.String `tfsdk:"updated_at"`
}

type entitlementSettings struct {
	SubjectType string  `json:"subjectType"`
	SubjectID   string  `json:"subjectId"`
	ScopeType   string  `json:"scopeType"`
	ScopeID     string  `json:"scopeId"`
	Value       int64   `json:"value"`
	TokenAction *string `json:"tokenAction,omitempty"`
}

type entitlementItem struct {
	ID          string    `json:"id"`
	LimitID     string    `json:"limitDefinitionId"`
	SubjectType string    `json:"subjectType"`
	SubjectID   *string   `json:"subjectId"`
	ScopeType   string    `json:"scopeType"`
	ScopeID     *string   `json:"scopeId"`
	Value       *int64    `json:"value"`
	TokenAction *string   `json:"tokenAction"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

func (item entitlementItem) model() entitlementModel {
	return entitlementModel{
		ID: types.StringValue(item.ID), LimitID: types.StringValue(item.LimitID), SubjectType: types.StringValue(item.SubjectType),
		SubjectID: types.StringPointerValue(item.SubjectID), ScopeType: types.StringValue(item.ScopeType), ScopeID: types.StringPointerValue(item.ScopeID),
		Value: types.Int64PointerValue(item.Value), TokenAction: types.StringPointerValue(item.TokenAction),
		UpdatedAt: types.StringValue(item.UpdatedAt.UTC().Format(time.RFC3339Nano)),
	}
}

func (m entitlementModel) settings() entitlementSettings {
	return entitlementSettings{
		SubjectType: m.SubjectType.ValueString(), SubjectID: m.SubjectID.ValueString(),
		ScopeType: m.ScopeType.ValueString(), ScopeID: m.ScopeID.ValueString(),
		Value: m.Value.ValueInt64(), TokenAction: m.TokenAction.ValueStringPointer(),
	}
}

func (m entitlementModel) validate() error {
	if !validID(m.LimitID.ValueString()) {
		return errors.New("limit_id must be a canonical UUID")
	}
	if m.Value.IsNull() || !allKnown(m.SubjectType, m.SubjectID, m.ScopeType, m.ScopeID, m.Value, m.TokenAction) {
		return errors.New("entitlement settings must be known, including value")
	}
	return validateBindingInput(m.settings())
}

func (item entitlementItem) valid(limitID, id string) bool {
	if !validID(item.ID) || (id != "" && item.ID != id) || item.LimitID != limitID ||
		item.SubjectID == nil || item.ScopeID == nil || item.Value == nil || item.UpdatedAt.IsZero() {
		return false
	}
	return validateBindingInput(item.model().settings()) == nil
}

func readEntitlement(ctx context.Context, client *hub.Client, limitID, id string) (entitlementItem, error) {
	var item entitlementItem
	if !validID(limitID) || !validID(id) {
		return item, errors.New("limit and entitlement IDs must be canonical UUIDs")
	}
	err := send(ctx, client, hub.Request{Method: http.MethodGet, Segments: []string{"admin", "entitlements", id}}, http.StatusOK, &item)
	if err != nil {
		return item, itemError(err)
	}
	if !item.valid(limitID, id) {
		return item, errors.New("Hub did not return a complete entitlement with the requested limit and entitlement IDs")
	}
	return item, nil
}

// NewEntitlementResource manages one binding for an existing limit.
func NewEntitlementResource() resource.Resource { return &entitlementResource{} }

type entitlementResource struct{ client *hub.Client }

var (
	_ resource.ResourceWithConfigure   = (*entitlementResource)(nil)
	_ resource.ResourceWithImportState = (*entitlementResource)(nil)
)

func (*entitlementResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_entitlement"
}

func (*entitlementResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages one binding for a limit definition. Use a single writer. Import with limit UUID/entitlement UUID.",
		Attributes: map[string]schema.Attribute{
			"id":           schema.StringAttribute{Computed: true},
			"limit_id":     schema.StringAttribute{Required: true, PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"subject_type": schema.StringAttribute{Required: true, Description: "user, group, or system_default."},
			"subject_id":   schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("")},
			"scope_type":   schema.StringAttribute{Required: true, Description: "system, project, or broker."},
			"scope_id":     schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("")},
			"value":        schema.Int64Attribute{Required: true, Description: "Nonnegative entitlement. Zero means unlimited."},
			"token_action": schema.StringAttribute{Optional: true, Description: "Budget breach action for llm_tokens and llm_cost only. If omitted, the Hub uses pause_new."},
			"updated_at":   schema.StringAttribute{Computed: true},
		},
	}
}

func (r *entitlementResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *entitlementResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	limitID, id, ok := strings.Cut(req.ID, "/")
	if !ok || !validID(limitID) || !validID(id) {
		resp.Diagnostics.AddError("Invalid entitlement import ID", "Use limit UUID/entitlement UUID.")
		return
	}
	item, err := readEntitlement(ctx, r.client, limitID, id)
	if err != nil {
		resp.Diagnostics.AddError("Cannot import entitlement", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, item.model())...)
}

func (r *entitlementResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan entitlementModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := plan.validate(); err != nil {
		resp.Diagnostics.AddError("Invalid entitlement settings", err.Error())
		return
	}
	limitID := plan.LimitID.ValueString()
	if _, err := readLimit(ctx, r.client, limitID); err != nil {
		resp.Diagnostics.AddError("Cannot verify the entitlement's limit", err.Error())
		return
	}
	state, err := r.write(ctx, plan, http.MethodPost, "")
	if err != nil {
		writeError(&resp.Diagnostics, "Cannot create entitlement", http.MethodPost, err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (r *entitlementResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state entitlementModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	item, err := readEntitlement(ctx, r.client, state.LimitID.ValueString(), state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Cannot read entitlement", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, item.model())...)
}

func (r *entitlementResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var state, plan entitlementModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := plan.validate(); err != nil {
		resp.Diagnostics.AddError("Invalid entitlement settings", err.Error())
		return
	}
	if state.LimitID != plan.LimitID {
		resp.Diagnostics.AddError("Cannot move entitlement", "A change to the limit requires replacing the entitlement.")
		return
	}
	if err := r.checkCurrent(ctx, state); err != nil {
		resp.Diagnostics.AddError("Cannot update entitlement", err.Error())
		return
	}
	next, err := r.write(ctx, plan, http.MethodPut, state.ID.ValueString())
	if err != nil {
		writeError(&resp.Diagnostics, "Cannot update entitlement", http.MethodPut, err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, next)...)
}

func (r *entitlementResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state entitlementModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.checkCurrent(ctx, state); err != nil {
		resp.Diagnostics.AddError("Cannot delete entitlement", err.Error())
		return
	}
	err := send(ctx, r.client, hub.Request{
		Method: http.MethodDelete, Segments: []string{"admin", "entitlements", state.ID.ValueString()},
	}, http.StatusNoContent, nil)
	if err != nil {
		writeError(&resp.Diagnostics, "Cannot delete entitlement", http.MethodDelete, itemError(err))
	}
}

func (r *entitlementResource) checkCurrent(ctx context.Context, state entitlementModel) error {
	item, err := readEntitlement(ctx, r.client, state.LimitID.ValueString(), state.ID.ValueString())
	if err != nil {
		return err
	}
	if item.model() != state {
		return errors.New("entitlement changed after it was read; refresh and plan again")
	}
	return nil
}

func (r *entitlementResource) write(ctx context.Context, plan entitlementModel, method, id string) (entitlementModel, error) {
	input := plan.settings()
	limitID := plan.LimitID.ValueString()
	segments, status := []string{"admin", "limits", limitID, "entitlements"}, http.StatusCreated
	if id != "" {
		segments, status = []string{"admin", "entitlements", id}, http.StatusOK
	}
	var result entitlementItem
	err := send(ctx, r.client, hub.Request{Method: method, Segments: segments, Body: input}, status, &result)
	if err != nil {
		return entitlementModel{}, err
	}
	if !result.valid(limitID, id) {
		if result.LimitID == limitID && validID(result.ID) && (id == "" || result.ID == id) {
			return entitlementModel{}, fmt.Errorf("Hub returned an incomplete definition for entitlement %s/%s after the write", limitID, result.ID)
		}
		return entitlementModel{}, errors.New("Hub did not return the expected entitlement after the write")
	}
	item, err := readEntitlement(ctx, r.client, limitID, result.ID)
	if err != nil {
		return entitlementModel{}, fmt.Errorf("readback of entitlement %s/%s failed: %w", limitID, result.ID, err)
	}
	state := item.model()
	plan.ID, plan.UpdatedAt = state.ID, state.UpdatedAt
	plan.SubjectID = types.StringValue(input.SubjectID)
	plan.ScopeID = types.StringValue(input.ScopeID)
	if state != plan {
		return entitlementModel{}, fmt.Errorf("the returned entitlement %s/%s does not match the requested values", limitID, result.ID)
	}
	return state, nil
}
