package rbac

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewEffectiveAccessDataSource constructs scion_effective_access.
func NewEffectiveAccessDataSource() datasource.DataSource { return &effectiveAccessDataSource{} }

// NewEffectivePermissionsDataSource constructs scion_effective_permissions.
func NewEffectivePermissionsDataSource() datasource.DataSource {
	return &effectivePermissionsDataSource{}
}

// NewAuthzExplanationDataSource constructs scion_authz_explanation.
func NewAuthzExplanationDataSource() datasource.DataSource { return &authzExplanationDataSource{} }

type principalInput struct {
	Kind string `tfsdk:"principal_type"`
	ID   string `tfsdk:"principal_id"`
}

func (p principalInput) query(allowAgent bool) (url.Values, error) {
	if !validUUID(p.ID) || !(p.Kind == "user" || (allowAgent && p.Kind == "agent")) {
		return nil, errors.New("principal_id muss eine kanonische UUID sein; principal_type muss zur Route passen")
	}
	return url.Values{"principalType": {p.Kind}, "principalId": {p.ID}}, nil
}

type effectiveAccessDataSource struct{ readOnlyDataSource }

type accessBoundary struct {
	ID     string `json:"id" tfsdk:"id"`
	Name   string `json:"name" tfsdk:"name"`
	Status string `json:"status" tfsdk:"status"`
}

type accessRestriction struct {
	Kind  string `json:"kind" tfsdk:"kind"`
	Label string `json:"label" tfsdk:"label"`
}

type effectiveAccessModel struct {
	principalInput
	Scope              types.String        `tfsdk:"scope_type"`
	ActiveBindingCount types.Int64         `tfsdk:"active_binding_count"`
	Boundaries         []accessBoundary    `tfsdk:"boundaries"`
	Restrictions       []accessRestriction `tfsdk:"restrictions"`
}

func (*effectiveAccessDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_effective_access"
}

func (*effectiveAccessDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Liest den Zugriff eines Benutzers oder Agents im System-Scope. Die Route benötigt hub.audit.read und liefert keine Projektsicht.",
		Attributes: map[string]schema.Attribute{
			"principal_type": schema.StringAttribute{Required: true, Description: "user oder agent."},
			"principal_id":   schema.StringAttribute{Required: true, Description: "Kanonische Principal-UUID."},
			"scope_type":     computedString(), "active_binding_count": schema.Int64Attribute{Computed: true},
			"boundaries": schema.SetNestedAttribute{Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"id": computedString(), "name": computedString(), "status": computedString(),
			}}},
			"restrictions": schema.SetNestedAttribute{Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"kind": computedString(), "label": computedString(),
			}}},
		},
	}
}

func (d *effectiveAccessDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model effectiveAccessModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	query, err := model.principalInput.query(true)
	if err != nil {
		resp.Diagnostics.AddError("Ungültiger Principal", err.Error())
		return
	}
	var result struct {
		Scope              string              `json:"scopeType"`
		ActiveBindingCount *int64              `json:"activeBindingCount"`
		Boundaries         []accessBoundary    `json:"boundaries"`
		Restrictions       []accessRestriction `json:"restrictions"`
	}
	if err := request(ctx, d.client, hub.Request{
		Method: http.MethodGet, Segments: []string{"admin", "effective-access"}, Query: query,
	}, &result, http.StatusOK); err != nil {
		resp.Diagnostics.AddError("Effektiver Zugriff nicht lesbar", err.Error())
		return
	}
	if result.Scope != systemScope || result.ActiveBindingCount == nil || *result.ActiveBindingCount < 0 ||
		result.Boundaries == nil || result.Restrictions == nil {
		resp.Diagnostics.AddError("Effektiver Zugriff nicht lesbar", "Die Antwort enthält keine vollständige System-Sicht.")
		return
	}
	for _, boundary := range result.Boundaries {
		if !validUUID(boundary.ID) || boundary.Status != "active" {
			resp.Diagnostics.AddError("Effektiver Zugriff nicht lesbar", "Die Antwort enthält eine ungültige aktive Boundary.")
			return
		}
	}
	for _, restriction := range result.Restrictions {
		if restriction.Kind == "" || restriction.Label == "" {
			resp.Diagnostics.AddError("Effektiver Zugriff nicht lesbar", "Die Antwort enthält eine unvollständige Restriction.")
			return
		}
	}
	model.Scope, model.ActiveBindingCount = types.StringValue(result.Scope), types.Int64Value(*result.ActiveBindingCount)
	model.Boundaries, model.Restrictions = result.Boundaries, result.Restrictions
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
}

type effectivePermissionsDataSource struct{ readOnlyDataSource }

