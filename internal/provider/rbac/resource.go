package rbac

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewRoleResource constructs scion_role.
func NewRoleResource() resource.Resource { return &roleResource{} }

type roleResource struct{ clientConfig }

var (
	_ resource.ResourceWithConfigure      = (*roleResource)(nil)
	_ resource.ResourceWithImportState    = (*roleResource)(nil)
	_ resource.ResourceWithValidateConfig = (*roleResource)(nil)
)

type roleOwner struct {
	Hub       types.String `tfsdk:"hub_fingerprint"`
	Principal types.String `tfsdk:"principal_fingerprint"`
}

type roleState struct {
	roleOwner
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	Description types.String `tfsdk:"description"`
	Scope       types.String `tfsdk:"scope_type"`
	Permissions types.Set    `tfsdk:"permissions"`
}

func (s roleState) definition(ctx context.Context, diagnostics *diag.Diagnostics) roleDefinition {
	permissions := []string{}
	if !s.Permissions.IsNull() {
		diagnostics.Append(s.Permissions.ElementsAs(ctx, &permissions, false)...)
	}
	slices.Sort(permissions)
	d := roleDefinition{s.Name.ValueString(), s.Description.ValueString(), permissions}
	if err := d.validate(); err != nil {
		diagnostics.AddError("Ungültige Rollendefinition", err.Error())
	}
	return d
}

func materializeRole(ctx context.Context, id string, d roleDefinition, owner roleOwner, diagnostics *diag.Diagnostics) roleState {
	permissions, diagnosticsSet := types.SetValueFrom(ctx, types.StringType, d.Permissions)
	diagnostics.Append(diagnosticsSet...)
	return roleState{
		roleOwner: owner, ID: types.StringValue(id), Scope: types.StringValue(projectScope),
		Name: types.StringValue(d.Name), Description: types.StringValue(d.Description), Permissions: permissions,
	}
}

func (*roleResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_role"
}

func (*roleResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	stable := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	resp.Schema = schema.Schema{
		Description: "Verwaltet eine benutzerdefinierte Rollendefinition mit scopeType=project im Hub. Sie bindet keine Principals. Systemrollen bleiben lesend: System-Create und -Update können die hub-members-Bindung ändern. Der Hub bietet keine Revisionsvorbedingung. Verwenden Sie genau einen Writer je Rollendefinition.",
		Attributes: map[string]schema.Attribute{
			"id":                    schema.StringAttribute{Computed: true, PlanModifiers: stable, Description: "Kanonische Hub-UUID der Rollendefinition. Import per UUID."},
			"scope_type":            schema.StringAttribute{Computed: true, PlanModifiers: stable, Description: "Immer project. Die Definition gehört dem Hub und keinem einzelnen Projekt."},
			"hub_fingerprint":       schema.StringAttribute{Computed: true, PlanModifiers: stable},
			"principal_fingerprint": schema.StringAttribute{Computed: true, PlanModifiers: stable},
			"name":                  schema.StringAttribute{Required: true, Description: "Eindeutiger Name innerhalb des Scopes project."},
			"description":           schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("")},
			"permissions":           schema.SetAttribute{Required: true, ElementType: types.StringType, Description: "Kanonische, delegierbare Permission-IDs. Eine leere Menge ist zulässig."},
		},
	}
}

func (r *roleResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.configure(req.ProviderData, &resp.Diagnostics)
}

func (*roleResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config roleState
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() || config.Name.IsUnknown() || config.Name.IsNull() || config.Permissions.IsUnknown() {
		return
	}
	for _, permission := range config.Permissions.Elements() {
		if permission.IsUnknown() {
			return
		}
	}
	config.definition(ctx, &resp.Diagnostics)
}

