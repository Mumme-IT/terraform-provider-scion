package membership

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewProjectVisitorResource manages one explicit federated visitor grant.
func NewProjectVisitorResource() resource.Resource { return &visitorResource{} }

type visitorResource struct{ client *hub.Client }

var (
	_ resource.ResourceWithConfigure      = (*visitorResource)(nil)
	_ resource.ResourceWithImportState    = (*visitorResource)(nil)
	_ resource.ResourceWithValidateConfig = (*visitorResource)(nil)
)

type visitorState struct {
	ID             types.String `tfsdk:"id"`
	ProjectID      types.String `tfsdk:"project_id"`
	VisitorID      types.String `tfsdk:"visitor_id"`
	BindingID      types.String `tfsdk:"binding_id"`
	Issuer         types.String `tfsdk:"issuer"`
	Email          types.String `tfsdk:"email"`
	Subject        types.String `tfsdk:"subject"`
	NotBefore      types.String `tfsdk:"not_before"`
	ExpiresAt      types.String `tfsdk:"expires_at"`
	Principal      types.String `tfsdk:"principal"`
	Status         types.String `tfsdk:"status"`
	IssuerAccepted types.Bool   `tfsdk:"issuer_accepted"`
}

func (r *visitorResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_visitor"
}

func (r *visitorResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	timeCheck := stringCheck{"Use a canonical UTC RFC 3339 timestamp ending in Z.", func(s string) bool {
		_, err := parseTime(types.StringValue(s))
		return err == nil
	}}
	resp.Schema = schema.Schema{
		Description: "Manages one direct visitor grant by issuer and email or workload subject. Requires federation.project_visitors, project.manage_visitors, and a pre-existing compatible session or dev credential. Scoped user access tokens cannot use these routes. Rule grants are read-only. The visitor item API has no binding-ID precondition; use a single writer.",
		Attributes: map[string]schema.Attribute{
			"id":         schema.StringAttribute{Computed: true, Description: "Import identifier: project UUID/federated account UUID."},
			"project_id": requiredUUID("Canonical project UUID."),
			"visitor_id": schema.StringAttribute{Computed: true, Description: "Federated account UUID, used by the visitor item route."},
			"binding_id": schema.StringAttribute{Computed: true, Description: "UUID of the grant on this project."},
			"issuer": schema.StringAttribute{
				Required: true, PlanModifiers: replace,
				Validators: []validator.String{stringCheck{"Use the trusted issuer without surrounding whitespace or trailing slashes.", validIssuer}},
			},
			"email": schema.StringAttribute{
				Optional: true, PlanModifiers: replace,
				Validators:  []validator.String{stringCheck{"Use a canonical lowercase visitor email address.", validEmail}},
				Description: "Email for a person grant. Can create a pending federated account. Set exactly one of email or subject.",
			},
			"subject": schema.StringAttribute{
				Optional: true, PlanModifiers: replace,
				Validators:  []validator.String{stringCheck{"Use the registered workload subject without surrounding whitespace.", validSubject}},
				Description: "Subject of an existing registered workload. Set exactly one of email or subject.",
			},
			"not_before":      schema.StringAttribute{Optional: true, Validators: []validator.String{timeCheck}, Description: "Start of the grant window. Omission clears this bound."},
			"expires_at":      schema.StringAttribute{Optional: true, Validators: []validator.String{timeCheck}, Description: "End of the grant window. Omission clears this bound."},
			"principal":       schema.StringAttribute{Computed: true, Description: "Person or workload."},
			"status":          schema.StringAttribute{Computed: true, Description: "Federated account status reported by the Hub."},
			"issuer_accepted": schema.BoolAttribute{Computed: true, Description: "Whether the Hub currently accepts the issuer. A refusal does not remove the grant."},
		},
	}
}

func (r *visitorResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configuredClient(req.ProviderData, &resp.Diagnostics)
}

func (r *visitorResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config visitorState
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !config.Email.IsUnknown() && !config.Subject.IsUnknown() && config.Email.IsNull() == config.Subject.IsNull() {
		resp.Diagnostics.AddError("Invalid visitor address", "Set exactly one of email or subject.")
	}
	if !config.NotBefore.IsUnknown() && !config.ExpiresAt.IsUnknown() {
		if _, err := config.window(); err != nil {
			resp.Diagnostics.AddError("Invalid visitor window", err.Error())
		}
	}
}

func stateForVisitor(projectID string, v visitor) visitorState {
	return visitorState{
		ID: types.StringValue(projectID + "/" + v.ID), ProjectID: types.StringValue(projectID),
		VisitorID: types.StringValue(v.ID), BindingID: types.StringValue(v.BindingID), Issuer: types.StringValue(v.Issuer),
		Email: stringValue(v.Email), Subject: stringValue(v.Subject), NotBefore: timeValue(v.NotBefore), ExpiresAt: timeValue(v.ExpiresAt),
		Principal: types.StringValue(v.Principal), Status: types.StringValue(v.Status), IssuerAccepted: types.BoolPointerValue(v.IssuerAccepted),
	}
}

