package githubproject

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewInstallationResource returns the project GitHub installation binding resource.
func NewInstallationResource() resource.Resource { return &installationResource{} }

type installationResource struct{ scopedResource }

var (
	_ resource.ResourceWithConfigure   = (*installationResource)(nil)
	_ resource.ResourceWithImportState = (*installationResource)(nil)
)

type installationState struct {
	singleton
	InstallationID types.Int64  `tfsdk:"installation_id"`
	Authorized     types.Bool   `tfsdk:"authorized"`
	Verified       types.Bool   `tfsdk:"verified"`
	WriteAllowed   types.Bool   `tfsdk:"write_allowed"`
	ErrorCode      types.String `tfsdk:"error_code"`
}

type association struct {
	InstallationID json.RawMessage `json:"installation_id"`
	Authorized     *bool           `json:"authorized"`
	Verified       *bool           `json:"verified"`
	WriteAllowed   *bool           `json:"write_allowed"`
	ErrorCode      string          `json:"error_code"`
}

func (r installationResource) read(ctx context.Context, project string) (installationState, *bindingRights, error) {
	view, err := r.github(ctx, project)
	if err != nil {
		return installationState{}, nil, err
	}
	state := installationState{singleton: r.projectState(project)}
	a := view.Association
	var id *int64
	if a == nil || json.Unmarshal(a.InstallationID, &id) != nil ||
		a.Authorized == nil || a.Verified == nil || a.WriteAllowed == nil ||
		(id != nil && *id <= 0) || (id == nil && (*a.Authorized || *a.WriteAllowed)) {
		return state, nil, errors.New("the Hub did not return a complete GitHub installation association")
	}
	state.InstallationID = types.Int64PointerValue(id)
	state.Authorized = types.BoolPointerValue(a.Authorized)
	state.Verified = types.BoolPointerValue(a.Verified)
	state.WriteAllowed = types.BoolPointerValue(a.WriteAllowed)
	state.ErrorCode = stringOrNull(a.ErrorCode)
	return state, view.Can, nil
}

func (*installationResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_github_installation"
}

func (*installationResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = singletonSchema("Manages one project's GitHub App installation binding, not the GitHub installation. " +
		"Import an existing automatic or explicit association with the project UUID. " +
		"Binding requires a user identity, project.update and hub.github_app.update. A User Access Token must be Hub-scoped. " +
		"The Hub does not offer a binding CAS; use one writer per project.")
	a := resp.Schema.Attributes
	a["installation_id"] = schema.Int64Attribute{
		Required: true, Validators: []validator.Int64{positiveInstallationID{}}, Description: "Positive GitHub App installation ID.",
	}
	a["authorized"] = schema.BoolAttribute{Computed: true, Description: "Whether the Hub currently authorizes the stored association."}
	a["verified"] = schema.BoolAttribute{Computed: true}
	a["write_allowed"] = schema.BoolAttribute{Computed: true}
	a["error_code"] = schema.StringAttribute{Computed: true}
}

type positiveInstallationID struct{}

func (positiveInstallationID) Description(context.Context) string {
	return "The installation ID must be a positive integer."
}

func (v positiveInstallationID) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v positiveInstallationID) ValidateInt64(ctx context.Context, req validator.Int64Request, resp *validator.Int64Response) {
	if !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() && req.ConfigValue.ValueInt64() <= 0 {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid installation ID", v.Description(ctx))
	}
}

func (r *installationResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan installationState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	caller, ok := r.initializeCreationScope(ctx, req.Plan, resp.Private, &resp.Diagnostics)
	if !ok {
		return
	}
	defer LockProjectWrites(plan.ProjectID.ValueString())()
	current, rights, err := r.read(ctx, plan.ProjectID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Cannot check project GitHub binding", err.Error())
		return
	}
	if !current.InstallationID.IsNull() {
		resp.Diagnostics.AddError("Import required", fmt.Sprintf(
			"Project %s already has GitHub installation %d. Import with the project UUID before managing the binding.",
			plan.ProjectID.ValueString(), current.InstallationID.ValueInt64()))
		return
	}
	if state, ok := r.bind(ctx, plan, caller, rights, &resp.Diagnostics); ok {
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	}
}

func (r *installationResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior installationState
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if _, ok := r.verifyScope(ctx, req.Private, &resp.Diagnostics); !ok {
		return
	}
	current, _, err := r.read(ctx, prior.ProjectID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Cannot read project GitHub binding", err.Error())
		return
	}
	if current.InstallationID.IsNull() {
		resp.State.RemoveResource(ctx)
		return
	}
	if checkBindingOwner(prior, current, &resp.Diagnostics) {
		resp.Diagnostics.Append(resp.State.Set(ctx, &current)...)
	}
}

func (r *installationResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, prior installationState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	caller, ok := r.verifyScope(ctx, req.Private, &resp.Diagnostics)
	if !ok {
		return
	}
	defer LockProjectWrites(prior.ProjectID.ValueString())()
	current, rights, err := r.read(ctx, prior.ProjectID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Cannot check project GitHub binding", err.Error())
		return
	}
	if checkBindingOwner(prior, current, &resp.Diagnostics) {
		if state, ok := r.bind(ctx, plan, caller, rights, &resp.Diagnostics); ok {
			resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
		}
	}
}

