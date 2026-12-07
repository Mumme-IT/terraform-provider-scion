package startsettings

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type injectedSkillResource struct{ client *hub.Client }

// NewInjectedSkillResource manages one user or project injection by entry UUID.
func NewInjectedSkillResource() resource.Resource { return &injectedSkillResource{} }

func (*injectedSkillResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_injected_skill"
}

func (r *injectedSkillResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*hub.Client)
	if !ok || client == nil {
		resp.Diagnostics.AddError("Invalid Hub client", "The provider did not supply a configured Hub client.")
		return
	}
	r.client = client
}

func (*injectedSkillResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		Description: "Manages one injected skill entry. Changes replace that entry because the Hub has no item update.",
		Attributes: map[string]schema.Attribute{
			"scope":                 schema.StringAttribute{Required: true, PlanModifiers: replace, Description: "Project or user scope."},
			"project_id":            schema.StringAttribute{Optional: true, PlanModifiers: replace, Description: "Required project UUID in project scope."},
			"user_id":               schema.StringAttribute{Optional: true, PlanModifiers: replace, Description: "Required authenticated user UUID in user scope."},
			"id":                    schema.StringAttribute{Computed: true, Description: "Hub-assigned entry UUID."},
			"hub_fingerprint":       schema.StringAttribute{Computed: true, Description: "Fingerprint of the Hub API base."},
			"principal_fingerprint": schema.StringAttribute{Computed: true, Description: "Fingerprint of the authenticated Hub principal."},
			"skill_uri":             schema.StringAttribute{Required: true, PlanModifiers: replace, Description: "Non-secret skill bank reference, such as skill://global/build."},
			"skill_as":              schema.StringAttribute{Optional: true, PlanModifiers: replace, Description: "Non-secret destination name."},
			"optional": schema.BoolAttribute{Optional: true, Computed: true,
				Default: booldefault.StaticBool(false), PlanModifiers: []planmodifier.Bool{boolplanmodifier.RequiresReplace()}},
			"allow_progeny": schema.BoolAttribute{Optional: true, Computed: true,
				Description: "True is valid only in user scope.", Default: booldefault.StaticBool(false),
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.RequiresReplace()}},
			"sort_order": schema.Int64Attribute{Optional: true, Computed: true,
				Description: "Nonzero explicit order. Omit to append on create.", PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplaceIfConfigured()}},
		},
	}
}

type injectionFields struct {
	ID           types.String `tfsdk:"id"`
	SkillURI     types.String `tfsdk:"skill_uri"`
	SkillAs      types.String `tfsdk:"skill_as"`
	Optional     types.Bool   `tfsdk:"optional"`
	AllowProgeny types.Bool   `tfsdk:"allow_progeny"`
	SortOrder    types.Int64  `tfsdk:"sort_order"`
}

type injectedSkillState struct {
	injectionScope
	injectionFields
	Endpoint  types.String `tfsdk:"hub_fingerprint"`
	Principal types.String `tfsdk:"principal_fingerprint"`
}

func (s injectedSkillState) configError(allowUnknown bool) error {
	if err := s.injectionScope.validate(allowUnknown); err != nil {
		return err
	}
	if !(allowUnknown && s.SkillURI.IsUnknown()) && !bankSkillURI(s.SkillURI.ValueString()) {
		return errors.New("skill_uri must be a non-secret skill:// reference or a bank skill name, without credentials, query, or fragment")
	}
	if !s.SkillAs.IsNull() && !(allowUnknown && s.SkillAs.IsUnknown()) && !skillLabel.MatchString(s.SkillAs.ValueString()) {
		return errors.New("skill_as must be a non-empty label without path separators")
	}
	if !allowUnknown && (s.Optional.IsUnknown() || s.AllowProgeny.IsUnknown() || s.SortOrder.IsUnknown()) {
		return errors.New("injected skill arguments must be known before creating the entry")
	}
	if s.Scope.ValueString() == "project" && s.AllowProgeny.ValueBool() {
		return errors.New("allow_progeny can be true only in user scope")
	}
	if !s.SortOrder.IsNull() && !s.SortOrder.IsUnknown() && s.SortOrder.ValueInt64() == 0 {
		return errors.New("sort_order must be nonzero when configured; omit it to append")
	}
	return nil
}