type visitorWindow struct {
	NotBefore *time.Time `json:"notBefore"`
	ExpiresAt *time.Time `json:"expiresAt"`
}

func (s visitorState) window() (visitorWindow, error) {
	start, err := parseTime(s.NotBefore)
	if err != nil {
		return visitorWindow{}, fmt.Errorf("not_before: %w", err)
	}
	end, err := parseTime(s.ExpiresAt)
	if err != nil {
		return visitorWindow{}, fmt.Errorf("expires_at: %w", err)
	}
	if !orderedWindow(start, end) {
		return visitorWindow{}, errors.New("expires_at must be after not_before")
	}
	return visitorWindow{NotBefore: start, ExpiresAt: end}, nil
}

func (s visitorState) validateDesired() (visitorWindow, error) {
	if !canonicalUUID.MatchString(s.ProjectID.ValueString()) || !validIssuer(s.Issuer.ValueString()) ||
		s.Email.IsUnknown() || s.Subject.IsUnknown() ||
		s.Email.IsNull() == s.Subject.IsNull() ||
		(!s.Email.IsNull() && !validEmail(s.Email.ValueString())) ||
		(!s.Subject.IsNull() && !validSubject(s.Subject.ValueString())) {
		return visitorWindow{}, errors.New("provide a canonical project UUID, an issuer, and exactly one valid email or workload subject")
	}
	window, err := s.window()
	if err == nil && window.ExpiresAt != nil && !window.ExpiresAt.After(time.Now()) {
		err = errors.New("expires_at must be in the future when writing a visitor window")
	}
	return window, err
}

func (s visitorState) addresses(v visitor) bool {
	return s.Issuer.ValueString() == v.Issuer && s.Email.ValueString() == v.Email && s.Subject.ValueString() == v.Subject
}

func visitorByAddress(rows []visitor, state visitorState) *visitor {
	for _, row := range rows {
		if state.addresses(row) {
			return &row
		}
	}
	return nil
}

func (r *visitorResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	resp.State.RemoveResource(ctx)
	var plan visitorState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	window, err := plan.validateDesired()
	if err != nil {
		resp.Diagnostics.AddError("Invalid project visitor", err.Error())
		return
	}
	scope := readScope(ctx, r.client, nil, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	projectID := plan.ProjectID.ValueString()
	rows, err := listVisitors(ctx, r.client, projectID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot inspect project visitors", fmt.Sprintf("Project %s: %s", projectID, err))
		return
	}
	if existing := visitorByAddress(rows, plan); existing != nil {
		if existing.managed() {
			resp.Diagnostics.AddError("Project visitor grant already exists", fmt.Sprintf("Import %s/%s to manage the existing grant.", projectID, existing.ID))
		} else {
			resp.Diagnostics.AddError("Project visitor grant is rule-managed", "This address has a rule grant. It cannot be adopted or revoked by this resource.")
		}
		return
	}
	body := struct {
		Issuer  string `json:"issuer"`
		Email   string `json:"email,omitempty"`
		Subject string `json:"subject,omitempty"`
		visitorWindow
	}{plan.Issuer.ValueString(), plan.Email.ValueString(), plan.Subject.ValueString(), window}
	r.write(ctx, plan, window, nil, hub.Request{Method: http.MethodPost, Segments: projectPath(projectID, "visitors"), Body: body},
		http.StatusCreated, scope, resp.State.Set, resp.Private, &resp.Diagnostics)
}

func (r *visitorResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state visitorState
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
		resp.Diagnostics.AddError("Cannot refresh project visitor", fmt.Sprintf("Grant %s: %s", state.ID.ValueString(), err))
	case row == nil:
		resp.State.RemoveResource(ctx)
	default:
		resp.Diagnostics.Append(resp.State.Set(ctx, stateForVisitor(state.ProjectID.ValueString(), *row))...)
	}
}

func (r *visitorResource) current(ctx context.Context, state visitorState) (*visitor, error) {
	projectID, id, ok := parseImportID(state.ID.ValueString())
	if !ok || projectID != state.ProjectID.ValueString() || id != state.VisitorID.ValueString() ||
		!canonicalUUID.MatchString(state.BindingID.ValueString()) {
		return nil, errors.New("stored ID does not match the project and visitor UUIDs")
	}
	rows, err := listVisitors(ctx, r.client, projectID)
	if err != nil {
		return nil, err
	}
	row := visitorByID(rows, id)
	if row == nil {
		if visitorByAddress(rows, state) != nil {
			return nil, errors.New("another federated account holds this visitor address; verify ownership before changing state")
		}
		return nil, nil
	}
	if !row.managed() || row.BindingID != state.BindingID.ValueString() || !state.addresses(*row) {
		return nil, errors.New("the grant was replaced, is rule-managed, or does not match the stored account address")
	}
	return row, nil
}

func sameVisitorWindow(row visitor, state visitorState) bool {
	return timeValue(row.NotBefore).Equal(state.NotBefore) && timeValue(row.ExpiresAt).Equal(state.ExpiresAt)
}

