package rbac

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
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewRoleBindingResource constructs scion_role_binding.
func NewRoleBindingResource() resource.Resource { return &roleBindingResource{} }

type roleBindingResource struct{ clientConfig }

var (
	_ resource.ResourceWithConfigure      = (*roleBindingResource)(nil)
	_ resource.ResourceWithImportState    = (*roleBindingResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*roleBindingResource)(nil)
	_ resource.ResourceWithValidateConfig = (*roleBindingResource)(nil)
)

type bindingState struct {
	rbacOwner
	ID            types.String `tfsdk:"id"`
	RoleID        types.String `tfsdk:"role_definition_id"`
	PrincipalType types.String `tfsdk:"principal_type"`
	PrincipalID   types.String `tfsdk:"principal_id"`
	Scope         types.String `tfsdk:"scope_type"`
	ScopeID       types.String `tfsdk:"scope_id"`
	NotBefore     types.String `tfsdk:"not_before"`
	ExpiresAt     types.String `tfsdk:"expires_at"`
}

func (s bindingState) grant() bindingGrant {
	return bindingGrant{
		bindingKey{bindingTarget{
			s.PrincipalType.ValueString(), s.PrincipalID.ValueString(), s.Scope.ValueString(), s.ScopeID.ValueString(),
		}, s.RoleID.ValueString()},
		bindingWindow{s.NotBefore.ValueString(), s.ExpiresAt.ValueString()},
	}
}

func nullableString(s string) types.String {
	if s == "" {
		return types.StringNull()
	}
	return types.StringValue(s)
}

func bindingModel(row bindingRow, owner rbacOwner) bindingState {
	return bindingState{
		rbacOwner: owner, ID: types.StringValue(row.ID), RoleID: types.StringValue(row.RoleID),
		PrincipalType: types.StringValue(row.PrincipalType), PrincipalID: types.StringValue(row.PrincipalID),
		Scope: types.StringValue(row.Scope), ScopeID: nullableString(row.ScopeID),
		NotBefore: nullableString(row.NotBefore), ExpiresAt: nullableString(row.ExpiresAt),
	}
}

func (*roleBindingResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_role_binding"
}

func (*roleBindingResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	stable := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	resp.Schema = schema.Schema{
		Description: "Verwaltet eine explizite Systembindung oder eine Custom-Projektbindung eines Benutzers oder einer Gruppe. Scope und Principal bleiben unveränderlich. Ein Rollenwechsel ist atomar und erhält eine neue Binding-ID. Für jede Bindung gilt ein einziger Writer.",
		Attributes: map[string]schema.Attribute{
			"id":                    schema.StringAttribute{Computed: true, Description: "Aktuelle Binding-UUID. Import: system/bindingUUID oder project/projektUUID/bindingUUID."},
			"hub_fingerprint":       schema.StringAttribute{Computed: true, PlanModifiers: stable},
			"principal_fingerprint": schema.StringAttribute{Computed: true, PlanModifiers: stable},
			"role_definition_id":    schema.StringAttribute{Required: true, Description: "UUID einer Rollendefinition desselben Scopes."},
			"principal_type":        schema.StringAttribute{Required: true, Description: "user oder group."},
			"principal_id":          schema.StringAttribute{Required: true, Description: "Kanonische UUID des Principals."},
			"scope_type":            schema.StringAttribute{Required: true, Description: "system oder project."},
			"scope_id":              schema.StringAttribute{Optional: true, Description: "Projekt-UUID; für Systembindungen weglassen."},
			"not_before":            schema.StringAttribute{Optional: true, Computed: true, PlanModifiers: stable, Description: "Kanonische RFC3339-Zeit in UTC. Bei Rollenwechsel unverändert, wenn nicht angegeben."},
			"expires_at":            schema.StringAttribute{Optional: true, Computed: true, PlanModifiers: stable, Description: "Kanonische RFC3339-Zeit in UTC. Bei Rollenwechsel unverändert, wenn nicht angegeben."},
		},
	}
}

func (r *roleBindingResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.configure(req.ProviderData, &resp.Diagnostics)
}

func (*roleBindingResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config bindingState
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if !resp.Diagnostics.HasError() {
		if err := config.validate(true); err != nil {
			resp.Diagnostics.AddError("Ungültige Bindung", err.Error())
		}
	}
}

