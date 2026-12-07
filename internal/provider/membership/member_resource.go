package membership

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewProjectMemberResource manages one built-in project membership.
func NewProjectMemberResource() resource.Resource { return &memberResource{} }

type memberResource struct{ client *hub.Client }

var (
	_ resource.ResourceWithConfigure   = (*memberResource)(nil)
	_ resource.ResourceWithImportState = (*memberResource)(nil)
)

type memberState struct {
	ID               types.String `tfsdk:"id"`
	ProjectID        types.String `tfsdk:"project_id"`
	BindingID        types.String `tfsdk:"binding_id"`
	PrincipalType    types.String `tfsdk:"principal_type"`
	PrincipalID      types.String `tfsdk:"principal_id"`
	Role             types.String `tfsdk:"role"`
	RoleDefinitionID types.String `tfsdk:"role_definition_id"`
	NotBefore        types.String `tfsdk:"not_before"`
	ExpiresAt        types.String `tfsdk:"expires_at"`
}

func (r *memberResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_member"
}

func (r *memberResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages one built-in project-admin, project-member, or project-viewer binding. Owner bindings are protected; use an explicit ownership transfer. Custom roles belong to the separate role binding interface. A role change atomically replaces the binding UUID without replacing the Terraform resource.",
		Attributes: map[string]schema.Attribute{
			"id":         schema.StringAttribute{Computed: true, Description: "Import identifier: project UUID/binding UUID."},
			"project_id": requiredUUID("Canonical project UUID."),
			"binding_id": schema.StringAttribute{Computed: true, Description: "Current Hub role binding UUID. Changes on an in-place role update."},
			"principal_type": schema.StringAttribute{
				Required: true, Validators: []validator.String{stringCheck{"Use user, agent, or group.", principalTypeValid}},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"principal_id": requiredUUID("Canonical principal UUID. Emails and slugs are not accepted."),
			"role": schema.StringAttribute{
				Required: true, Validators: []validator.String{stringCheck{"Use project-admin, project-member, or project-viewer.", managedRole}},
			},
			"role_definition_id": schema.StringAttribute{Computed: true},
			"not_before":         schema.StringAttribute{Computed: true, Description: "Observed existing start bound. Create makes an unbounded membership and role changes preserve existing bounds."},
			"expires_at":         schema.StringAttribute{Computed: true, Description: "Observed existing end bound. An expired binding remains a binding."},
		},
	}
}

func (r *memberResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configuredClient(req.ProviderData, &resp.Diagnostics)
}

func stateForMember(m member) memberState {
	return memberState{
		ID: types.StringValue(m.ScopeID + "/" + m.ID), ProjectID: types.StringValue(m.ScopeID),
		BindingID: types.StringValue(m.ID), PrincipalType: types.StringValue(m.PrincipalType),
		PrincipalID: types.StringValue(m.PrincipalID), Role: types.StringValue(m.RoleName),
		RoleDefinitionID: types.StringValue(m.RoleDefinitionID), NotBefore: timeValue(m.NotBefore), ExpiresAt: timeValue(m.ExpiresAt),
	}
}

func (s memberState) validateDesired() error {
	role, kind := s.Role.ValueString(), s.PrincipalType.ValueString()
	if !canonicalUUID.MatchString(s.ProjectID.ValueString()) || !canonicalUUID.MatchString(s.PrincipalID.ValueString()) ||
		!principalTypeValid(kind) || !managedRole(role) {
		return errors.New("provide a canonical project and principal UUID, a principal type, and a supported built-in role other than project-owner")
	}
	if kind == "agent" && role == adminRole {
		return errors.New("project-admin requires a user or group principal")
	}
	return nil
}