func (r *injectedSkillResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config injectedSkillState
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if !resp.Diagnostics.HasError() {
		if err := config.configError(true); err != nil {
			resp.Diagnostics.AddError("Invalid injected skill configuration", err.Error())
		}
	}
}

func (r *injectedSkillResource) bind(ctx context.Context, s *injectedSkillState, existing bool) error {
	if err := s.injectionScope.validate(false); err != nil {
		return err
	}
	if r.client == nil {
		return errors.New("configure the Hub client before managing an injected skill")
	}
	endpoint := types.StringValue(r.client.EndpointFingerprint())
	if existing && !s.Endpoint.Equal(endpoint) {
		return errors.New("configured Hub API base differs from the one recorded in state")
	}
	profile, err := s.profile(ctx, r.client)
	if err != nil {
		return err
	}
	wantProject := "project:" + s.ProjectID.ValueString()
	localUser := profile.Principal == "user" && profile.Credential == "interactive" && profile.Boundary == "hub"
	tokenUser := profile.Principal == "user" && profile.Credential == "uat" &&
		(profile.Boundary == "hub" || s.Scope.ValueString() == "project" && profile.Boundary == wantProject)
	devUser := profile.Principal == "dev" && profile.Credential == "dev" && profile.Boundary == "hub"
	if !(localUser || tokenUser || devUser) {
		return errors.New("credential does not identify a supported local Hub user in this boundary")
	}
	principal := types.StringValue(fmt.Sprintf("%x", sha256.Sum256([]byte(profile.Principal+":"+profile.ID))))
	if existing && !s.Principal.Equal(principal) {
		return errors.New("authenticated Hub principal differs from the one recorded in state")
	}
	s.Endpoint, s.Principal = endpoint, principal
	return nil
}

