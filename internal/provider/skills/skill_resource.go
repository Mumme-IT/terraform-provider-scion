package skills

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type skillModel struct {
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	Slug        types.String `tfsdk:"slug"`
	Description types.String `tfsdk:"description"`
	Tags        types.List   `tfsdk:"tags"`
	Scope       types.String `tfsdk:"scope"`
	ScopeID     types.String `tfsdk:"scope_id"`
	Owner       types.String `tfsdk:"owner_id"`
	Status      types.String `tfsdk:"status"`
	Hub         types.String `tfsdk:"hub_fingerprint"`
}

func (m skillModel) desired(ctx context.Context, diags *diag.Diagnostics) skill {
	item := skill{
		scope: scope{m.Scope.ValueString(), m.ScopeID.ValueString()},
		ID:    m.ID.ValueString(), Name: m.Name.ValueString(), Description: m.Description.ValueString(),
		Owner: m.Owner.ValueString(), Status: m.Status.ValueString(),
	}
	item.Tags = []string{}
	diags.Append(m.Tags.ElementsAs(ctx, &item.Tags, false)...)
	return item
}

func skillState(ctx context.Context, item skill, fingerprint string, diags *diag.Diagnostics) skillModel {
	if item.Tags == nil {
		item.Tags = []string{}
	}
	tags, conversion := types.ListValueFrom(ctx, types.StringType, item.Tags)
	diags.Append(conversion...)
	result := skillModel{
		ID: types.StringValue(item.ID), Name: types.StringValue(item.Name), Slug: types.StringValue(item.Slug),
		Description: types.StringValue(item.Description), Tags: tags, Scope: types.StringValue(item.scope.Kind),
		Owner: types.StringValue(item.Owner), Status: types.StringValue(item.Status), Hub: types.StringValue(fingerprint),
	}
	if item.scope.ID != "" {
		result.ScopeID = types.StringValue(item.scope.ID)
	}
	return result
}

func sameSkillValues(a, b skill) bool {
	return a.Name == b.Name && a.Description == b.Description && slices.Equal(a.Tags, b.Tags)
}

type skillResource struct{ client hubClient }

// NewSkillResource manages metadata and archives a skill on destroy.
func NewSkillResource() resource.Resource { return &skillResource{} }

func (*skillResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_skill"
}

func computedIdentity() schema.StringAttribute {
	return schema.StringAttribute{Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}}
}

func (*skillResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages metadata for a Scion skill owned by the authenticated user. Destroy archives the skill without deleting its versions. Import uses the skill UUID.",
		Attributes: map[string]schema.Attribute{
			"id": computedIdentity(), "owner_id": computedIdentity(), "hub_fingerprint": computedIdentity(),
			"slug": schema.StringAttribute{Computed: true}, "status": schema.StringAttribute{Computed: true},
			"name": schema.StringAttribute{Required: true, PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Description: "Skill name. Changing it replaces the skill because the Hub does not move version storage on rename."},
			"description": schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("")},
			"tags":        schema.ListAttribute{Optional: true, Computed: true, ElementType: types.StringType, Default: listdefault.StaticValue(types.ListValueMust(types.StringType, nil))},
			"scope":       schema.StringAttribute{Required: true, PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"scope_id":    schema.StringAttribute{Optional: true, PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
		},
	}
}

func (r *skillResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *skillResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var model skillModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &model)...)
	planned := model.desired(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if !planned.scope.valid() || !skillName.MatchString(planned.Name) {
		report(&resp.Diagnostics, "skill create", errors.New("invalid name or scope; project and user scopes require scope_id, global scope does not"))
		return
	}
	owner, err := actor(ctx, r.client)
	if err != nil {
		report(&resp.Diagnostics, "skill create", err)
		return
	}
	if planned.scope.Kind == "user" && planned.scope.ID != owner {
		report(&resp.Diagnostics, "skill create", errors.New("scope_id does not match the authenticated user"))
		return
	}
	body := struct {
		scope
		Name        string   `json:"name"`
		Description string   `json:"description,omitempty"`
		Tags        []string `json:"tags,omitempty"`
	}{planned.scope, planned.Name, planned.Description, planned.Tags}
	var result struct {
		Skill skill `json:"skill"`
	}
	if err := exchange(ctx, r.client, http.MethodPost, []string{"skills"}, nil, body, &result, http.StatusCreated); err != nil {
		report(&resp.Diagnostics, "skill create", err)
		return
	}
	if result.Skill.scope != planned.scope || !result.Skill.ownedBy(owner) || !sameSkillValues(result.Skill, planned) {
		report(&resp.Diagnostics, "skill create", errors.New("the write response did not confirm the requested skill and owner; inspect the Hub before retrying"))
		return
	}
	r.saveSkill(ctx, result.Skill.ID, owner, planned, &resp.Diagnostics, func(state skillModel) {
		resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
	})
}