func (r *memberResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	resp.State.RemoveResource(ctx)
	var plan memberState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := plan.validateDesired(); err != nil {
		resp.Diagnostics.AddError("Invalid project membership", err.Error())
		return
	}
	scope := readScope(ctx, r.client, nil, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	projectID, kind, principalID := plan.ProjectID.ValueString(), plan.PrincipalType.ValueString(), plan.PrincipalID.ValueString()
	rows, err := listMembers(ctx, r.client, projectID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot inspect project membership", fmt.Sprintf("Project %s: %s", projectID, err))
		return
	}
	if existing := builtinFor(rows, kind, principalID); existing != nil {
		if existing.managed() {
			resp.Diagnostics.AddError("Project membership already exists", fmt.Sprintf("Import %s/%s to manage the existing binding.", projectID, existing.ID))
		} else {
			resp.Diagnostics.AddError("Project owner is protected", "This principal already holds project-owner. Ownership changes require explicit action.")
		}
		return
	}
	roleID, err := lookupRole(ctx, r.client, projectID, plan.Role.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Cannot resolve project member role", fmt.Sprintf("Project %s: %s", projectID, err))
		return
	}

	// POST /members also replaces existing built-in roles and may echo an
	// identical binding as a 201. Use the principal PUT with the exact role
	// set as a transactional precondition. Carry existing custom roles
	// unchanged; if an unlisted non-member role exists, the CAS fails.
	expected := make([]string, 0)
	for _, row := range rows {
		if row.samePrincipal(kind, principalID) {
			expected = append(expected, row.RoleDefinitionID)
		}
	}
	body := struct {
		Desired  []string `json:"roleDefinitionIds"`
		Expected []string `json:"expectedRoleDefinitionIds"`
	}{Desired: append(slices.Clone(expected), roleID), Expected: expected}
	// The Hub returns 201 only when the principal had no project bindings.
	want := http.StatusCreated
	if len(expected) != 0 {
		want = http.StatusOK
	}
	var result struct {
		resultFlags
		PrincipalType string   `json:"principalType"`
		PrincipalID   string   `json:"principalId"`
		Bindings      []member `json:"bindings"`
		Changed       bool     `json:"changed"`
	}
	meta, err := request(ctx, r.client, hub.Request{
		Method: http.MethodPut, Segments: projectPath(projectID, "members", "principals", kind, principalID), Body: body,
	}, want, &result)
	created := builtinFor(result.Bindings, kind, principalID)
	if err == nil && (result.incomplete() || !result.Changed || result.PrincipalType != kind ||
		result.PrincipalID != principalID || len(result.Bindings) != len(body.Desired) ||
		!validMemberWrite(created, plan, roleID) || created.NotBefore != nil || created.ExpiresAt != nil) {
		err = responseError(meta, "the Hub did not confirm a new binding for the requested principal and role")
	}
	if err == nil && !preservedCustomBindings(rows, result.Bindings, kind, principalID) {
		err = responseError(meta, "the Hub response did not confirm preservation of custom bindings")
	}
	r.finishWrite(ctx, projectID, kind, principalID, created, meta, err, scope, resp.State.Set, resp.Private, &resp.Diagnostics)
}

func preservedCustomBindings(before, after []member, kind, id string) bool {
	for _, row := range before {
		if row.RoleKind == "custom" && row.samePrincipal(kind, id) {
			current := memberByID(after, row.ID)
			if current == nil || !sameMember(row, *current) {
				return false
			}
		}
	}
	return true
}

func validMemberWrite(m *member, plan memberState, roleID string) bool {
	return m != nil && m.valid(plan.ProjectID.ValueString()) && m.managed() &&
		m.samePrincipal(plan.PrincipalType.ValueString(), plan.PrincipalID.ValueString()) &&
		m.RoleName == plan.Role.ValueString() && m.RoleDefinitionID == roleID
}

func sameMember(a, b member) bool {
	return a.ID == b.ID && a.ScopeID == b.ScopeID && a.ScopeType == b.ScopeType &&
		a.samePrincipal(b.PrincipalType, b.PrincipalID) && a.RoleDefinitionID == b.RoleDefinitionID &&
		a.RoleName == b.RoleName && a.RoleKind == b.RoleKind && a.Source == b.Source &&
		equalWindow(a.NotBefore, a.ExpiresAt, b.NotBefore, b.ExpiresAt)
}

func (r *memberResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state memberState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	readScope(ctx, r.client, req.Private, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	row, err := r.current(ctx, state)
	switch {
	case err != nil:
		resp.Diagnostics.AddError("Cannot refresh project member", fmt.Sprintf("Membership %s: %s", state.ID.ValueString(), err))
	case row == nil:
		resp.State.RemoveResource(ctx)
	default:
		resp.Diagnostics.Append(resp.State.Set(ctx, stateForMember(*row))...)
	}
}

func (r *memberResource) current(ctx context.Context, state memberState) (*member, error) {
	projectID, id, ok := parseImportID(state.ID.ValueString())
	if !ok || projectID != state.ProjectID.ValueString() || id != state.BindingID.ValueString() {
		return nil, errors.New("stored ID does not match the project and binding UUIDs")
	}
	rows, err := listMembers(ctx, r.client, projectID)
	if err != nil {
		return nil, err
	}
	kind, principalID := state.PrincipalType.ValueString(), state.PrincipalID.ValueString()
	row := memberByID(rows, id)
	if row == nil {
		if replacement := builtinFor(rows, kind, principalID); replacement != nil {
			if !replacement.managed() {
				return nil, errors.New("the principal now holds a protected owner binding; reconcile the old Terraform address explicitly")
			}
			return nil, fmt.Errorf("the principal has a different binding; verify ownership before importing %s/%s", projectID, replacement.ID)
		}
		return nil, nil
	}
	if !row.managed() || !row.samePrincipal(kind, principalID) {
		return nil, errors.New("the binding is protected or does not match the stored principal")
	}
	return row, nil
}

func matchesMemberState(current member, state memberState) bool {
	return current.RoleName == state.Role.ValueString() && current.RoleDefinitionID == state.RoleDefinitionID.ValueString() &&
		timeValue(current.NotBefore).Equal(state.NotBefore) && timeValue(current.ExpiresAt).Equal(state.ExpiresAt)
}

func (r *memberResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state memberState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := plan.validateDesired(); err != nil {
		resp.Diagnostics.AddError("Invalid project membership", err.Error())
		return
	}
	if plan.ProjectID != state.ProjectID || plan.PrincipalType != state.PrincipalType || plan.PrincipalID != state.PrincipalID {
		resp.Diagnostics.AddError("Project membership identity changed", "The project and principal require replacement.")
		return
	}
	scope := readScope(ctx, r.client, req.Private, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	row, err := r.current(ctx, state)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify project member before role change", fmt.Sprintf("Membership %s: %s", state.ID.ValueString(), err))
		return
	}
	if row == nil || !matchesMemberState(*row, state) {
		resp.Diagnostics.AddError("Project member changed before update", "Refresh and review the plan before changing this binding.")
		return
	}
	if row.RoleName == plan.Role.ValueString() {
		resp.Diagnostics.Append(resp.State.Set(ctx, stateForMember(*row))...)
		return
	}
	projectID := row.ScopeID
	roleID, err := lookupRole(ctx, r.client, projectID, plan.Role.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Cannot resolve project member role", fmt.Sprintf("Project %s: %s", projectID, err))
		return
	}
	body := struct {
		Role string `json:"roleDefinitionId"`
	}{roleID}
	var result struct {
		resultFlags
		member
	}
	meta, err := request(ctx, r.client, hub.Request{
		Method: http.MethodPatch, Segments: projectPath(projectID, "members", row.ID), Body: body,
	}, http.StatusOK, &result)
	if err == nil && (result.incomplete() || !validMemberWrite(&result.member, plan, roleID) ||
		result.ID == row.ID || !equalWindow(row.NotBefore, row.ExpiresAt, result.NotBefore, result.ExpiresAt)) {
		err = responseError(meta, "the Hub did not confirm the replacement binding and original time window")
	}
	r.finishWrite(ctx, projectID, row.PrincipalType, row.PrincipalID, &result.member, meta, err, scope, resp.State.Set, resp.Private, &resp.Diagnostics)
}

func (r *memberResource) finishWrite(ctx context.Context, projectID, kind, principalID string, ack *member, meta hub.Response,
	writeErr error, scope string, set func(context.Context, any) diag.Diagnostics, private privateWriter, diags *diag.Diagnostics,
) {
	if writeErr != nil && !possiblyApplied(meta) {
		diags.AddError("Project member write was refused", fmt.Sprintf("Project %s: %s", projectID, writeFailure(meta, writeErr, "")))
		return
	}
	rows, readErr := listMembers(ctx, r.client, projectID)
	current := builtinFor(rows, kind, principalID)
	if writeErr == nil && readErr == nil && current != nil && sameMember(*ack, *current) {
		diags.Append(set(ctx, stateForMember(*current))...)
		saveScope(ctx, private, scope, diags)
		return
	}
	var candidate string
	if current != nil && current.managed() {
		candidate = projectID + "/" + current.ID
	} else if writeErr == nil {
		candidate = projectID + "/" + ack.ID
	}
	if writeErr == nil {
		writeErr = responseError(meta, "read-back did not confirm the acknowledged binding")
	}
	detail := writeFailure(meta, writeErr, candidate)
	if readErr != nil {
		detail += " Read-back failed: " + readErr.Error()
	}
	diags.AddError("Cannot confirm project member write", fmt.Sprintf("Project %s: %s", projectID, detail))
}

func (r *memberResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state memberState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	readScope(ctx, r.client, req.Private, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	row, err := r.current(ctx, state)
	switch {
	case err != nil:
		resp.Diagnostics.AddError("Cannot verify project member before deletion", fmt.Sprintf("Membership %s: %s", state.ID.ValueString(), err))
	case row == nil:
		return
	case !matchesMemberState(*row, state):
		resp.Diagnostics.AddError("Project member changed before deletion", "Refresh and review the plan before deleting this binding.")
	default:
		if err := deleteBinding(ctx, r.client, projectPath(row.ScopeID, "members", row.ID), func() (bool, error) {
			after, err := r.current(ctx, state)
			return after == nil, err
		}); err != nil {
			resp.Diagnostics.AddError("Cannot delete project member", fmt.Sprintf("Membership %s: %s", state.ID.ValueString(), err))
		}
	}
}

func (r *memberResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	projectID, id, ok := parseImportID(req.ID)
	if !ok {
		resp.Diagnostics.AddError("Invalid project member import ID", "Use projectUUID/bindingUUID with canonical lowercase UUIDs.")
		return
	}
	scope := readScope(ctx, r.client, nil, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	rows, err := listMembers(ctx, r.client, projectID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot import project member", fmt.Sprintf("Membership %s: %s", req.ID, err))
		return
	}
	row := memberByID(rows, id)
	switch {
	case row == nil:
		resp.Diagnostics.AddError("Project member not found", "No binding has that UUID in the specified project.")
	case !row.managed():
		resp.Diagnostics.AddError("Project membership role is protected or unmanaged", "Import supports built-in project-admin, project-member, and project-viewer only.")
	default:
		resp.Diagnostics.Append(resp.State.Set(ctx, stateForMember(*row))...)
		saveScope(ctx, resp.Private, scope, &resp.Diagnostics)
	}
}
