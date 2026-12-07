package experiments

import (
	"context"
	"errors"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	overrideIDPrefix       = "hub/"
	overrideHubFingerprint = "hub_fingerprint"
)

// NewOverrideResource returns the per-name experiment override resource.
func NewOverrideResource() resource.Resource {
	return &overrideResource{}
}

type overrideResource struct {
	client *hub.Client
}

var (
	_ resource.ResourceWithConfigure   = (*overrideResource)(nil)
	_ resource.ResourceWithImportState = (*overrideResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*overrideResource)(nil)
)

type overrideModel struct {
	overrideBinding
	ID       types.String `tfsdk:"id"`
	Name     types.String `tfsdk:"name"`
	Override types.Bool   `tfsdk:"override"`
	Default  types.Bool   `tfsdk:"default"`
	Enabled  types.Bool   `tfsdk:"enabled"`
	Revision types.Int64  `tfsdk:"revision"`
}

func (*overrideResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_experiment_override"
}

func (*overrideResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages one explicit Hub experiment override. State is bound to the Hub endpoint and authenticated principal. Destroy restores that name's default. All overrides share an admin section revision, so concurrent writes can require a new plan.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, Description: "Override identity in the form hub/name."},
			overrideHubFingerprint: schema.StringAttribute{
				Computed:    true,
				Description: "Fingerprint of the normalized Hub API endpoint.",
			},
			"principal_fingerprint": schema.StringAttribute{
				Computed:      true,
				Description:   "Fingerprint of the authenticated Hub principal, independent of the bearer token.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:      true,
				Description:   "Registered experiment name.",
				Validators:    []validator.String{nameValidator{}},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"override": schema.BoolAttribute{Required: true, Description: "Explicit value to store, even when it matches the default."},
			"default":  schema.BoolAttribute{Computed: true, Description: "Hub default without an explicit override."},
			"enabled":  schema.BoolAttribute{Computed: true, Description: "Effective value reported by the Hub."},
			"revision": schema.Int64Attribute{Computed: true, Description: "Revision of the experiment settings read for this resource."},
		},
	}
}

func (r *overrideResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*hub.Client)
	if !ok || client == nil {
		resp.Diagnostics.AddError("Unexpected Scion provider configuration", "The experiment override resource requires a configured Hub client.")
		return
	}
	r.client = client
}

func (r *overrideResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if !req.State.Raw.IsNull() {
		var prior overrideModel
		resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
		if resp.Diagnostics.HasError() {
			return
		}
		if err := prior.overrideBinding.validate(); err != nil {
			resp.Diagnostics.AddError("Cannot verify experiment override scope", err.Error())
			return
		}
		if err := verifyEndpoint(r.client, prior.HubFingerprint, "state"); err != nil {
			resp.Diagnostics.AddError("Cannot verify experiment override scope", err.Error())
			return
		}
	}

	// Terraform can plan a replacement with no prior state for the new instance.
	// Pin the endpoint so its create cannot apply to another Hub.
	if !req.Plan.Raw.IsNull() && r.client != nil {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root(overrideHubFingerprint), endpointFingerprint(r.client))...)
	}
}

func (r *overrideResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan overrideModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := plan.validateConfiguration(); err != nil {
		resp.Diagnostics.AddError("Invalid experiment override", err.Error())
		return
	}
	if plan.HubFingerprint.ValueString() == "" {
		resp.Diagnostics.AddError("Cannot verify experiment override scope", "The plan has no verified Hub endpoint. Create a new plan with the intended Hub configured.")
		return
	}
	if err := verifyEndpoint(r.client, plan.HubFingerprint, "the plan"); err != nil {
		resp.Diagnostics.AddError("Cannot verify experiment override scope", err.Error())
		return
	}
	binding, err := resolveBinding(ctx, r.client, nil)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify experiment override scope", err.Error())
		return
	}
	name := plan.Name.ValueString()
	snapshot, entry, err := r.readRegistered(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Cannot check experiment override before create", err.Error())
		return
	}
	if entry.Override != nil {
		resp.Diagnostics.AddError("Experiment override already exists", "Import "+overrideIDPrefix+name+" to manage the stored override.")
		return
	}
	snapshot, err = writeOverride(ctx, r.client, name, plan.Override.ValueBoolPointer(), snapshot.Revision)
	if err != nil {
		resp.Diagnostics.AddError("Cannot create experiment override", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, snapshot.overrideState(name, binding))...)
}

func (r *overrideResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior overrideModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := prior.validateState(); err != nil {
		resp.Diagnostics.AddError("Invalid experiment override state", err.Error())
		return
	}
	if _, err := resolveBinding(ctx, r.client, &prior.overrideBinding); err != nil {
		resp.Diagnostics.AddError("Cannot verify experiment override scope", err.Error())
		return
	}
	name := prior.Name.ValueString()
	snapshot, entry, err := r.readRegistered(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Cannot refresh experiment override", err.Error())
		return
	}
	priorRevision := prior.Revision.ValueInt64()
	if snapshot.Revision < priorRevision {
		err := errors.New("The Hub returned an older section revision. Refresh again against a current Hub replica.")
		resp.Diagnostics.AddError("Stale experiment settings", withRequestID(err, snapshot.RequestID).Error())
		return
	}
	if snapshot.Revision == priorRevision && !types.BoolPointerValue(entry.Override).Equal(prior.Override) {
		err := errors.New("The Hub reported a different stored override at the same section revision. Verify the Hub and refresh again.")
		resp.Diagnostics.AddError("Inconsistent experiment settings", withRequestID(err, snapshot.RequestID).Error())
		return
	}
	if entry.Override == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, snapshot.overrideState(name, prior.overrideBinding))...)
}

