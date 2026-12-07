package identity

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type memberResource struct{ lifecycle }

type memberState struct {
	ID                  types.String `tfsdk:"id"`
	ActorID             types.String `tfsdk:"managing_user_id"`
	EndpointFingerprint types.String `tfsdk:"endpoint_fingerprint"`
	GroupID             types.String `tfsdk:"group_id"`
	GroupSlug           types.String `tfsdk:"group_slug"`
	MemberType          types.String `tfsdk:"member_type"`
	MemberID            types.String `tfsdk:"member_id"`
	MemberProjectID     types.String `tfsdk:"member_project_id"`
	Role                types.String `tfsdk:"role"`
	AddedAt             types.String `tfsdk:"added_at"`
	AddedBy             types.String `tfsdk:"added_by"`
	ExpiresAt           types.String `tfsdk:"expires_at"`
}

// NewGroupMemberResource returns the resource for user and agent memberships of explicit Hub groups.
func NewGroupMemberResource() resource.Resource { return &memberResource{} }

func (*memberResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_group_member"
}

func (*memberResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	ids := []validator.String{uuidValidator{}}
	resp.Schema = schema.Schema{
		Description: "Manages a user or agent membership of an explicit Hub group. Use a single writer; the Hub does not provide conditional deletion. Import as groupUUID/user/userUUID or groupUUID/agent/projectUUID/agentUUID.",
		Attributes: map[string]schema.Attribute{
			"id":                         resourceOutput("Scoped membership import ID."),
			"managing_user_id":           resourceOutput("Authenticated Hub user that created or imported this resource."),
			endpointFingerprintAttribute: endpointFingerprintOutput(),
			"group_id":                   schema.StringAttribute{Required: true, Validators: ids, PlanModifiers: replace},
			"group_slug":                 resourceOutput("Slug in the verified parent group record."),
			"member_type":                schema.StringAttribute{Required: true, PlanModifiers: replace, Description: "user or agent."},
			"member_id":                  schema.StringAttribute{Required: true, Validators: ids, PlanModifiers: replace},
			"member_project_id": schema.StringAttribute{Optional: true, Validators: ids, PlanModifiers: replace,
				Description: "Required for an agent; omit for a user."},
			"role": schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("member"),
				Description: "member, admin, or owner. Changing role replaces the membership.", PlanModifiers: replace},
			"added_at":   resourceOutput("Membership creation time."),
			"added_by":   resourceOutput("Principal that added the membership."),
			"expires_at": schema.StringAttribute{Computed: true},
		},
	}
}

func (s memberState) validate() error {
	if err := requireID(s.GroupID.ValueString(), "group_id"); err != nil {
		return err
	}
	if err := requireID(s.MemberID.ValueString(), "member_id"); err != nil {
		return err
	}
	switch s.MemberType.ValueString() {
	case "user":
		if !s.MemberProjectID.IsNull() {
			return errors.New("omit member_project_id for a user membership")
		}
	case "agent":
		return requireID(s.MemberProjectID.ValueString(), "member_project_id")
	default:
		return errors.New("only user and agent memberships can be managed; nested group edges have no creation provenance")
	}
	return nil
}

func (s memberState) importID() string {
	segments := []string{s.GroupID.ValueString(), s.MemberType.ValueString()}
	if s.MemberType.ValueString() == "agent" {
		segments = append(segments, s.MemberProjectID.ValueString())
	}
	return strings.Join(append(segments, s.MemberID.ValueString()), "/")
}

func (s memberState) segments() []string {
	return []string{"groups", s.GroupID.ValueString(), "members", s.MemberType.ValueString(), s.MemberID.ValueString()}
}

func (s *memberState) populate(record memberRecord) {
	s.ID = types.StringValue(s.importID())
	s.Role = types.StringValue(record.Role)
	s.AddedAt = types.StringPointerValue(record.AddedAt)
	s.AddedBy = types.StringValue(record.AddedBy)
	s.ExpiresAt = types.StringPointerValue(record.ExpiresAt)
}

func (r *memberResource) verifyMemberScope(ctx context.Context, state memberState) (groupRecord, error) {
	if err := state.validate(); err != nil {
		return groupRecord{}, err
	}
	group, err := r.getGroup(ctx, state.GroupID.ValueString(), nil)
	if err != nil {
		return group, err
	}
	if err := group.measurableHubGroup(); err != nil {
		return group, err
	}
	if !state.GroupSlug.IsNull() && !state.GroupSlug.IsUnknown() && group.Slug != state.GroupSlug.ValueString() {
		return group, errors.New("the parent group does not match the stored group")
	}
	if state.MemberType.ValueString() == "agent" {
		err = r.getAgent(ctx, state.MemberID.ValueString(), state.MemberProjectID.ValueString())
	} else {
		_, err = r.getUser(ctx, state.MemberID.ValueString())
	}
	return group, err
}