type effectivePermissionsModel struct {
	principalInput
	Project       types.String `tfsdk:"project_id"`
	Scope         types.String `tfsdk:"scope_type"`
	Status        types.String `tfsdk:"principal_status"`
	StatusGate    types.String `tfsdk:"status_gate"`
	PermissionIDs []string     `tfsdk:"permission_ids"`
	RemovedIDs    []string     `tfsdk:"removed_permission_ids"`
}

type effectivePermissionsResponse struct {
	Principal struct {
		Type   string `json:"type"`
		ID     string `json:"id"`
		Status string `json:"status"`
	} `json:"principal"`
	Scope struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"scope"`
	StatusGate *struct {
		Reason string `json:"reason"`
	} `json:"statusGate"`
	Permissions []effectivePermission `json:"permissions"`
	Removed     []effectivePermission `json:"removed"`
}

type effectivePermission struct {
	ID string `json:"id"`
}

func (*effectivePermissionsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_effective_permissions"
}

func (*effectivePermissionsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Liest effektive und durch Grenzen entfernte Berechtigungen eines Benutzers. Benötigt hub.effective_permissions und role_binding.read am Hub. Für Projektsicht benötigt der Aufrufer auch project.read.",
		Attributes: map[string]schema.Attribute{
			"principal_type": schema.StringAttribute{Required: true, Description: "Nur user."},
			"principal_id":   schema.StringAttribute{Required: true, Description: "Kanonische Benutzer-UUID."},
			"project_id":     schema.StringAttribute{Optional: true, Description: "Kanonische Projekt-UUID. Ohne Projekt gilt die System-Sicht."},
			"scope_type":     computedString(), "principal_status": computedString(), "status_gate": computedString(),
			"permission_ids": computedStrings(), "removed_permission_ids": computedStrings(),
		},
	}
}

func (d *effectivePermissionsDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model effectivePermissionsModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	query, err := model.principalInput.query(false)
	if err != nil {
		resp.Diagnostics.AddError("Ungültiger Principal", err.Error())
		return
	}
	scope := systemScope
	project := model.Project.ValueString()
	if !model.Project.IsNull() {
		if !validUUID(project) {
			resp.Diagnostics.AddError("Ungültige Projekt-UUID", "Verwenden Sie eine kanonische UUID in Kleinbuchstaben.")
			return
		}
		query.Set("projectId", project)
		scope = projectScope
	}
	var result effectivePermissionsResponse
	if err := request(ctx, d.client, hub.Request{
		Method: http.MethodGet, Segments: []string{"admin", "effective-permissions"}, Query: query,
	}, &result, http.StatusOK); err != nil {
		resp.Diagnostics.AddError("Effektive Berechtigungen nicht lesbar", fmt.Sprintf("%s. Prüfen Sie hub.effective_permissions und den Zugriff auf den Ziel-Scope.", err))
		return
	}
	if result.Principal.Type != model.Kind || result.Principal.ID != model.ID || result.Principal.Status == "" ||
		result.Scope.Type != scope || result.Scope.ID != project || result.Permissions == nil || result.Removed == nil ||
		(result.StatusGate != nil && result.StatusGate.Reason == "") {
		resp.Diagnostics.AddError("Effektive Berechtigungen nicht lesbar", "Die Antwort bestätigt Ziel, Scope oder Ergebnis nicht vollständig.")
		return
	}
	seen := make(map[string]bool)
	model.PermissionIDs, err = collectPermissionIDs(result.Permissions, seen)
	if err == nil {
		model.RemovedIDs, err = collectPermissionIDs(result.Removed, seen)
	}
	if err != nil {
		resp.Diagnostics.AddError("Effektive Berechtigungen nicht lesbar", err.Error())
		return
	}
	model.Scope, model.Status = types.StringValue(scope), types.StringValue(result.Principal.Status)
	if result.StatusGate != nil {
		model.StatusGate = types.StringValue(result.StatusGate.Reason)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
}

func collectPermissionIDs(items []effectivePermission, seen map[string]bool) ([]string, error) {
	ids := make([]string, 0, len(items))
	for _, entry := range items {
		if !permissionID.MatchString(entry.ID) || seen[entry.ID] {
			return nil, errors.New("der Hub lieferte eine ungültige oder mehrdeutige effektive Permission-ID")
		}
		seen[entry.ID] = true
		ids = append(ids, entry.ID)
	}
	return ids, nil
}

type authzExplanationDataSource struct{ readOnlyDataSource }

type authzExplanationModel struct {
	Type       string       `tfsdk:"resource_type"`
	ID         types.String `tfsdk:"resource_id"`
	Project    types.String `tfsdk:"project_id"`
	Action     string       `tfsdk:"action"`
	Permission types.String `tfsdk:"permission"`
	Principal  types.String `tfsdk:"principal_id"`
	Kind       types.String `tfsdk:"principal_kind"`
	Allowed    types.Bool   `tfsdk:"allowed"`
	Reason     types.String `tfsdk:"reason"`
	TraceSteps []string     `tfsdk:"trace_steps"`
}

type explanationRequest struct {
	Resource struct {
		Type      string `json:"type"`
		ID        string `json:"id"`
		ProjectID string `json:"projectId,omitempty"`
	} `json:"resource"`
	Action        string `json:"action"`
	Permission    string `json:"permission,omitempty"`
	PrincipalID   string `json:"principalId,omitempty"`
	PrincipalKind string `json:"principalKind,omitempty"`
}

func (m authzExplanationModel) explanationRequest() (explanationRequest, error) {
	var body explanationRequest
	if strings.TrimSpace(m.Type) == "" || strings.TrimSpace(m.Action) == "" {
		return body, errors.New("resource_type und action dürfen nicht leer sein")
	}
	if !m.Project.IsNull() && !validUUID(m.Project.ValueString()) {
		return body, errors.New("project_id muss eine kanonische Projekt-UUID sein")
	}
	if !m.Permission.IsNull() && !permissionID.MatchString(m.Permission.ValueString()) {
		return body, errors.New("permission muss eine kanonische Permission-ID sein")
	}
	if m.Principal.IsNull() != m.Kind.IsNull() || (!m.Principal.IsNull() &&
		(!validUUID(m.Principal.ValueString()) || (m.Kind.ValueString() != "user" && m.Kind.ValueString() != "agent"))) {
		return body, errors.New("principal_id und principal_kind müssen zusammen auf eine kanonische UUID und user oder agent gesetzt werden")
	}
	body.Resource.Type, body.Resource.ID, body.Resource.ProjectID = m.Type, m.ID.ValueString(), m.Project.ValueString()
	body.Action, body.Permission = m.Action, m.Permission.ValueString()
	body.PrincipalID, body.PrincipalKind = m.Principal.ValueString(), m.Kind.ValueString()
	return body, nil
}

func (*authzExplanationDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_authz_explanation"
}

func (*authzExplanationDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Erklärt eine einzelne Autorisierungsentscheidung. POST /authz/explain berechnet sie ohne RBAC-Mutation. Ohne Principal gilt das aktuelle Credential mit seiner Berechtigungsgrenze. Ein fremder Principal erfordert hub.audit.read und ein dafür zugelassenes Credential. Das Ergebnis ersetzt keine Autorisierung der tatsächlichen Operation.",
		Attributes: map[string]schema.Attribute{
			"resource_type": schema.StringAttribute{Required: true}, "action": schema.StringAttribute{Required: true},
			"resource_id": schema.StringAttribute{Optional: true}, "project_id": schema.StringAttribute{Optional: true},
			"permission": schema.StringAttribute{Optional: true}, "principal_id": schema.StringAttribute{Optional: true},
			"principal_kind": schema.StringAttribute{Optional: true},
			"allowed":        computedBool(), "reason": computedString(),
			"trace_steps": schema.ListAttribute{Computed: true, ElementType: types.StringType, Description: "Geordnete Bezeichner der Entscheidungsschritte ohne Rohdetails."},
		},
	}
}

func (d *authzExplanationDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model authzExplanationModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body, err := model.explanationRequest()
	if err != nil {
		resp.Diagnostics.AddError("Ungültiges Ziel für die Rechteerklärung", err.Error())
		return
	}
	var result struct {
		Allowed *bool   `json:"allowed"`
		Reason  *string `json:"reason"`
		Trace   []struct {
			Step string `json:"step"`
		} `json:"trace"`
	}
	if err := request(ctx, d.client, hub.Request{
		Method: http.MethodPost, Segments: []string{"authz", "explain"}, Body: body,
	}, &result, http.StatusOK); err != nil {
		resp.Diagnostics.AddError("Rechteerklärung nicht lesbar", err.Error())
		return
	}
	if result.Allowed == nil || result.Reason == nil {
		resp.Diagnostics.AddError("Rechteerklärung nicht lesbar", "Die Antwort enthält keine vollständige Entscheidung.")
		return
	}
	model.TraceSteps = make([]string, 0, len(result.Trace))
	for _, step := range result.Trace {
		if step.Step == "" {
			resp.Diagnostics.AddError("Rechteerklärung nicht lesbar", "Die Antwort enthält einen ungültigen Entscheidungsschritt.")
			return
		}
		model.TraceSteps = append(model.TraceSteps, step.Step)
	}
	model.Allowed, model.Reason = types.BoolValue(*result.Allowed), types.StringValue(*result.Reason)
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
}