func (r *overrideResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, prior overrideModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := prior.validateState(); err != nil {
		resp.Diagnostics.AddError("Invalid experiment override state", err.Error())
		return
	}
	if err := plan.validateConfiguration(); err != nil {
		resp.Diagnostics.AddError("Invalid experiment override", err.Error())
		return
	}
	name := prior.Name.ValueString()
	if !plan.Name.Equal(prior.Name) {
		resp.Diagnostics.AddError("Cannot rename experiment override", "Changing the experiment name requires replacement.")
		return
	}
	if _, err := resolveBinding(ctx, r.client, &prior.overrideBinding); err != nil {
		resp.Diagnostics.AddError("Cannot verify experiment override scope", err.Error())
		return
	}
	if plan.Override.Equal(prior.Override) {
		resp.Diagnostics.Append(resp.State.Set(ctx, prior)...)
		return
	}
	// Use the plan's prior state. The Hub checks the revision and the document
	// authoritatively, without rebasing the plan on a newer section revision.
	snapshot, err := writeOverride(ctx, r.client, name, plan.Override.ValueBoolPointer(), prior.Revision.ValueInt64())
	if err != nil {
		resp.Diagnostics.AddError("Cannot update experiment override", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, snapshot.overrideState(name, prior.overrideBinding))...)
}

func (r *overrideResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var prior overrideModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := prior.validateState(); err != nil {
		resp.Diagnostics.AddError("Invalid experiment override state", err.Error())
		return
	}
	if _, err := resolveBinding(ctx, r.client, &prior.overrideBinding); err != nil {
		resp.Diagnostics.AddError("Cannot verify experiment override scope", err.Error())
		return
	}
	_, err := writeOverride(ctx, r.client, prior.Name.ValueString(), nil, prior.Revision.ValueInt64())
	if err != nil {
		resp.Diagnostics.AddError("Cannot reset experiment override", err.Error())
		return
	}
	resp.State.RemoveResource(ctx)
}

func (r *overrideResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	name, hasScope := strings.CutPrefix(req.ID, overrideIDPrefix)
	if !hasScope || !experimentName.MatchString(name) {
		resp.Diagnostics.AddError("Invalid experiment override import ID", "Use hub/name with a valid experiment name.")
		return
	}
	binding, err := resolveBinding(ctx, r.client, nil)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify experiment override scope", err.Error())
		return
	}
	snapshot, entry, err := r.readRegistered(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Cannot import experiment override", err.Error())
		return
	}
	if entry.Override == nil {
		resp.Diagnostics.AddError("No experiment override to import", "The Hub reports no stored override for this name.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, snapshot.overrideState(name, binding))...)
}

func (r *overrideResource) readRegistered(ctx context.Context, name string) (adminSnapshot, adminExperiment, error) {
	snapshot, err := readAdmin(ctx, r.client)
	if err != nil {
		return adminSnapshot{}, adminExperiment{}, err
	}
	entry, err := snapshot.registered(name)
	return snapshot, entry, err
}

func (s adminSnapshot) overrideState(name string, binding overrideBinding) overrideModel {
	entry := s.Experiments[name]
	return overrideModel{
		overrideBinding: binding,
		ID:              types.StringValue(overrideIDPrefix + name),
		Name:            types.StringValue(name),
		Override:        types.BoolPointerValue(entry.Override),
		Default:         types.BoolValue(entry.Default),
		Enabled:         types.BoolValue(entry.Enabled),
		Revision:        types.Int64Value(s.Revision),
	}
}

func (m overrideModel) validateConfiguration() error {
	if !experimentName.MatchString(m.Name.ValueString()) || m.Override.IsUnknown() || m.Override.IsNull() {
		return errors.New("specify a valid experiment name and an explicit boolean override")
	}
	return nil
}

func (m overrideModel) validateState() error {
	if err := m.validateConfiguration(); err != nil {
		return err
	}
	if m.ID.ValueString() != overrideIDPrefix+m.Name.ValueString() ||
		m.Revision.IsUnknown() || m.Revision.IsNull() || m.Revision.ValueInt64() < 0 {
		return errors.New("the stored override has no valid Hub identity or section revision")
	}
	return nil
}

type nameValidator struct{}

func (nameValidator) Description(context.Context) string {
	return "The experiment name must match " + experimentName.String() + "."
}

func (v nameValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v nameValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() && !experimentName.MatchString(req.ConfigValue.ValueString()) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid experiment name", v.Description(ctx))
	}
}