func (r *injectedSkillResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	const summary = "Cannot create injected skill"
	resp.State.RemoveResource(ctx)
	var state injectedSkillState
	var configuredOrder types.Int64
	resp.Diagnostics.Append(req.Plan.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("sort_order"), &configuredOrder)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if configuredOrder.IsNull() {
		state.SortOrder = types.Int64Null()
	}
	if err := state.configError(false); err != nil {
		resp.Diagnostics.AddError(summary, err.Error())
		return
	}
	if err := r.bind(ctx, &state, false); err != nil {
		resp.Diagnostics.AddError(summary, err.Error())
		return
	}
	body := addInjectedSkillRequest{
		SkillURI: state.SkillURI.ValueString(), SkillAs: state.SkillAs.ValueString(),
		Optional: state.Optional.ValueBool(), AllowProgeny: state.AllowProgeny.ValueBool(), SortOrder: state.SortOrder.ValueInt64(),
	}
	var result struct {
		injectedSkillEntry
		responseFlags
	}
	request := hub.Request{Method: http.MethodPost, Segments: state.segments(), Body: body}
	status, err := injectionRequest(ctx, r.client, request, &result, http.StatusCreated)
	if status == http.StatusConflict {
		resp.Diagnostics.AddError(summary, "The Hub reports a conflict. Verify the existing entry and import its exact scope and UUID if you intend to manage it.")
		return
	}
	if err != nil {
		resp.Diagnostics.AddError(summary, fmt.Sprintf("%s. Verify the scoped list before submitting another create.", err))
		return
	}
	if result.incomplete() || !validUUID(result.ID) {
		resp.Diagnostics.AddError(summary, "The Hub did not confirm the UUID of the created entry. Verify the scoped list before submitting another create.")
		return
	}
	entry, err := state.find(ctx, r.client, result.ID)
	if err == nil && (!matchesInjection(result.injectedSkillEntry, body) || !matchesInjection(entry, body) ||
		entry.addInjectedSkillRequest != result.addInjectedSkillRequest) {
		err = errors.New("the scoped read did not confirm the created definition")
	}
	if err != nil {
		resp.Diagnostics.AddError(summary, fmt.Sprintf("Verify entry %s in the configured scope before importing it or submitting another create: %s.", result.ID, err))
		return
	}
	state.injectionFields = entry.stateFields()
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func matchesInjection(entry injectedSkillEntry, request addInjectedSkillRequest) bool {
	return entry.SkillURI == request.SkillURI && entry.SkillAs == request.SkillAs &&
		entry.Optional == request.Optional && entry.AllowProgeny == request.AllowProgeny &&
		(request.SortOrder == 0 || entry.SortOrder == request.SortOrder)
}

func (r *injectedSkillResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state injectedSkillState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	entry, err := r.readBound(ctx, &state)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read injected skill", err.Error())
		return
	}
	if entry.ID == "" {
		resp.State.RemoveResource(ctx)
		return
	}
	if !entry.manageable() {
		resp.Diagnostics.AddError("Cannot read injected skill", "The entry contains a reference or alias this resource cannot safely store.")
		return
	}
	state.injectionFields = entry.stateFields()
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (*injectedSkillResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("No injected skill item update", "Replace the entry. The Hub's collection update replaces every entry in the scope.")
}

func (r *injectedSkillResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	const summary = "Cannot delete injected skill"
	var state injectedSkillState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	entry, err := r.readBound(ctx, &state)
	if err != nil {
		resp.Diagnostics.AddError(summary, err.Error())
		return
	}
	if entry.ID == "" {
		return
	}
	request := hub.Request{Method: http.MethodDelete, Segments: append(state.segments(), entry.ID)}
	status, err := injectionRequest(ctx, r.client, request, nil, http.StatusNoContent)
	// A lost response or a server error may follow a successful deletion.
	// Confirm through the scoped list; do not retry DELETE.
	if err != nil && status >= 400 && status < 500 && status != http.StatusNotFound {
		resp.Diagnostics.AddError(summary, err.Error())
		return
	}
	entry, readErr := state.find(ctx, r.client, entry.ID)
	if readErr != nil {
		resp.Diagnostics.AddError(summary, fmt.Sprintf("Cannot confirm removal in the scoped list: %s.", readErr))
	} else if entry.ID != "" {
		detail := "The entry is still present in the scoped list."
		if err != nil {
			detail = fmt.Sprintf("%s. %s", err, detail)
		}
		resp.Diagnostics.AddError(summary, detail)
	}
}

func (r *injectedSkillResource) readBound(ctx context.Context, state *injectedSkillState) (injectedSkillEntry, error) {
	if !validUUID(state.ID.ValueString()) {
		return injectedSkillEntry{}, errors.New("state must contain a canonical injected skill entry UUID")
	}
	if err := r.bind(ctx, state, true); err != nil {
		return injectedSkillEntry{}, err
	}
	return state.find(ctx, r.client, state.ID.ValueString())
}

func (r *injectedSkillResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	const summary = "Cannot import injected skill"
	parts := strings.Split(req.ID, "/")
	if len(parts) != 3 || !validUUID(parts[1]) || !validUUID(parts[2]) || (parts[0] != "user" && parts[0] != "project") {
		resp.Diagnostics.AddError(summary, "Use user/<user UUID>/<entry UUID> or project/<project UUID>/<entry UUID>.")
		return
	}
	state := injectedSkillState{}
	state.Scope = types.StringValue(parts[0])
	if parts[0] == "user" {
		state.UserID = types.StringValue(parts[1])
	} else {
		state.ProjectID = types.StringValue(parts[1])
	}
	if err := r.bind(ctx, &state, false); err != nil {
		resp.Diagnostics.AddError(summary, err.Error())
		return
	}
	entry, err := state.find(ctx, r.client, parts[2])
	if err != nil {
		resp.Diagnostics.AddError(summary, err.Error())
		return
	}
	if entry.ID == "" || !entry.manageable() {
		resp.Diagnostics.AddError(summary, "The exact entry is absent from the scoped list or contains an unsupported reference or alias.")
		return
	}
	state.injectionFields = entry.stateFields()
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (entry injectedSkillEntry) manageable() bool {
	return bankSkillURI(entry.SkillURI) && (entry.SkillAs == "" || skillLabel.MatchString(entry.SkillAs))
}

func (entry injectedSkillEntry) stateFields() injectionFields {
	fields := injectionFields{
		ID: types.StringValue(entry.ID), Optional: types.BoolValue(entry.Optional),
		AllowProgeny: types.BoolValue(entry.AllowProgeny), SortOrder: types.Int64Value(entry.SortOrder),
	}
	if bankSkillURI(entry.SkillURI) {
		fields.SkillURI = types.StringValue(entry.SkillURI)
	}
	if skillLabel.MatchString(entry.SkillAs) {
		fields.SkillAs = types.StringValue(entry.SkillAs)
	}
	return fields
}