func checkBindingOwner(prior, current installationState, diagnostics *diag.Diagnostics) bool {
	if current.InstallationID.Equal(prior.InstallationID) {
		return true
	}
	diagnostics.AddError("Project GitHub binding changed", "The Hub no longer reports the installation ID in state. Review the project association before managing it.")
	return false
}

type bindingRights struct {
	Bind     *bool `json:"bind"`
	Unbind   *bool `json:"unbind"`
	Discover *bool `json:"discover"`
}

func checkBindingAccess(caller hubCaller, rights *bindingRights) error {
	if caller.Kind != "user" {
		return errors.New("binding requires a user identity")
	}
	switch caller.CredentialKind {
	case "uat":
		if caller.CredentialScope != "hub" {
			return errors.New("binding requires a Hub-scoped User Access Token; a project-scoped token cannot carry Hub permissions")
		}
	case "interactive", "dev":
	default:
		return errors.New("use a user session or a Hub-scoped User Access Token to bind the installation")
	}
	// In the GitHub read model, unbind and discover advertise the two
	// independent permissions required by bind. The PUT rechecks both.
	if rights == nil || rights.Bind == nil || rights.Unbind == nil || rights.Discover == nil {
		return errors.New("the Hub did not report the project and Hub permissions for binding")
	}
	if !*rights.Unbind {
		return errors.New("missing project.update for this project")
	}
	if !*rights.Discover {
		return errors.New("missing hub.github_app.update")
	}
	if !*rights.Bind {
		return errors.New("the Hub does not permit this caller to bind the installation")
	}
	return nil
}

func (r installationResource) bind(ctx context.Context, plan installationState, caller hubCaller, rights *bindingRights, diagnostics *diag.Diagnostics) (installationState, bool) {
	id, project := plan.InstallationID.ValueInt64(), plan.ProjectID.ValueString()
	if id <= 0 {
		diagnostics.AddAttributeError(path.Root("installation_id"), "Invalid installation ID", positiveInstallationID{}.Description(ctx))
		return installationState{}, false
	}
	if err := checkBindingAccess(caller, rights); err != nil {
		diagnostics.AddError("Cannot bind GitHub installation", err.Error())
		return installationState{}, false
	}
	request := struct {
		InstallationID int64 `json:"installation_id"`
	}{InstallationID: id}
	var result struct {
		ProjectID      string `json:"project_id"`
		InstallationID int64  `json:"installation_id"`
		Status         string `json:"status"`
	}
	err := r.call(ctx, project, "github-installation", http.MethodPut, nil, request, &result, http.StatusOK)
	if err != nil {
		detail := err.Error()
		if api := (*hub.APIError)(nil); errors.As(err, &api) && api.StatusCode == http.StatusForbidden {
			detail += ". Binding requires a user identity, project.update and hub.github_app.update. A Hub-scoped User Access Token can carry Hub permissions; a project-scoped token cannot."
		} else {
			detail += ". If the binding was saved, import it using the project UUID."
		}
		diagnostics.AddError("Cannot bind GitHub installation", detail)
		return installationState{}, false
	}
	if result.ProjectID != project || result.InstallationID != id || result.Status != "associated" {
		diagnostics.AddError("Unexpected GitHub binding response", "Check the saved association. If it was saved, import with the project UUID.")
		return installationState{}, false
	}
	current, _, err := r.read(ctx, project)
	if err != nil {
		// The PUT confirmed the saved association. Keep its identity, but
		// do not invent the observations that the read could not verify.
		diagnostics.AddError("Cannot verify saved GitHub binding", err.Error()+". The write confirmed the binding; review it before retrying.")
		return installationState{singleton: r.projectState(project), InstallationID: plan.InstallationID}, true
	}
	return current, checkBindingOwner(plan, current, diagnostics)
}

func (r *installationResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var prior installationState
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if _, ok := r.verifyScope(ctx, req.Private, &resp.Diagnostics); !ok {
		return
	}
	project := prior.ProjectID.ValueString()
	defer LockProjectWrites(project)()
	current, _, err := r.read(ctx, project)
	if err != nil {
		resp.Diagnostics.AddError("Cannot check project GitHub binding before unbinding", err.Error())
		return
	}
	if current.InstallationID.IsNull() || !checkBindingOwner(prior, current, &resp.Diagnostics) {
		return
	}
	if err := r.call(ctx, project, "github-installation", http.MethodDelete, nil, nil, nil, http.StatusNoContent); err != nil {
		resp.Diagnostics.AddError("Cannot unbind GitHub installation", err.Error())
	}
}

func (r *installationResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !validateImport(req.ID, &resp.Diagnostics) {
		return
	}
	if _, ok := r.initializeScope(ctx, resp.Private, &resp.Diagnostics); !ok {
		return
	}
	state, _, err := r.read(ctx, req.ID)
	switch {
	case err != nil:
		resp.Diagnostics.AddError("Cannot import project GitHub binding", err.Error())
	case state.InstallationID.IsNull():
		resp.Diagnostics.AddError("Cannot import project GitHub binding", "The project has no stored GitHub installation association.")
	default:
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	}
}