func (r *skillResource) saveSkill(ctx context.Context, id, owner string, planned skill, diags *diag.Diagnostics, set func(skillModel)) {
	item, err := readSkill(ctx, r.client, id)
	if err == nil && (item.scope != planned.scope || !item.ownedBy(owner) || item.Status != "active" || !sameSkillValues(item, planned)) {
		err = errors.New("read-back did not confirm the requested skill and owner; inspect the Hub before retrying")
	}
	if err != nil {
		report(diags, "skill read-back", err)
		return
	}
	set(skillState(ctx, item, r.client.EndpointFingerprint(), diags))
}

func (r *skillResource) storedSkill(ctx context.Context, state skillModel) (skill, error) {
	if r.client == nil || state.Hub.ValueString() != r.client.EndpointFingerprint() {
		return skill{}, errors.New("the configured Hub differs from the Hub recorded in state")
	}
	item, err := readSkill(ctx, r.client, state.ID.ValueString())
	if err != nil {
		return skill{}, err
	}
	owner := state.Owner.ValueString()
	if !uuid.MatchString(owner) || !item.ownedBy(owner) || item.scope != (scope{state.Scope.ValueString(), state.ScopeID.ValueString()}) {
		return skill{}, errors.New("the skill scope or owner differs from state")
	}
	current, err := actor(ctx, r.client)
	if err != nil {
		return skill{}, err
	}
	if current != owner {
		return skill{}, errors.New("the credential does not own this skill")
	}
	return item, nil
}

func (r *skillResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state skillModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	item, err := r.storedSkill(ctx, state)
	if err != nil {
		report(&resp.Diagnostics, "skill refresh", err)
		return
	}
	if item.Status == "archived" {
		resp.State.RemoveResource(ctx)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, skillState(ctx, item, r.client.EndpointFingerprint(), &resp.Diagnostics))...)
}

func (r *skillResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var state, plan skillModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	prior, desired := state.desired(ctx, &resp.Diagnostics), plan.desired(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	item, err := r.storedSkill(ctx, state)
	if err == nil && (item.Status != "active" || desired.scope != item.scope || !sameSkillValues(item, prior)) {
		err = errors.New("the skill has changed since planning")
	}
	if err == nil && desired.Name != item.Name {
		err = errors.New("the Hub does not move version storage when a skill is renamed")
	}
	if err == nil && desired.Description == "" && item.Description != "" {
		err = errors.New("this Hub cannot clear a skill description")
	}
	if err != nil {
		report(&resp.Diagnostics, "skill update", err)
		return
	}
	body := struct {
		Description string    `json:"description,omitempty"`
		Tags        *[]string `json:"tags,omitempty"`
	}{}
	if desired.Description != item.Description {
		body.Description = desired.Description
	}
	if !slices.Equal(item.Tags, desired.Tags) {
		body.Tags = &desired.Tags
	}
	if !sameSkillValues(item, desired) {
		if err := exchange(ctx, r.client, http.MethodPatch, skillRoute(item.ID), nil, body, nil, http.StatusOK); err != nil {
			report(&resp.Diagnostics, "skill update", err)
			return
		}
	}
	r.saveSkill(ctx, item.ID, item.Owner, desired, &resp.Diagnostics, func(state skillModel) {
		resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
	})
}

func (r *skillResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state skillModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	prior := state.desired(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	item, err := r.storedSkill(ctx, state)
	if err == nil && item.Status == "archived" {
		return
	}
	if err == nil && !sameSkillValues(item, prior) {
		err = errors.New("the skill has changed since planning")
	}
	if err == nil {
		err = exchange(ctx, r.client, http.MethodDelete, skillRoute(item.ID), nil, nil, nil, http.StatusNoContent)
	}
	if err == nil {
		item, err = r.storedSkill(ctx, state)
		if err == nil && item.Status != "archived" {
			err = errors.New("the Hub did not confirm that the skill was archived")
		}
	}
	if err != nil {
		report(&resp.Diagnostics, "skill archive", err)
	}
}

func (r *skillResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	owner, err := actor(ctx, r.client)
	if err == nil {
		var item skill
		item, err = readSkill(ctx, r.client, req.ID)
		if err == nil && (!item.ownedBy(owner) || item.Status != "active") {
			err = errors.New("only an active skill owned by the authenticated user can be imported")
		}
		if err == nil {
			resp.Diagnostics.Append(resp.State.Set(ctx, skillState(ctx, item, r.client.EndpointFingerprint(), &resp.Diagnostics))...)
		}
	}
	if err != nil {
		report(&resp.Diagnostics, "skill import", err)
	}
}
