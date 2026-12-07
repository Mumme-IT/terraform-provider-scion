package serviceaccount

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	userImportOnly               = "The baseline has no user-scoped registration create endpoint. Import an existing registration. Terraform cannot replace a user registration."
	endpointFingerprintAttribute = "endpoint_fingerprint"
)

// NewResource returns the resource for a Scion GCP service account registration.
func NewResource() resource.Resource {
	return &registrationResource{}
}

type registrationResource struct {
	client *hub.Client
}

var (
	_ resource.ResourceWithConfigure      = (*registrationResource)(nil)
	_ resource.ResourceWithImportState    = (*registrationResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*registrationResource)(nil)
	_ resource.ResourceWithValidateConfig = (*registrationResource)(nil)
)

type metadata struct {
	Email              types.String `tfsdk:"email"`
	Project            types.String `tfsdk:"gcp_project_id"`
	DisplayName        types.String `tfsdk:"display_name"`
	DefaultScopes      types.List   `tfsdk:"default_scopes"`
	Managed            types.Bool   `tfsdk:"managed"`
	Verified           types.Bool   `tfsdk:"verified"`
	VerificationStatus types.String `tfsdk:"verification_status"`
}

type resourceModel struct {
	selector
	metadata
	AuthenticatedUserID types.String `tfsdk:"authenticated_user_id"`
	EndpointFingerprint types.String `tfsdk:"endpoint_fingerprint"`
}

func readMetadata(ctx context.Context, item registration) (metadata, diag.Diagnostics) {
	scopes, diagnostics := types.ListValueFrom(ctx, types.StringType, item.Scopes)
	return metadata{
		Email:              types.StringValue(item.Email),
		Project:            types.StringValue(item.ProjectID),
		DisplayName:        types.StringValue(item.DisplayName),
		DefaultScopes:      scopes,
		Managed:            types.BoolValue(*item.Managed),
		Verified:           types.BoolValue(*item.Verified),
		VerificationStatus: types.StringValue(item.status()),
	}, diagnostics
}

func (*registrationResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_gcp_service_account"
}

func (*registrationResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		Description: "Registers an existing GCP service account in Scion. The Hub can automatically check impersonation during registration. The pinned Hub has no update route, so changes to registration settings require replacement. User registrations are import-only. Destroy removes the Scion registration without forcing dependent defaults or deleting anything in Google IAM.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, Description: "Scion registration UUID. Import with hub/<id>, project/<project UUID>/<id>, or user/<user UUID>/<id>."},
			"scope": schema.StringAttribute{
				Required: true, PlanModifiers: replace,
				Description: "Registration scope: hub, project, or user (import only).",
			},
			"scope_id": schema.StringAttribute{Optional: true, PlanModifiers: replace, Description: scopeIDDescription},
			"email": schema.StringAttribute{
				Required: true, PlanModifiers: replace, Description: "Email address of the existing GCP service account.",
			},
			"gcp_project_id": schema.StringAttribute{
				Optional: true, Computed: true, PlanModifiers: replace,
				Description: "GCP project ID. On create, the Hub can infer it from a standard service account email when omitted.",
			},
			"display_name": schema.StringAttribute{
				Optional: true, Computed: true, PlanModifiers: replace, Description: "Label for the registration.",
			},
			"default_scopes": schema.ListAttribute{
				Optional: true, Computed: true, ElementType: types.StringType, PlanModifiers: []planmodifier.List{listplanmodifier.RequiresReplace()},
				Description: "Default OAuth scopes. Omit to use the Hub default on create.",
			},
			"managed":               schema.BoolAttribute{Computed: true, Description: "Whether the Hub originally minted the underlying GCP account."},
			"verified":              schema.BoolAttribute{Computed: true, Description: "Whether the Hub last verified impersonation."},
			"verification_status":   schema.StringAttribute{Computed: true, Description: "Last recorded verification status: unverified, verified, or failed."},
			"authenticated_user_id": schema.StringAttribute{Computed: true, Description: "Hub user that created or imported this Terraform binding."},
			endpointFingerprintAttribute: schema.StringAttribute{
				Computed:    true,
				Description: "Fingerprint of the normalized Hub API endpoint for this Terraform binding, without credentials.",
			},
		},
	}
}