func (*roleBindingResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	var before, plan bindingState
	resp.Diagnostics.Append(req.State.Get(ctx, &before)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	for _, field := range [][2]types.String{
		{before.PrincipalType, plan.PrincipalType}, {before.PrincipalID, plan.PrincipalID},
		{before.Scope, plan.Scope}, {before.ScopeID, plan.ScopeID},
	} {
		if !field[1].IsUnknown() && !field[0].Equal(field[1]) {
			resp.Diagnostics.AddError("Scope und Principal einer Bindung sind unveränderlich", "Verwalten Sie eine Bindung mit anderem Ziel als eigene Ressource. Der Provider führt keinen automatischen DELETE/POST-Wechsel aus.")
			return
		}
	}
	if before.RoleID.Equal(plan.RoleID) &&
		((!plan.NotBefore.IsUnknown() && !before.NotBefore.Equal(plan.NotBefore)) ||
			(!plan.ExpiresAt.IsUnknown() && !before.ExpiresAt.Equal(plan.ExpiresAt))) {
		resp.Diagnostics.AddError("Gültigkeitsänderung benötigt einen Rollenwechsel", "Der Hub akzeptiert keine reine Änderung von not_before oder expires_at an einer bestehenden Bindung.")
	}
}

func (s bindingState) validate(allowUnknown bool) error {
	for _, field := range []struct {
		name  string
		value types.String
	}{{"role_definition_id", s.RoleID}, {"principal_id", s.PrincipalID}} {
		if !(allowUnknown && field.value.IsUnknown()) && !validUUID(field.value.ValueString()) {
			return fmt.Errorf("%s muss eine kanonische UUID sein", field.name)
		}
	}
	if !(allowUnknown && s.PrincipalType.IsUnknown()) && s.PrincipalType.ValueString() != "user" && s.PrincipalType.ValueString() != "group" {
		return errors.New("principal_type muss user oder group sein")
	}
	if !(allowUnknown && (s.Scope.IsUnknown() || s.ScopeID.IsUnknown())) &&
		(!s.grant().validScope() || (s.Scope.ValueString() == systemScope && !s.ScopeID.IsNull())) {
		return errors.New("für scope_type=project ist eine Projekt-UUID erforderlich; für system muss scope_id entfallen")
	}
	for _, value := range []types.String{s.NotBefore, s.ExpiresAt} {
		if value.IsNull() || value.IsUnknown() {
			continue
		}
		stamp := value.ValueString()
		instant, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil || instant.UTC().Format(time.RFC3339Nano) != stamp {
			return errors.New("Gültigkeitsgrenzen müssen kanonische RFC3339-Zeitstempel in UTC sein")
		}
	}
	return nil
}

func (w bindingWindow) validate(newExpiration bool) error {
	notBefore, _ := time.Parse(time.RFC3339Nano, w.NotBefore)
	expires, _ := time.Parse(time.RFC3339Nano, w.ExpiresAt)
	if w.NotBefore != "" && w.ExpiresAt != "" && !expires.After(notBefore) {
		return errors.New("expires_at muss nach not_before liegen")
	}
	if newExpiration && !expires.After(time.Now()) {
		return errors.New("eine neue expires_at-Grenze muss in der Zukunft liegen")
	}
	return nil
}

func (w bindingWindow) validateWrite() error {
	for _, stamp := range []string{w.NotBefore, w.ExpiresAt} {
		if stamp == "" {
			continue
		}
		instant, _ := time.Parse(time.RFC3339Nano, stamp)
		if instant.Nanosecond()%1000 != 0 {
			return errors.New("Gültigkeitsgrenzen dürfen höchstens Mikrosekunden-Präzision haben")
		}
	}
	return nil
}

func parseBindingImport(value string) (bindingTarget, string, error) {
	parts := strings.Split(value, "/")
	if len(parts) == 2 && parts[0] == systemScope && validUUID(parts[1]) {
		return bindingTarget{Scope: systemScope}, parts[1], nil
	}
	if len(parts) == 3 && parts[0] == projectScope && validUUID(parts[1]) && validUUID(parts[2]) {
		return bindingTarget{Scope: projectScope, ScopeID: parts[1]}, parts[2], nil
	}
	return bindingTarget{}, "", errors.New("verwenden Sie system/bindingUUID oder project/projektUUID/bindingUUID")
}

func (r *roleBindingResource) verifyRow(ctx context.Context, row bindingRow) error {
	if row.unowned() || row.PrincipalType == "agent" {
		return errors.New("die Bindung gehört einem anderen Verwaltungsweg")
	}
	if err := row.bindingKey.verifyRole(ctx, r.client); err != nil {
		return err
	}
	return row.bindingTarget.verifyPrincipal(ctx, r.client)
}

func (r *roleBindingResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	target, id, err := parseBindingImport(req.ID)
	var owner rbacOwner
	if err == nil {
		owner, err = r.verifyOwner(ctx, nil, false)
	}
	if err == nil {
		err = target.verifyProject(ctx, r.client)
	}
	var row bindingRow
	if err == nil {
		items, listErr := listBindings(ctx, r.client, bindingPageSize, "")
		row, err = items[id], listErr
	}
	if err == nil && (row.ID == "" || row.Scope != target.Scope || row.ScopeID != target.ScopeID) {
		err = errors.New("die autorisierte Liste bestätigt diese Binding-ID im importierten Scope nicht")
	}
	if err == nil {
		err = r.verifyRow(ctx, row)
	}
	if err != nil {
		resp.Diagnostics.AddError("Bindungsimport nicht möglich", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, bindingModel(row, owner))...)
}

func (r *roleBindingResource) current(ctx context.Context, state bindingState, method string) (bindingRow, bindingCatalog, error) {
	if err := state.validate(false); err != nil {
		return bindingRow{}, nil, err
	}
	if !validUUID(state.ID.ValueString()) {
		return bindingRow{}, nil, errors.New("State enthält keine kanonische Binding-ID")
	}
	grant := state.grant()
	if _, err := r.verifyOwner(ctx, &state.rbacOwner, method == http.MethodPost && grant.Scope == systemScope); err != nil {
		return bindingRow{}, nil, err
	}
	if err := grant.verifyProject(ctx, r.client); err != nil {
		return bindingRow{}, nil, err
	}
	id := state.ID.ValueString()
	items, err := listBindings(ctx, r.client, bindingPageSize, id)
	if err != nil {
		return bindingRow{}, nil, err
	}
	row, found := items[id]
	if !found {
		return bindingRow{}, items, nil
	}
	if row.bindingKey != grant.bindingKey || (method != http.MethodGet && row.bindingWindow != grant.bindingWindow) {
		return bindingRow{}, nil, errors.New("Bindungs-ID, Scope, Principal, Rolle oder Gültigkeit weichen vom State ab")
	}
	return row, items, r.verifyRow(ctx, row)
}

func (r *roleBindingResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state bindingState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	row, _, err := r.current(ctx, state, http.MethodGet)
	switch {
	case err != nil:
		resp.Diagnostics.AddError("Bindungs-Read fehlgeschlagen; State bleibt erhalten", err.Error())
	case row.ID == "":
		resp.State.RemoveResource(ctx)
	default:
		resp.Diagnostics.Append(resp.State.Set(ctx, bindingModel(row, state.rbacOwner))...)
	}
}

func (r *roleBindingResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan bindingState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	desired := plan.grant()
	if err := plan.validate(false); err != nil {
		resp.Diagnostics.AddError("Bindung kann nicht angelegt werden", err.Error())
		return
	}
	if err := desired.bindingWindow.validate(desired.ExpiresAt != ""); err != nil {
		resp.Diagnostics.AddError("Bindung kann nicht angelegt werden", err.Error())
		return
	}
	if err := desired.bindingWindow.validateWrite(); err != nil {
		resp.Diagnostics.AddError("Bindung kann nicht angelegt werden", err.Error())
		return
	}
	var expectedOwner *rbacOwner
	if (!plan.Hub.IsNull() && !plan.Hub.IsUnknown()) || (!plan.Principal.IsNull() && !plan.Principal.IsUnknown()) {
		expectedOwner = &plan.rbacOwner
	}
	owner, err := r.verifyOwner(ctx, expectedOwner, desired.Scope == systemScope)
	if err == nil {
		err = desired.verifyProject(ctx, r.client)
	}
	if err == nil {
		err = r.verifyRow(ctx, bindingRow{bindingGrant: desired})
	}
	var before bindingCatalog
	if err == nil {
		before, err = listBindings(ctx, r.client, bindingPageSize, "")
	}
	if err == nil {
		if existing, found := before.find(desired.bindingKey); found {
			err = fmt.Errorf("diese Bindung existiert bereits; prüfen Sie Eigentum und möglichen Import %s", existing.importID())
		}
	}
	if err != nil {
		resp.Diagnostics.AddError("Bindung kann nicht angelegt werden", err.Error())
		return
	}
	row, err := r.write(ctx, desired, "", before, []string{"admin", "role-bindings"}, desired, http.StatusCreated)
	if err != nil {
		resp.Diagnostics.AddError("Bindungsanlage nicht bestätigt", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, bindingModel(row, owner))...)
}

func (b bindingRow) importID() string {
	if b.Scope == projectScope {
		return projectScope + "/" + b.ScopeID + "/" + b.ID
	}
	return systemScope + "/" + b.ID
}

func (r *roleBindingResource) write(ctx context.Context, desired bindingGrant, oldID string, before bindingCatalog, segments []string, body any, status int) (bindingRow, error) {
	var response remoteBinding
	if err := request(ctx, r.client, hub.Request{Method: http.MethodPost, Segments: segments, Body: body}, &response, status); err != nil {
		return bindingRow{}, fmt.Errorf("%w. Prüfen Sie die autorisierte Bindungsliste vor einem erneuten Apply", err)
	}
	row, err := response.row()
	if _, existed := before[row.ID]; err != nil || existed || row.unowned() || row.bindingGrant != desired {
		return bindingRow{}, errors.New("der POST bestätigt keine neue Binding-ID mit dem geplanten Scope, Principal, Rolle und Gültigkeit; prüfen Sie die autorisierte Bindungsliste")
	}
	items, err := listBindings(ctx, r.client, bindingPageSize, oldID)
	readback, found := items[row.ID]
	_, oldStillExists := items[oldID]
	if err == nil && (!found || oldStillExists || readback.unowned() || readback.bindingGrant != desired) {
		err = errors.New("die autorisierte Liste bestätigt die neue Bindung und den erwarteten Austausch nicht")
	}
	if err != nil {
		return bindingRow{}, fmt.Errorf("%w. Prüfen Sie möglichen Import %s vor einem erneuten Apply", err, row.importID())
	}
	return readback, nil
}

func (r *roleBindingResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var state, plan bindingState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	current, before, err := r.current(ctx, state, http.MethodPost)
	if err == nil && current.ID == "" {
		err = errors.New("die alte Bindung fehlt; prüfen Sie die autorisierte Bindungsliste vor einem erneuten Apply")
	}
	if err == nil {
		current, err = r.replace(ctx, current, plan, before)
	}
	if err != nil {
		resp.Diagnostics.AddError("Bindungswechsel nicht bestätigt; State bleibt erhalten", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, bindingModel(current, state.rbacOwner))...)
}

func (r *roleBindingResource) replace(ctx context.Context, current bindingRow, plan bindingState, before bindingCatalog) (bindingRow, error) {
	if err := plan.validate(false); err != nil {
		return bindingRow{}, err
	}
	desired := plan.grant()
	if current.bindingTarget != desired.bindingTarget {
		return bindingRow{}, errors.New("Scope und Principal einer bestehenden Bindung können nicht in-place geändert werden")
	}
	if plan.NotBefore.IsUnknown() {
		desired.NotBefore = current.NotBefore
	}
	if plan.ExpiresAt.IsUnknown() {
		desired.ExpiresAt = current.ExpiresAt
	}
	if current.bindingGrant == desired {
		return current, nil
	}
	if current.RoleID == desired.RoleID {
		return bindingRow{}, errors.New("der Hub unterstützt keine Gültigkeitsänderung ohne Rollenwechsel")
	}
	if (desired.NotBefore == "" && current.NotBefore != "") || (desired.ExpiresAt == "" && current.ExpiresAt != "") {
		return bindingRow{}, errors.New("der Hub unterstützt kein Löschen einer bestehenden Gültigkeitsgrenze durch replace")
	}
	if err := desired.bindingWindow.validate(desired.ExpiresAt != current.ExpiresAt); err != nil {
		return bindingRow{}, err
	}
	if err := desired.verifyRole(ctx, r.client); err != nil {
		return bindingRow{}, err
	}
	if existing, found := before.find(desired.bindingKey); found {
		return bindingRow{}, fmt.Errorf("die Zielbindung existiert bereits (%s); kein Rollentausch", existing.importID())
	}
	body := struct {
		bindingTarget
		bindingWindow
		ExistingID string `json:"existingBindingId"`
		NewRoleID  string `json:"newRoleDefinitionId"`
	}{bindingTarget: desired.bindingTarget, ExistingID: current.ID, NewRoleID: desired.RoleID}
	if current.NotBefore != desired.NotBefore {
		body.NotBefore = desired.NotBefore
	}
	if current.ExpiresAt != desired.ExpiresAt {
		body.ExpiresAt = desired.ExpiresAt
	}
	if err := body.bindingWindow.validateWrite(); err != nil {
		return bindingRow{}, err
	}
	return r.write(ctx, desired, current.ID, before, []string{"admin", "role-bindings", "replace"}, body, http.StatusOK)
}

func (r *roleBindingResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state bindingState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	row, _, err := r.current(ctx, state, http.MethodDelete)
	if err == nil && row.ID != "" {
		err = request(ctx, r.client, hub.Request{
			Method: http.MethodDelete, Segments: []string{"admin", "role-bindings", row.ID},
		}, nil, http.StatusNoContent)
		if err == nil {
			var items bindingCatalog
			items, err = listBindings(ctx, r.client, bindingPageSize, row.ID)
			if _, found := items[row.ID]; err == nil && found {
				err = errors.New("die autorisierte Liste enthält die Bindung nach dem DELETE weiterhin")
			}
		}
	}
	if err != nil {
		resp.Diagnostics.AddError("Bindungslöschung nicht bestätigt; State bleibt erhalten", err.Error())
	}
}
