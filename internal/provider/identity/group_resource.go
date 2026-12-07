package identity

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"unicode"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"golang.org/x/text/unicode/norm"
)

type groupResource struct{ lifecycle }

type groupState struct {
	ID                  types.String `tfsdk:"id"`
	ActorID             types.String `tfsdk:"managing_user_id"`
	EndpointFingerprint types.String `tfsdk:"endpoint_fingerprint"`
	Name                types.String `tfsdk:"name"`
	Slug                types.String `tfsdk:"slug"`
	Description         types.String `tfsdk:"description"`
	ParentID            types.String `tfsdk:"parent_id"`
	OwnerID             types.String `tfsdk:"owner_id"`
}

type groupPatch struct {
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

// NewGroupResource returns the resource for explicit Hub groups.
func NewGroupResource() resource.Resource { return &groupResource{} }

func (*groupResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_group"
}

func (*groupResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages an explicit Hub group. Import by group UUID. Use a single writer; the Hub does not provide conditional mutations and cascades deletion to memberships and bindings.",
		Attributes: map[string]schema.Attribute{
			"id":                         resourceOutput("Hub group UUID."),
			"managing_user_id":           resourceOutput("Authenticated Hub user that created or imported this resource."),
			endpointFingerprintAttribute: endpointFingerprintOutput(),
			"name":                       schema.StringAttribute{Required: true},
			"slug": schema.StringAttribute{Optional: true, Computed: true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplaceIfConfigured()}},
			"description": schema.StringAttribute{Optional: true, Computed: true, Description: "The Hub cannot clear a nonempty description."},
			"parent_id":   schema.StringAttribute{Computed: true},
			"owner_id":    schema.StringAttribute{Computed: true},
		},
	}
}

func (s *groupState) populate(g groupRecord) {
	s.ID, s.Name, s.Slug = types.StringValue(g.ID), types.StringValue(g.Name), types.StringValue(g.Slug)
	s.Description, s.ParentID, s.OwnerID = types.StringValue(g.Description), types.StringPointerValue(g.ParentID), types.StringPointerValue(g.OwnerID)
}