func (r *registrationResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	configure(req.ProviderData, &r.client, &resp.Diagnostics)
}

func (*registrationResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config resourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if !resp.Diagnostics.HasError() {
		validateRegistration(config, &resp.Diagnostics)
	}
}

func validateRegistration(config resourceModel, diagnostics *diag.Diagnostics) {
	validateScope(config.selector, diagnostics)
	if !config.Email.IsNull() && !config.Email.IsUnknown() && !validEmail(config.Email.ValueString()) {
		diagnostics.AddAttributeError(path.Root("email"), "Invalid service account email", "Provide an email address without surrounding whitespace or slashes.")
	}
	if !config.Project.IsNull() && !config.Project.IsUnknown() && config.Project.ValueString() == "" {
		diagnostics.AddAttributeError(path.Root("gcp_project_id"), "Empty GCP project ID", "Set a GCP project ID or omit it to let the Hub infer it.")
	}
	if !config.DefaultScopes.IsNull() && !config.DefaultScopes.IsUnknown() && len(config.DefaultScopes.Elements()) == 0 {
		diagnostics.AddAttributeError(path.Root("default_scopes"), "Empty OAuth scopes", "Omit default_scopes to use the Hub default.")
	}
}

func (r *registrationResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	var prior resourceModel
	hasState := !req.State.Raw.IsNull()
	if hasState {
		resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
		if resp.Diagnostics.HasError() {
			return
		}
		if err := r.verifyEndpoint(prior.EndpointFingerprint); err != nil {
			resp.Diagnostics.AddError("Cannot plan GCP registration", err.Error())
			return
		}
	}
	if req.Plan.Raw.IsNull() {
		return
	}
	var config resourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !hasState {
		if config.Scope.ValueString() == userScope {
			resp.Diagnostics.AddError("User registration cannot be created or replaced", userImportOnly)
			return
		}
	} else if (config.Scope.ValueString() == userScope || prior.Scope.ValueString() == userScope) &&
		(!config.Scope.Equal(prior.Scope) || !config.ScopeID.Equal(prior.ScopeID) || !config.Email.Equal(prior.Email) ||
			configuredChange(config.Project, prior.Project) || configuredChange(config.DisplayName, prior.DisplayName) ||
			configuredChange(config.DefaultScopes, prior.DefaultScopes)) {
		resp.Diagnostics.AddError("User registration cannot be created or replaced", userImportOnly)
		return
	}
	// Bind the create step of saved replacements, including create-before-destroy.
	if r.client != nil {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root(endpointFingerprintAttribute),
			types.StringValue(r.client.EndpointFingerprint()))...)
	}
}

func configuredChange(config, prior attr.Value) bool {
	return !config.IsNull() && !config.Equal(prior)
}