func (r *roleResource) verifyOwner(ctx context.Context, prior *roleOwner) (roleOwner, error) {
	if r.client == nil {
		return roleOwner{}, errors.New("der Scion Hub ist nicht konfiguriert")
	}
	owner := roleOwner{Hub: types.StringValue(r.client.EndpointFingerprint())}
	if prior != nil && !owner.Hub.Equal(prior.Hub) {
		return roleOwner{}, errors.New("der konfigurierte Hub stimmt nicht mit dem Hub im State überein")
	}
	var caller struct {
		ID         string `json:"id"`
		Kind       string `json:"principalKind"`
		Credential string `json:"credentialKind"`
		Scope      string `json:"credentialScope"`
	}
	if err := request(ctx, r.client, hub.Request{
		Method: http.MethodGet, Segments: []string{"auth", "me"},
	}, &caller, http.StatusOK); err != nil {
		return roleOwner{}, err
	}
	user := validUUID(caller.ID) && caller.Kind == "user" &&
		(caller.Credential == "interactive" || caller.Credential == "uat")
	if !user || caller.Scope != "hub" {
		return roleOwner{}, errors.New("die Rollenverwaltung benötigt einen identifizierbaren Hub-Benutzer mit Hub-Credential")
	}
	hash := sha256.Sum256([]byte(caller.Kind + ":" + caller.ID))
	owner.Principal = types.StringValue(fmt.Sprintf("%x", hash))
	if prior != nil && !owner.Principal.Equal(prior.Principal) {
		return roleOwner{}, errors.New("der authentifizierte Principal stimmt nicht mit dem Principal im State überein")
	}
	return owner, nil
}

func (r *roleResource) readRole(ctx context.Context, id string) (roleDefinition, bool, error) {
	items, err := listRoles(ctx, r.client)
	if err != nil {
		return roleDefinition{}, false, err
	}
	for _, item := range items {
		if item.ID == id {
			if _, err := item.managed(id); err != nil {
				return roleDefinition{}, false, err
			}
			d, err := getManagedRole(ctx, r.client, id)
			return d, false, err
		}
	}
	// The catalog is Hub-authorized and only hides non-membership roles
	// (the seeded project-visitor at the pin). A managed role cannot turn
	// into a non-membership role via any pinned role definition write.
	return roleDefinition{}, true, nil
}

func (r *roleResource) readPrior(ctx context.Context, state roleState) (roleDefinition, bool, error) {
	if !validUUID(state.ID.ValueString()) || state.Scope.ValueString() != projectScope {
		return roleDefinition{}, false, errors.New("State enthält keine kanonische UUID einer Projektrollendefinition")
	}
	if _, err := r.verifyOwner(ctx, &state.roleOwner); err != nil {
		return roleDefinition{}, false, err
	}
	return r.readRole(ctx, state.ID.ValueString())
}

func (r *roleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state roleState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	role, absent, err := r.readPrior(ctx, state)
	switch {
	case err != nil:
		resp.Diagnostics.AddError("Rolle konnte nicht aktualisiert werden; State bleibt erhalten", err.Error())
	case absent:
		resp.State.RemoveResource(ctx)
	default:
		resp.Diagnostics.Append(resp.State.Set(ctx, materializeRole(ctx, state.ID.ValueString(), role, state.roleOwner, &resp.Diagnostics))...)
	}
}

func (r *roleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !validUUID(req.ID) {
		resp.Diagnostics.AddError("Ungültige Rollen-Import-ID", "Verwenden Sie die kanonische UUID der Rollendefinition in Kleinbuchstaben.")
		return
	}
	owner, err := r.verifyOwner(ctx, nil)
	if err != nil {
		resp.Diagnostics.AddError("Rollen-Import nicht möglich", err.Error())
		return
	}
	d, absent, err := r.readRole(ctx, req.ID)
	if err != nil || absent {
		if absent {
			err = errors.New("der autorisierte Rollenkatalog enthält die angegebene UUID nicht")
		}
		resp.Diagnostics.AddError("Rollen-Import nicht möglich", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, materializeRole(ctx, req.ID, d, owner, &resp.Diagnostics))...)
}

func namedProjectRole(items []remoteRole, name string) (remoteRole, bool) {
	for _, item := range items {
		if item.Scope == projectScope && item.Name == name {
			return item, true
		}
	}
	return remoteRole{}, false
}