func (r *groupResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan groupState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.create(ctx, &plan); err != nil {
		resp.Diagnostics.AddError("Cannot create Scion group", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *groupResource) create(ctx context.Context, plan *groupState) error {
	name, slug := plan.Name.ValueString(), plan.Slug.ValueString()
	if strings.TrimSpace(name) == "" {
		return errors.New("name must not be empty")
	}
	expectedSlug := slug
	if plan.Slug.IsUnknown() {
		expectedSlug = defaultGroupSlug(name)
	}
	if expectedSlug == "" || uuidPattern.MatchString(strings.ToLower(expectedSlug)) || systemGroupSlug(expectedSlug) {
		return errors.New("specify a nonempty, non-UUID slug that does not use a server-managed slug")
	}
	me, err := r.createActor(ctx, plan.EndpointFingerprint)
	if err != nil {
		return err
	}
	body := struct {
		groupPatch
		Slug      string `json:"slug,omitempty"`
		GroupType string `json:"groupType"`
	}{groupPatch: groupPatch{Name: name, Description: plan.Description.ValueString()}, Slug: slug, GroupType: "explicit"}
	var group groupRecord
	err = r.request(ctx, hub.Request{Method: http.MethodPost, Segments: []string{"groups"}, Body: body}, http.StatusCreated, &group)
	if err != nil {
		return err
	}
	if group.measurableHubGroup() != nil || group.Name != name || group.ParentID != nil ||
		group.OwnerID == nil || *group.OwnerID != me.ID || group.Slug != expectedSlug ||
		group.Description != body.Description {
		return errors.New("the Hub did not confirm creation of a group with the requested attributes and scope; check the Hub before retrying")
	}
	plan.populate(group)
	plan.ActorID = types.StringValue(me.ID)
	plan.EndpointFingerprint = r.endpointFingerprint()
	return nil
}

var slugSeparators = regexp.MustCompile(`[^a-z0-9]+`)

// defaultGroupSlug mirrors the Hub's Slugify for POST /groups without a slug.
func defaultGroupSlug(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFD.String(name))
	slug := strings.Trim(slugSeparators.ReplaceAllString(name, "-"), "-")
	if len(slug) > 63 {
		return strings.TrimRight(slug[:63], "-")
	}
	return slug
}

func (r *groupResource) existing(ctx context.Context, state groupState) (groupRecord, error) {
	if err := r.verifyActor(ctx, state.ActorID, state.EndpointFingerprint); err != nil {
		return groupRecord{}, err
	}
	group, err := r.getGroup(ctx, state.ID.ValueString(), nil)
	if err != nil {
		return group, err
	}
	if group.Slug != state.Slug.ValueString() {
		return group, errors.New("the Hub group slug differs from the imported or created group")
	}
	return group, group.measurableHubGroup()
}

func (r *groupResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state groupState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	group, err := r.existing(ctx, state)
	if err != nil {
		resp.Diagnostics.AddError("Cannot refresh Scion group", refreshError("group", err))
		return
	}
	state.populate(group)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *groupResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var state, plan groupState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	group, err := r.existing(ctx, state)
	if err != nil {
		resp.Diagnostics.AddError("Cannot update Scion group", err.Error())
		return
	}
	if err := r.update(ctx, &group, plan); err != nil {
		resp.Diagnostics.AddError("Cannot update Scion group", err.Error())
		return
	}
	plan.populate(group)
	plan.ActorID = state.ActorID
	plan.EndpointFingerprint = state.EndpointFingerprint
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *groupResource) update(ctx context.Context, group *groupRecord, plan groupState) error {
	name := plan.Name.ValueString()
	if strings.TrimSpace(name) == "" || !plan.Slug.IsUnknown() && plan.Slug.ValueString() != group.Slug {
		return errors.New("name must not be empty and slug changes require replacement")
	}
	body := groupPatch{}
	if group.Name != name {
		body.Name = name
	}
	if !plan.Description.IsUnknown() && group.Description != plan.Description.ValueString() {
		body.Description = plan.Description.ValueString()
		if body.Description == "" {
			return errors.New("the Hub cannot clear a nonempty group description")
		}
	}
	if body == (groupPatch{}) {
		return nil
	}
	var result groupRecord
	err := r.request(ctx, hub.Request{Method: http.MethodPatch, Segments: []string{"groups", group.ID}, Body: body}, http.StatusOK, &result)
	if err != nil {
		return err
	}
	if result.measurableHubGroup() != nil || result.ID != group.ID || result.Slug != group.Slug ||
		result.Name != name || body.Description != "" && result.Description != body.Description {
		return errors.New("the Hub did not confirm the requested update to the verified group ID")
	}
	*group = result
	return nil
}

func (r *groupResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state groupState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	group, err := r.existing(ctx, state)
	if err != nil {
		resp.Diagnostics.AddError("Cannot delete Scion group", refreshError("group", err))
		return
	}
	err = r.request(ctx, hub.Request{Method: http.MethodDelete, Segments: []string{"groups", group.ID}}, http.StatusNoContent, nil)
	if err != nil {
		resp.Diagnostics.AddError("Cannot delete Scion group", err.Error())
	}
}

func (r *groupResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if err := requireID(req.ID, "import ID"); err != nil {
		resp.Diagnostics.AddError("Invalid Scion group import ID", err.Error())
		return
	}
	me, err := r.hubUser(ctx, "")
	if err != nil {
		resp.Diagnostics.AddError("Cannot import Scion group", err.Error())
		return
	}
	group, err := r.getGroup(ctx, req.ID, nil)
	if err == nil {
		err = group.measurableHubGroup()
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot import Scion group", err.Error())
		return
	}
	state := groupState{ActorID: types.StringValue(me.ID), EndpointFingerprint: r.endpointFingerprint()}
	state.populate(group)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}