func (r *visitorResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var state, plan visitorState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	window, err := plan.validateDesired()
	if err != nil {
		resp.Diagnostics.AddError("Invalid project visitor", err.Error())
		return
	}
	if plan.ProjectID != state.ProjectID || plan.Issuer != state.Issuer || plan.Email != state.Email || plan.Subject != state.Subject {
		resp.Diagnostics.AddError("Project visitor address changed", "The project and visitor address require replacement.")
		return
	}
	scope := readScope(ctx, r.client, req.Private, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	row, err := r.current(ctx, state)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify project visitor before update", fmt.Sprintf("Grant %s: %s", state.ID.ValueString(), err))
		return
	}
	if row == nil || !sameVisitorWindow(*row, state) {
		resp.Diagnostics.AddError("Project visitor grant changed before update", "Refresh and review the plan before changing this grant.")
		return
	}
	if sameVisitorWindow(*row, plan) {
		resp.Diagnostics.Append(resp.State.Set(ctx, stateForVisitor(state.ProjectID.ValueString(), *row))...)
		return
	}
	r.write(ctx, plan, window, row, hub.Request{Method: http.MethodPatch,
		Segments: projectPath(plan.ProjectID.ValueString(), "visitors", row.ID), Body: window},
		http.StatusOK, scope, resp.State.Set, resp.Private, &resp.Diagnostics)
}

func (r *visitorResource) write(ctx context.Context, plan visitorState, window visitorWindow, before *visitor, req hub.Request, want int,
	scope string, set func(context.Context, any) diag.Diagnostics, private privateWriter, diags *diag.Diagnostics,
) {
	projectID := plan.ProjectID.ValueString()
	var result struct {
		resultFlags
		visitor
	}
	meta, err := request(ctx, r.client, req, want, &result)
	if err != nil && !possiblyApplied(meta) {
		diags.AddError("Project visitor write was refused", fmt.Sprintf("Project %s: %s", projectID, writeFailure(meta, err, "")))
		return
	}
	if err == nil && (result.incomplete() || !result.valid() || !result.managed() || !plan.addresses(result.visitor) ||
		!equalWindow(window.NotBefore, window.ExpiresAt, result.NotBefore, result.ExpiresAt) ||
		(before != nil && (before.ID != result.ID || before.BindingID != result.BindingID))) {
		err = responseError(meta, "the Hub did not confirm the requested direct visitor grant and window")
	}
	rows, readErr := listVisitors(ctx, r.client, projectID)
	current := visitorByAddress(rows, plan)
	if err == nil && readErr == nil && current != nil && current.managed() && current.ID == result.ID &&
		current.BindingID == result.BindingID && sameVisitorWindow(*current, plan) {
		diags.Append(set(ctx, stateForVisitor(projectID, *current))...)
		saveScope(ctx, private, scope, diags)
		return
	}
	var candidate string
	if current != nil && current.managed() {
		candidate = projectID + "/" + current.ID
	} else if err == nil {
		candidate = projectID + "/" + result.ID
	}
	if err == nil {
		err = responseError(meta, "read-back did not confirm the acknowledged visitor grant")
	}
	detail := writeFailure(meta, err, candidate)
	if readErr != nil {
		detail += " Read-back failed: " + readErr.Error()
	}
	diags.AddError("Cannot confirm project visitor write", fmt.Sprintf("Project %s: %s", projectID, detail))
}

func (r *visitorResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state visitorState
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
		resp.Diagnostics.AddError("Cannot verify project visitor before revocation", fmt.Sprintf("Grant %s: %s", state.ID.ValueString(), err))
	case row == nil:
		return
	case !sameVisitorWindow(*row, state):
		resp.Diagnostics.AddError("Project visitor grant changed before revocation", "Refresh and review the plan before revoking this grant.")
	default:
		if err := deleteBinding(ctx, r.client, projectPath(state.ProjectID.ValueString(), "visitors", row.ID), func() (bool, error) {
			after, err := r.current(ctx, state)
			return after == nil, err
		}); err != nil {
			resp.Diagnostics.AddError("Cannot revoke project visitor", fmt.Sprintf("Grant %s: %s", state.ID.ValueString(), err))
		}
	}
}

func (r *visitorResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	projectID, id, ok := parseImportID(req.ID)
	if !ok {
		resp.Diagnostics.AddError("Invalid project visitor import ID", "Use projectUUID/visitorUUID with canonical lowercase UUIDs. The second UUID identifies the federated account.")
		return
	}
	scope := readScope(ctx, r.client, nil, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	rows, err := listVisitors(ctx, r.client, projectID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot import project visitor", fmt.Sprintf("Grant %s: %s", req.ID, err))
		return
	}
	row := visitorByID(rows, id)
	switch {
	case row == nil:
		resp.Diagnostics.AddError("Project visitor not found", "No grant has that visitor UUID in the specified project.")
	case !row.managed():
		resp.Diagnostics.AddError("Project visitor grant is protected or unmanaged", "Import supports explicit email and workload grants with a verified address only.")
	default:
		resp.Diagnostics.Append(resp.State.Set(ctx, stateForVisitor(projectID, *row))...)
		saveScope(ctx, resp.Private, scope, &resp.Diagnostics)
	}
}