func (r *registrationResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan resourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	validateRegistration(plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	target, err := newScope(plan.Scope.ValueString(), plan.ScopeID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Invalid registration scope", err.Error())
		return
	}
	if target.scope == userScope {
		resp.Diagnostics.AddError("User registration cannot be created", userImportOnly)
		return
	}
	if !plan.EndpointFingerprint.IsNull() && !plan.EndpointFingerprint.IsUnknown() {
		if err := r.verifyEndpoint(plan.EndpointFingerprint); err != nil {
			resp.Diagnostics.AddError("Cannot create GCP registration", err.Error())
			return
		}
	}
	caller, err := readCaller(ctx, r.client, target, "")
	if err != nil {
		resp.Diagnostics.AddError("Cannot create GCP registration", err.Error())
		return
	}

	spec := registrationSpec{Email: plan.Email.ValueString(), ProjectID: plan.Project.ValueString(), DisplayName: plan.DisplayName.ValueString()}
	if !plan.DefaultScopes.IsUnknown() && !plan.DefaultScopes.IsNull() {
		resp.Diagnostics.Append(plan.DefaultScopes.ElementsAs(ctx, &spec.Scopes, false)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	segments, query := target.collectionRoute()
	var created struct {
		registration
		VerificationFailed bool `json:"verificationFailed"`
	}
	err = request(ctx, r.client, hub.Request{Method: http.MethodPost, Segments: segments, Query: query, Body: spec}, http.StatusCreated, &created)
	if err != nil {
		reportCreateError(resp, target, err)
		return
	}
	if err := target.checkIdentity(created.registration); err != nil {
		reportCreateError(resp, target, err)
		return
	}
	target.id = created.ID
	item, err := readItem(ctx, r.client, target)
	if err != nil {
		resp.Diagnostics.AddError("Registration created but readback failed",
			fmt.Sprintf("%s. Check the existing registration and import %s before attempting another create.", err, target))
		return
	}
	if item.Email != spec.Email || *item.Managed || item.CreatedBy != caller ||
		(!plan.Project.IsUnknown() && !plan.Project.IsNull() && plan.Project.ValueString() != item.ProjectID) ||
		(!plan.DisplayName.IsUnknown() && !plan.DisplayName.IsNull() && plan.DisplayName.ValueString() != item.DisplayName) {
		resp.Diagnostics.AddError("Registration readback differs from the create request",
			fmt.Sprintf("Check the existing registration and import %s if it is the intended account.", target))
		return
	}
	r.saveRegistration(ctx, &resp.Diagnostics, &resp.State, target, caller, item, plan.DefaultScopes)
	if created.VerificationFailed {
		resp.Diagnostics.AddWarning("Registration created but the Hub could not verify impersonation",
			"The Hub retained the registration. Fix the impersonation configuration before invoking scion_gcp_service_account_verify.")
	}
}

func reportCreateError(resp *resource.CreateResponse, target locator, err error) {
	var apiErr *hub.APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode >= 400 && apiErr.StatusCode < 500 && apiErr.StatusCode != http.StatusRequestTimeout {
		if apiErr.StatusCode == http.StatusConflict && apiErr.Code == "conflict" {
			resp.Diagnostics.AddError("GCP registration conflicts with an existing registration",
				fmt.Sprintf("%s. Check for an existing registration in %s scope. Import it only after confirming ownership.", err, target.scope))
			return
		}
		resp.Diagnostics.AddError("Cannot create GCP registration", err.Error())
		return
	}
	resp.Diagnostics.AddError("Registration create outcome is uncertain",
		fmt.Sprintf("%s. Check for an existing registration in %s scope before applying again. Import it only after confirming ownership.", err, target.scope))
}

func (r *registrationResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state resourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	target, caller, err := r.resolveBinding(ctx, state)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read GCP registration", err.Error())
		return
	}
	item, absent, err := readCurrent(ctx, r.client, target)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read GCP registration", fmt.Sprintf("%s: %s", target, err))
		return
	}
	if absent {
		resp.State.RemoveResource(ctx)
		return
	}
	r.saveRegistration(ctx, &resp.Diagnostics, &resp.State, target, caller, item, types.ListNull(types.StringType))
}

func (*registrationResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("GCP registration does not support update", "The pinned Hub has no update endpoint. Replan to replace the registration.")
}

func (r *registrationResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state resourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	target, _, err := r.resolveBinding(ctx, state)
	if err != nil {
		resp.Diagnostics.AddError("Cannot delete GCP registration", err.Error())
		return
	}
	_, absent, err := readCurrent(ctx, r.client, target)
	if err != nil {
		resp.Diagnostics.AddError("Cannot confirm registration before delete", fmt.Sprintf("%s: %s", target, err))
		return
	}
	if absent {
		return
	}
	var result struct {
		Deleted bool `json:"deleted"`
		Impact  struct {
			ID         string `json:"serviceAccountId"`
			AgentCount int    `json:"agentCount"`
		} `json:"impact"`
	}
	// Never force removal, clear a default, or call Google IAM.
	err = request(ctx, r.client, hub.Request{Method: http.MethodDelete, Segments: target.itemRoute()}, http.StatusOK, &result)
	if err == nil && result.Deleted && result.Impact.ID == target.id {
		if result.Impact.AgentCount > 0 {
			resp.Diagnostics.AddWarning("Deleted registration is still referenced",
				fmt.Sprintf("%d agents still reference this registration. The Hub cannot use it when those agents next start.", result.Impact.AgentCount))
		}
		return
	}
	var apiErr *hub.APIError
	if errors.As(err, &apiErr) {
		switch {
		case apiErr.StatusCode == http.StatusConflict && apiErr.Code == "sa_in_use":
			resp.Diagnostics.AddError("GCP registration is in use", fmt.Sprintf("%s: %s. Remove references from dependent defaults separately before retrying.", target, err))
			return
		case apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden:
			resp.Diagnostics.AddError("Cannot delete GCP registration", fmt.Sprintf("%s: %s", target, err))
			return
		}
	}
	if err == nil {
		err = errors.New("the Hub did not confirm deletion of the requested registration")
	}
	_, absent, readErr := readCurrent(ctx, r.client, target)
	if !absent {
		detail := fmt.Sprintf("%s: %s. The provider did not retry DELETE.", target, err)
		if readErr != nil {
			detail += " Follow-up read: " + readErr.Error()
		}
		resp.Diagnostics.AddError("GCP registration deletion is not confirmed", detail)
	}
}

func (r *registrationResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	target, err := parseImportID(req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Invalid GCP registration import ID", err.Error())
		return
	}
	caller, err := readCaller(ctx, r.client, target, "")
	if err != nil {
		resp.Diagnostics.AddError("Cannot import GCP registration", err.Error())
		return
	}
	item, err := readItem(ctx, r.client, target)
	if err != nil {
		resp.Diagnostics.AddError("Cannot import GCP registration", fmt.Sprintf("%s: %s", target, err))
		return
	}
	r.saveRegistration(ctx, &resp.Diagnostics, &resp.State, target, caller, item, types.ListNull(types.StringType))
}

func (r *registrationResource) saveRegistration(ctx context.Context, diagnostics *diag.Diagnostics, state *tfsdk.State, target locator, caller string, item registration, plannedScopes types.List) {
	values, readDiagnostics := readMetadata(ctx, item)
	diagnostics.Append(readDiagnostics...)
	if diagnostics.HasError() {
		return
	}
	if configuredChange(plannedScopes, values.DefaultScopes) && !plannedScopes.IsUnknown() {
		diagnostics.AddError("Registration readback differs from the create request",
			fmt.Sprintf("Check the OAuth scopes of the existing registration and import %s if it is the intended account.", target))
		return
	}
	scopeID := types.StringNull()
	if target.scopeID != "" {
		scopeID = types.StringValue(target.scopeID)
	}
	diagnostics.Append(state.Set(ctx, &resourceModel{
		selector:            selector{ID: types.StringValue(target.id), Scope: types.StringValue(target.scope), ScopeID: scopeID},
		metadata:            values,
		AuthenticatedUserID: types.StringValue(caller),
		EndpointFingerprint: types.StringValue(r.client.EndpointFingerprint()),
	})...)
}

func (r *registrationResource) verifyEndpoint(fingerprint types.String) error {
	stored := fingerprint.ValueString()
	if stored == "" {
		return errors.New("the state has no verified Hub API endpoint; verify the original Hub and scoped registration ID, then remove the state binding and re-import the registration from that Hub")
	}
	if r.client == nil {
		return errors.New("no configured Scion Hub client")
	}
	if stored != r.client.EndpointFingerprint() {
		return errors.New("the configured Hub API endpoint does not match the endpoint recorded for this registration; restore the original endpoint before continuing")
	}
	return nil
}

func (r *registrationResource) resolveBinding(ctx context.Context, state resourceModel) (locator, string, error) {
	if err := r.verifyEndpoint(state.EndpointFingerprint); err != nil {
		return locator{}, "", err
	}
	target, err := state.locator()
	if err != nil {
		return locator{}, "", err
	}
	prior := state.AuthenticatedUserID.ValueString()
	if prior == "" {
		return locator{}, "", errors.New("the state does not identify the authenticated Hub user; check the binding and import it again")
	}
	caller, err := readCaller(ctx, r.client, target, prior)
	return target, caller, err
}
