package identity

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type userResource struct{ lifecycle }

type userState struct {
	ID                  types.String `tfsdk:"id"`
	ActorID             types.String `tfsdk:"managing_user_id"`
	EndpointFingerprint types.String `tfsdk:"endpoint_fingerprint"`
	Email               types.String `tfsdk:"email"`
	DisplayName         types.String `tfsdk:"display_name"`
	Role                types.String `tfsdk:"role"`
	Status              types.String `tfsdk:"status"`
}

// NewUserResource returns the resource for explicitly managed Hub user records.
func NewUserResource() resource.Resource { return &userResource{} }

func (*userResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_user"
}

func (*userResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Pre-registers an invited Hub user. Activation and role changes are outside this resource. Import by user UUID.",
		Attributes: map[string]schema.Attribute{
			"id":                         resourceOutput("Hub user UUID."),
			"managing_user_id":           resourceOutput("Authenticated Hub user that created or imported this resource."),
			endpointFingerprintAttribute: endpointFingerprintOutput(),
			"email": schema.StringAttribute{Required: true, Description: "Canonical lowercase email address.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"display_name": schema.StringAttribute{Optional: true, Computed: true},
			"role":         schema.StringAttribute{Computed: true},
			"status":       schema.StringAttribute{Computed: true},
		},
	}
}

func (s *userState) populate(record userRecord) {
	s.ID = types.StringValue(record.ID)
	s.Email = types.StringValue(record.Email)
	s.DisplayName = types.StringValue(record.DisplayName)
	s.Role = types.StringValue(record.Role)
	if record.Role == "" {
		s.Role = types.StringNull()
	}
	s.Status = types.StringValue(record.Status)
}

func (r *userResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan userState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.create(ctx, &plan); err != nil {
		resp.Diagnostics.AddError("Cannot create Scion user", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *userResource) create(ctx context.Context, plan *userState) error {
	email := plan.Email.ValueString()
	address, err := mail.ParseAddress(email)
	if err != nil || address.Address != email || email != strings.ToLower(email) {
		return errors.New("email must be a canonical lowercase email address without surrounding whitespace")
	}
	name := plan.DisplayName.ValueString()
	if name != strings.TrimSpace(name) {
		return errors.New("display_name must not have surrounding whitespace")
	}
	me, err := r.createActor(ctx, plan.EndpointFingerprint)
	if err != nil {
		return err
	}
	body := struct {
		Email       string `json:"email"`
		DisplayName string `json:"displayName,omitempty"`
	}{Email: email, DisplayName: name}
	var response struct {
		User    userRecord `json:"user"`
		Created bool       `json:"created"`
	}
	err = r.request(ctx, hub.Request{Method: http.MethodPost, Segments: []string{"users"}, Body: body}, http.StatusCreated, &response)
	if err != nil {
		return err
	}
	record := response.User
	if !response.Created || record.validate() != nil || record.Email != email || record.Status != "invited" ||
		!plan.DisplayName.IsUnknown() && record.DisplayName != name {
		return errors.New("the Hub did not confirm a newly provisioned user with the requested attributes; check the Hub before retrying")
	}
	plan.populate(record)
	plan.ActorID = types.StringValue(me.ID)
	plan.EndpointFingerprint = r.endpointFingerprint()
	return nil
}

func (r *userResource) existing(ctx context.Context, state userState) (userRecord, error) {
	if err := r.verifyActor(ctx, state.ActorID, state.EndpointFingerprint); err != nil {
		return userRecord{}, err
	}
	user, err := r.getUser(ctx, state.ID.ValueString())
	if err == nil && user.Email != state.Email.ValueString() {
		err = errors.New("the Hub user email differs from the imported or created identity")
	}
	return user, err
}

func (r *userResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state userState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	record, err := r.existing(ctx, state)
	if err != nil {
		resp.Diagnostics.AddError("Cannot refresh Scion user", refreshError("user", err))
		return
	}
	state.populate(record)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *userResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var state, plan userState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	record, err := r.existing(ctx, state)
	if err != nil {
		resp.Diagnostics.AddError("Cannot update Scion user", err.Error())
		return
	}
	if plan.Email != state.Email {
		resp.Diagnostics.AddError("Cannot update Scion user", "An email change requires replacement.")
		return
	}
	if !plan.DisplayName.IsUnknown() && record.DisplayName != plan.DisplayName.ValueString() {
		body := struct {
			DisplayName string `json:"displayName"`
		}{DisplayName: plan.DisplayName.ValueString()}
		var updated userRecord
		err = r.request(ctx, hub.Request{Method: http.MethodPatch, Segments: []string{"users", record.ID}, Body: body}, http.StatusOK, &updated)
		if err != nil {
			resp.Diagnostics.AddError("Cannot update Scion user", err.Error())
			return
		}
		if updated.validate() != nil || updated.ID != record.ID || updated.Email != record.Email || updated.DisplayName != body.DisplayName {
			resp.Diagnostics.AddError("Cannot update Scion user", "The Hub did not confirm the requested update to the verified user ID.")
			return
		}
		record = updated
	}
	plan.populate(record)
	plan.ActorID = state.ActorID
	plan.EndpointFingerprint = state.EndpointFingerprint
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *userResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state userState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	record, err := r.existing(ctx, state)
	if err != nil {
		resp.Diagnostics.AddError("Cannot delete Scion user", refreshError("user", err))
		return
	}
	err = r.request(ctx, hub.Request{Method: http.MethodDelete, Segments: []string{"users", record.ID}}, http.StatusNoContent, nil)
	if err != nil {
		resp.Diagnostics.AddError("Cannot delete Scion user", err.Error())
	}
}

func (r *userResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if err := requireID(req.ID, "import ID"); err != nil {
		resp.Diagnostics.AddError("Invalid Scion user import ID", err.Error())
		return
	}
	me, err := r.hubUser(ctx, "")
	if err != nil {
		resp.Diagnostics.AddError("Cannot import Scion user", err.Error())
		return
	}
	record, err := r.getUser(ctx, req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot import Scion user", err.Error())
		return
	}
	state := userState{ActorID: types.StringValue(me.ID), EndpointFingerprint: r.endpointFingerprint()}
	state.populate(record)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}