func (r *memberResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan memberState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.create(ctx, &plan); err != nil {
		resp.Diagnostics.AddError("Cannot create Scion group membership", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *memberResource) create(ctx context.Context, plan *memberState) error {
	role := plan.Role.ValueString()
	if !memberRole(role) {
		return errors.New("role must be member, admin, or owner")
	}
	me, err := r.createActor(ctx, plan.EndpointFingerprint)
	if err != nil {
		return err
	}
	group, err := r.verifyMemberScope(ctx, *plan)
	if err != nil {
		return err
	}
	body := struct {
		MemberType string `json:"memberType"`
		MemberID   string `json:"memberId"`
		Role       string `json:"role"`
	}{MemberType: plan.MemberType.ValueString(), MemberID: plan.MemberID.ValueString(), Role: role}
	var record memberRecord
	err = r.request(ctx, hub.Request{Method: http.MethodPost, Segments: []string{"groups", group.ID, "members"}, Body: body}, http.StatusCreated, &record)
	if err != nil {
		return err
	}
	if err := plan.checkRecord(&record); err != nil || record.Role != role || record.AddedBy != me.ID {
		return errors.New("the Hub did not confirm creation of the requested membership; check the Hub before retrying")
	}
	plan.populate(record)
	plan.ActorID, plan.GroupSlug = types.StringValue(me.ID), types.StringValue(group.Slug)
	plan.EndpointFingerprint = r.endpointFingerprint()
	return nil
}

func (s memberState) checkRecord(record *memberRecord) error {
	if err := record.validate(s.GroupID.ValueString()); err != nil {
		return err
	}
	if record.MemberID != s.MemberID.ValueString() || record.MemberType != s.MemberType.ValueString() {
		return errors.New("the Hub returned a different membership")
	}
	return nil
}

func (r *memberResource) getMember(ctx context.Context, state memberState) (memberRecord, error) {
	var record memberRecord
	if err := r.get(ctx, state.segments(), &record); err != nil {
		return record, err
	}
	return record, state.checkRecord(&record)
}

func (r *memberResource) existing(ctx context.Context, state memberState) (memberRecord, error) {
	if err := r.verifyActor(ctx, state.ActorID, state.EndpointFingerprint); err != nil {
		return memberRecord{}, err
	}
	if _, err := r.verifyMemberScope(ctx, state); err != nil {
		return memberRecord{}, err
	}
	record, err := r.getMember(ctx, state)
	if err == nil && (types.StringPointerValue(record.AddedAt) != state.AddedAt ||
		types.StringValue(record.AddedBy) != state.AddedBy) {
		err = errors.New("the membership changed ownership or was replaced outside Terraform")
	}
	return record, err
}

func (r *memberResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state memberState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	record, err := r.existing(ctx, state)
	if err != nil {
		resp.Diagnostics.AddError("Cannot refresh Scion group membership", refreshError("group membership", err))
		return
	}
	state.populate(record)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (*memberResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Cannot update Scion group membership", "The Hub has no membership update operation. Changes require replacement.")
}

func (r *memberResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state memberState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if _, err := r.existing(ctx, state); err != nil {
		resp.Diagnostics.AddError("Cannot delete Scion group membership", refreshError("group membership", err))
		return
	}
	if err := r.request(ctx, hub.Request{Method: http.MethodDelete, Segments: state.segments()}, http.StatusNoContent, nil); err != nil {
		resp.Diagnostics.AddError("Cannot delete Scion group membership", err.Error())
	}
}

func (r *memberResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, "/")
	var state memberState
	switch {
	case len(parts) == 3 && parts[1] == "user":
		state.MemberProjectID = types.StringNull()
	case len(parts) == 4 && parts[1] == "agent":
		state.MemberProjectID = types.StringValue(parts[2])
	default:
		resp.Diagnostics.AddError("Invalid Scion membership import ID", "Use groupUUID/user/userUUID or groupUUID/agent/projectUUID/agentUUID.")
		return
	}
	state.GroupID, state.MemberType = types.StringValue(parts[0]), types.StringValue(parts[1])
	state.MemberID = types.StringValue(parts[len(parts)-1])
	if err := r.importMember(ctx, &state); err != nil {
		resp.Diagnostics.AddError("Cannot import Scion group membership", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *memberResource) importMember(ctx context.Context, state *memberState) error {
	me, err := r.hubUser(ctx, "")
	if err != nil {
		return err
	}
	group, err := r.verifyMemberScope(ctx, *state)
	if err != nil {
		return err
	}
	record, err := r.getMember(ctx, *state)
	if err != nil {
		return err
	}
	state.populate(record)
	state.ActorID, state.GroupSlug = types.StringValue(me.ID), types.StringValue(group.Slug)
	state.EndpointFingerprint = r.endpointFingerprint()
	return nil
}