func (r *roleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan roleState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	d := plan.definition(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	owner, err := r.verifyOwner(ctx, nil)
	if err != nil {
		resp.Diagnostics.AddError("Rolle kann nicht angelegt werden", err.Error())
		return
	}
	items, err := listRoles(ctx, r.client)
	if err != nil {
		resp.Diagnostics.AddError("Rolle kann nicht angelegt werden", err.Error())
		return
	}
	if existing, found := namedProjectRole(items, d.Name); found {
		resp.Diagnostics.AddError("Rollenname ist bereits belegt", fmt.Sprintf("Prüfen Sie Rolle %s und importieren Sie sie nur bei bestätigtem Eigentum.", existing.ID))
		return
	}
	body := struct {
		roleDefinition
		Scope string `json:"scopeType"`
	}{d, projectScope}
	var item remoteRole
	err = request(ctx, r.client, hub.Request{
		Method: http.MethodPost, Segments: []string{"admin", "roles"}, Body: body,
	}, &item, http.StatusCreated)
	if err == nil {
		err = checkRoleWrite(item, item.ID, d)
	}
	if err != nil {
		resp.Diagnostics.AddError("Rollenanlage fehlgeschlagen oder nicht bestätigt", r.createFailure(ctx, d, err))
		return
	}
	readback, err := getManagedRole(ctx, r.client, item.ID)
	if err != nil || !d.equal(readback) {
		detail := fmt.Sprintf("Der Hub meldete die Anlage von %s. Prüfen Sie die Rolle und den Import vor einer erneuten Anlage.", item.ID)
		if err != nil {
			detail += " " + err.Error()
		}
		resp.Diagnostics.AddError("Readback der angelegten Rolle nicht bestätigt", detail)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, materializeRole(ctx, item.ID, readback, owner, &resp.Diagnostics))...)
}

func (r *roleResource) createFailure(ctx context.Context, d roleDefinition, cause error) string {
	var apiError *hub.APIError
	if errors.As(cause, &apiError) && apiError.StatusCode >= 400 && apiError.StatusCode < 500 && apiError.StatusCode != http.StatusConflict {
		return cause.Error()
	}
	items, err := listRoles(ctx, r.client)
	if err != nil {
		return fmt.Sprintf("%s. Kandidatensuche fehlgeschlagen: %s. Prüfen Sie den Hub vor einer erneuten Anlage.", cause, err)
	}
	if candidate, found := namedProjectRole(items, d.Name); found {
		return fmt.Sprintf("%s. Mögliche Import-UUID: %s. Prüfen Sie Definition und Eigentum vor einem Import.", cause, candidate.ID)
	}
	return fmt.Sprintf("%s. Kein Kandidat sichtbar. Prüfen Sie den Hub vor einer erneuten Anlage.", cause)
}

func checkRoleWrite(item remoteRole, id string, desired roleDefinition) error {
	d, err := item.managed(id)
	if err != nil {
		return err
	}
	if !d.equal(desired) {
		return errors.New("die Antwort bestätigt die geplante Rollendefinition nicht")
	}
	return nil
}

func (r *roleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var state, plan roleState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	prior, desired := state.definition(ctx, &resp.Diagnostics), plan.definition(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	before, absent, err := r.readPrior(ctx, state)
	if err != nil || absent || !prior.equal(before) {
		if err == nil {
			err = errors.New("die Rolle fehlt oder wurde seit dem Plan geändert; aktualisieren Sie den State und erstellen Sie einen neuen Plan")
		}
		resp.Diagnostics.AddError("Rollenänderung nicht möglich", err.Error())
		return
	}
	id := state.ID.ValueString()
	if !before.equal(desired) {
		var item remoteRole
		err = request(ctx, r.client, hub.Request{
			Method: http.MethodPut, Segments: []string{"admin", "roles", id}, Body: desired,
		}, &item, http.StatusOK)
		if err == nil {
			err = checkRoleWrite(item, id, desired)
		}
		if err == nil {
			before, err = getManagedRole(ctx, r.client, id)
		}
		if err != nil || !desired.equal(before) {
			if err == nil {
				err = errors.New("der Readback bestätigt die geplante Rollendefinition nicht")
			}
			resp.Diagnostics.AddError("Rollenänderung nicht bestätigt; aktualisieren Sie den State vor einem neuen Plan", err.Error())
			return
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, materializeRole(ctx, id, before, state.roleOwner, &resp.Diagnostics))...)
}

func (r *roleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state roleState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	prior := state.definition(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	before, absent, err := r.readPrior(ctx, state)
	if absent {
		return
	}
	if err == nil && !prior.equal(before) {
		err = errors.New("die Rolle wurde seit dem Plan geändert; aktualisieren Sie den State und erstellen Sie einen neuen Plan")
	}
	if err == nil {
		err = request(ctx, r.client, hub.Request{
			Method: http.MethodDelete, Segments: []string{"admin", "roles", state.ID.ValueString()},
		}, nil, http.StatusNoContent)
	}
	if err != nil {
		resp.Diagnostics.AddError("Rollenlöschung nicht bestätigt; State bleibt erhalten", err.Error())
	}
}
