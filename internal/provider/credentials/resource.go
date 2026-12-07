package credentials

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewEnvVarResource returns the resource for a single non-secret variable.
func NewEnvVarResource() resource.Resource { return &itemResource{collection: envCollection} }

// NewSecretResource returns the resource for a single write-only secret.
func NewSecretResource() resource.Resource { return &itemResource{collection: secretCollection} }

type itemResource struct {
	client     *hub.Client
	collection string
}

var (
	_ resource.ResourceWithConfigure   = (*itemResource)(nil)
	_ resource.ResourceWithImportState = (*itemResource)(nil)
)

type commonModel struct {
	Scope              types.String `tfsdk:"scope"`
	ScopeID            types.String `tfsdk:"scope_id"`
	Key                types.String `tfsdk:"key"`
	ID                 types.String `tfsdk:"id"`
	RemoteID           types.String `tfsdk:"remote_id"`
	RemoteScopeID      types.String `tfsdk:"remote_scope_id"`
	Endpoint           types.String `tfsdk:"endpoint_fingerprint"`
	Principal          types.String `tfsdk:"principal_id"`
	Updated            types.String `tfsdk:"remote_updated"`
	LocalSecretStorage types.Bool   `tfsdk:"local_secret_storage"`
	Description        types.String `tfsdk:"description"`
	InjectionMode      types.String `tfsdk:"injection_mode"`
	AllowProgeny       types.Bool   `tfsdk:"allow_progeny"`
}

type envModel struct {
	commonModel
	Value types.String `tfsdk:"value"`
}

type secretModel struct {
	commonModel
	Type          types.String `tfsdk:"type"`
	Target        types.String `tfsdk:"target"`
	ValueWO       types.String `tfsdk:"value_wo"`
	Signal        types.Int64  `tfsdk:"value_wo_version"`
	RemoteVersion types.Int64  `tfsdk:"remote_version"`
	ValueDrift    types.String `tfsdk:"value_drift"`
}

// A credential holds the common identity and exactly one resource model.
type credential struct {
	common *commonModel
	env    *envModel
	secret *secretModel
}

func (r *itemResource) model() credential {
	if r.collection == envCollection {
		model := &envModel{}
		return credential{common: &model.commonModel, env: model}
	}
	model := &secretModel{}
	return credential{common: &model.commonModel, secret: model}
}

func (m credential) terraformModel() any {
	if m.env != nil {
		return m.env
	}
	return m.secret
}

func (r *itemResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	name := "secret"
	if r.collection == envCollection {
		name = "env_var"
	}
	resp.TypeName = req.ProviderTypeName + "_" + name
}

func (r *itemResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	attributes := map[string]schema.Attribute{
		"scope":                schema.StringAttribute{Required: true, PlanModifiers: replace, Description: "One of hub, user, project, or broker."},
		"scope_id":             schema.StringAttribute{Optional: true, PlanModifiers: replace, Description: "A canonical scope UUID; omit for hub. For user, use the authenticated user's UUID."},
		"key":                  schema.StringAttribute{Required: true, PlanModifiers: replace, Description: "Exact key. Hub and user keys cannot contain slashes."},
		"id":                   schema.StringAttribute{Computed: true, Description: "Scope-qualified ID with one percent-encoded key segment."},
		"remote_id":            schema.StringAttribute{Computed: true, Description: "Hub record UUID."},
		"remote_scope_id":      schema.StringAttribute{Computed: true, Description: "Scope identifier returned by the Hub."},
		"endpoint_fingerprint": schema.StringAttribute{Computed: true, Description: "Non-secret fingerprint for the Hub API base URL."},
		"principal_id":         schema.StringAttribute{Computed: true, Description: "Authenticated local Hub user bound to this resource."},
		"remote_updated":       schema.StringAttribute{Computed: true, Description: "Last record update reported by the Hub."},
		"local_secret_storage": schema.BoolAttribute{Optional: true, Description: "Set true before managing writes. Confirms the Hub uses local secret storage. External secret backends are unsupported."},
		"description":          schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString(""), Description: "Non-secret description."},
		"injection_mode":       schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("as_needed"), Description: "Either always or as_needed."},
		"allow_progeny":        schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(false), Description: "Permit access by progeny agents; available in user scope only."},
	}
	description := "Manages one Hub secret without reading or persisting its value."
	if r.collection == envCollection {
		description = "Manages one non-secret Hub environment variable. Use scion_secret for sensitive values."
		attributes["value"] = schema.StringAttribute{Required: true, Description: "Non-secret value, stored in the Terraform plan and state."}
	} else {
		value, version := WriteOnlyAttributes("A secret value supplied at apply time.",
			"Positive, strictly increasing value-write signal. Leave unset at import until you intend to write a new value.")
		attributes["value_wo"], attributes["value_wo_version"] = value, version
		attributes["type"] = schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("environment"), Description: "One of environment, file, or on_demand."}
		attributes["target"] = schema.StringAttribute{Optional: true, Computed: true, Description: "Projection target. Defaults to the key for environment secrets. Omit for on_demand."}
		attributes["remote_version"] = schema.Int64Attribute{Computed: true, Description: "Hub record version, when available. It can change for metadata updates and is not a value version."}
		attributes["value_drift"] = schema.StringAttribute{Computed: true, Description: "Always unknown. Metadata cannot prove value equality."}
	}
	resp.Schema = schema.Schema{Description: description, Attributes: attributes}
}

func (r *itemResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*hub.Client)
	if !ok || client == nil {
		resp.Diagnostics.AddError("Unexpected Scion provider configuration", "Credential resources require a configured Hub client.")
		return
	}
	r.client = client
}

func (r *itemResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	plan := r.model()
	resp.Diagnostics.Append(req.Plan.Get(ctx, plan.terraformModel())...)
	if resp.Diagnostics.HasError() || !plan.validWrite(true, &resp.Diagnostics) {
		return
	}
	a, exists := r.inspect(ctx, plan, true, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if exists {
		resp.Diagnostics.AddError("Credential already exists", "Import the existing record before managing it.")
		return
	}
	if plan.secret != nil {
		item, err := readItem(ctx, r.client, a, envCollection)
		if err != nil {
			resp.Diagnostics.AddError("Cannot check for a same-key variable", err.Error())
			return
		}
		if item != nil {
			resp.Diagnostics.AddError("Cannot create secret with a same-key variable", "Resolve the existing Env record before creating a separate secret under this key.")
			return
		}
	}
	if r.write(ctx, a, plan, req.Config, true, nil, &resp.Diagnostics) {
		resp.Diagnostics.Append(resp.State.Set(ctx, plan.terraformModel())...)
	}
}

func (r *itemResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	state := r.model()
	resp.Diagnostics.Append(req.State.Get(ctx, state.terraformModel())...)
	if resp.Diagnostics.HasError() {
		return
	}
	_, exists := r.inspect(ctx, state, false, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if !exists {
		resp.State.RemoveResource(ctx)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state.terraformModel())...)
}

func (r *itemResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	prior, plan, current := r.model(), r.model(), r.model()
	resp.Diagnostics.Append(req.State.Get(ctx, prior.terraformModel())...)
	resp.Diagnostics.Append(req.State.Get(ctx, current.terraformModel())...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, plan.terraformModel())...)
	if resp.Diagnostics.HasError() || !plan.validWrite(false, &resp.Diagnostics) {
		return
	}
	a, exists := r.inspect(ctx, current, true, &resp.Diagnostics)
	if resp.Diagnostics.HasError() || !unchanged(prior, current, exists, &resp.Diagnostics) {
		return
	}
	plan.bind(current)
	if r.write(ctx, a, plan, req.Config, false, &current, &resp.Diagnostics) {
		resp.Diagnostics.Append(resp.State.Set(ctx, plan.terraformModel())...)
	}
}

func (r *itemResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	prior, current := r.model(), r.model()
	resp.Diagnostics.Append(req.State.Get(ctx, prior.terraformModel())...)
	resp.Diagnostics.Append(req.State.Get(ctx, current.terraformModel())...)
	if resp.Diagnostics.HasError() || !prior.common.checkLocal(&resp.Diagnostics) {
		return
	}
	a, exists := r.inspect(ctx, current, true, &resp.Diagnostics)
	if resp.Diagnostics.HasError() || !exists {
		return
	}
	if !unchanged(prior, current, true, &resp.Diagnostics) ||
		!r.checkEnvCollision(ctx, a, current.common.RemoteScopeID.ValueString(), &resp.Diagnostics) {
		return
	}
	response, err := r.client.Do(ctx, a.request(http.MethodDelete, r.collection, true), nil)
	if err != nil || response.StatusCode != http.StatusNoContent {
		resp.Diagnostics.AddError("Cannot delete the Scion credential", RequestFailure(response.StatusCode, err)+" Verify the record before retrying.")
	}
}

func (r *itemResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	a, err := importAddress(req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Invalid credential import ID", err.Error())
		return
	}
	state := r.model()
	state.common.Scope = types.StringValue(a.scope)
	state.common.Key = types.StringValue(a.key)
	if a.scopeID != "" {
		state.common.ScopeID = types.StringValue(a.scopeID)
	}
	_, exists := r.inspect(ctx, state, false, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if !exists {
		resp.Diagnostics.AddError("Credential not found", "The specified key does not identify a readable record in this scope.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state.terraformModel())...)
}

func (r *itemResource) inspect(ctx context.Context, model credential, write bool, diagnostics *diag.Diagnostics) (address, bool) {
	m := model.common
	a := address{scope: m.Scope.ValueString(), scopeID: m.ScopeID.ValueString(), key: m.Key.ValueString()}
	if err := a.validate(true); err != nil {
		diagnostics.AddError("Invalid credential address", err.Error())
		return a, false
	}
	if r.client == nil {
		diagnostics.AddError("Hub client not configured", "Configure the Scion provider before managing credentials.")
		return a, false
	}
	endpoint := r.client.EndpointFingerprint()
	if old := m.Endpoint.ValueString(); old != "" && old != endpoint {
		diagnostics.AddError("Scion Hub changed", "Use the same Hub API base as the existing resource.")
		return a, false
	}
	user, err := principal(ctx, r.client, a, write)
	if err != nil {
		diagnostics.AddError("Cannot verify credential principal", err.Error())
		return a, false
	}
	if old := m.Principal.ValueString(); old != "" && old != user {
		diagnostics.AddError("Scion principal changed", "Use the same Hub user as the existing resource.")
		return a, false
	}
	scopeID := a.scopeID
	if a.scope == "hub" {
		collection, err := list(ctx, r.client, a, r.collection)
		if err != nil {
			diagnostics.AddError("Cannot verify Hub scope", err.Error())
			return a, false
		}
		scopeID = collection.ScopeID
	}
	if old := m.RemoteScopeID.ValueString(); old != "" && old != scopeID {
		diagnostics.AddError("Scion scope changed", "The current scope does not match the stored scope identity.")
		return a, false
	}
	m.ID, m.Endpoint = types.StringValue(a.id()), types.StringValue(endpoint)
	m.Principal, m.RemoteScopeID = types.StringValue(user), types.StringValue(scopeID)

	item, err := readItem(ctx, r.client, a, r.collection)
	if err != nil {
		diagnostics.AddError("Cannot read the Scion credential", err.Error())
		return a, false
	}
	if item == nil {
		// Secret GET conflates hidden internal records and absent records. Do not
		// drop an existing owner or plan a replacement from the masked response.
		if model.secret != nil && m.RemoteID.ValueString() != "" {
			diagnostics.AddError("Secret absence cannot be verified", "The Hub masks internal records with the same response as a missing secret. Check the key and scope before changing Terraform ownership.")
		}
		return a, false
	}
	return a, model.read(a, *item, diagnostics)
}

func (m credential) read(a address, item remoteItem, diagnostics *diag.Diagnostics) bool {
	if !item.validIdentity(a, m.common.RemoteScopeID.ValueString()) || item.Updated.IsZero() {
		diagnostics.AddError("Unexpected credential response", "The Hub response did not confirm the requested record and scope.")
		return false
	}
	if old := m.common.RemoteID.ValueString(); old != "" && old != item.ID {
		diagnostics.AddError("Credential record changed", "The same key now identifies a different Hub record. Review ownership before importing it.")
		return false
	}
	if item.InjectionMode != "" && item.InjectionMode != "as_needed" && item.InjectionMode != "always" {
		diagnostics.AddError("Unsupported credential injection mode", "The Hub returned an unknown injection mode.")
		return false
	}
	if m.env != nil {
		if item.Secret || item.Sensitive || item.Value == nil {
			diagnostics.AddError("Environment value is not a plain variable", "This resource cannot manage a masked, secret-backed, or unreadable value.")
			return false
		}
		m.env.Value = types.StringValue(*item.Value)
	} else {
		if item.SecretRef != "" || (item.Type != "environment" && item.Type != "file" && item.Type != "on_demand") {
			diagnostics.AddError("Unsupported secret record", "The record does not use a supported secret type and local backend.")
			return false
		}
		m.secret.Type = types.StringValue(item.Type)
		if item.Target != "" {
			m.secret.Target = types.StringValue(item.Target)
		} else {
			m.secret.Target = types.StringNull()
		}
		m.secret.ValueWO = types.StringNull()
		m.secret.RemoteVersion = types.Int64Null()
		if item.Version != nil && *item.Version > 0 {
			m.secret.RemoteVersion = types.Int64Value(*item.Version)
		}
		m.secret.ValueDrift = types.StringValue("unknown")
	}
	m.common.RemoteID = types.StringValue(item.ID)
	m.common.Updated = types.StringValue(item.Updated.UTC().Format(time.RFC3339Nano))
	m.common.Description = types.StringValue(item.Description)
	if item.InjectionMode == "" {
		item.InjectionMode = "as_needed"
	}
	m.common.InjectionMode = types.StringValue(item.InjectionMode)
	m.common.AllowProgeny = types.BoolValue(item.AllowProgeny)
	return true
}

func (m credential) bind(current credential) {
	m.common.ID = current.common.ID
	m.common.RemoteID = current.common.RemoteID
	m.common.RemoteScopeID = current.common.RemoteScopeID
	m.common.Endpoint = current.common.Endpoint
	m.common.Principal = current.common.Principal
}

func unchanged(prior, current credential, exists bool, diagnostics *diag.Diagnostics) bool {
	if !exists || prior.common.Updated != current.common.Updated || prior.common.Description != current.common.Description ||
		prior.common.InjectionMode != current.common.InjectionMode || prior.common.AllowProgeny != current.common.AllowProgeny ||
		(prior.env != nil && prior.env.Value != current.env.Value) ||
		(prior.secret != nil && (prior.secret.RemoteVersion != current.secret.RemoteVersion ||
			prior.secret.Type != current.secret.Type || prior.secret.Target != current.secret.Target)) {
		diagnostics.AddError("Credential changed since planning", "Refresh and create a new plan before writing.")
		return false
	}
	return true
}

func (m *commonModel) checkLocal(diagnostics *diag.Diagnostics) bool {
	if !m.LocalSecretStorage.ValueBool() {
		diagnostics.AddError("Local secret storage must be confirmed", "Verify the Hub uses local secret storage and set local_secret_storage to true before managing writes.")
		return false
	}
	return true
}

func (m credential) validWrite(create bool, diagnostics *diag.Diagnostics) bool {
	if !m.common.checkLocal(diagnostics) {
		return false
	}
	mode := m.common.InjectionMode.ValueString()
	scope := m.common.Scope.ValueString()
	var err string
	switch {
	case mode != "as_needed" && mode != "always":
		err = "Injection mode must be as_needed or always."
	case m.common.AllowProgeny.ValueBool() && (scope != "user" || (m.env != nil && mode != "always")):
		err = "Progeny access is only supported for user credentials. Plain variables also require always injection."
	case m.env != nil:
		if m.env.Value.ValueString() == "" {
			err = "Specify a non-empty plain environment value."
		}
	case m.secret.Signal.ValueInt64() <= 0 && (create || !m.secret.Signal.IsNull()):
		err = "A positive value_wo_version is required to write a new secret value."
	}
	if err != "" {
		diagnostics.AddError("Invalid credential configuration", err)
	}
	return err == ""
}

func (r *itemResource) checkEnvCollision(ctx context.Context, a address, scopeID string, diagnostics *diag.Diagnostics) bool {
	if r.collection != envCollection {
		return true
	}
	item, err := readItem(ctx, r.client, a, secretCollection)
	if err != nil {
		diagnostics.AddError("Cannot check for a same-key secret", err.Error())
		return false
	}
	if item != nil {
		detail := "The Env API can delete a secret with the same key. Resolve the ownership conflict before changing this variable."
		if !item.validIdentity(a, scopeID) {
			detail = "The Hub response did not confirm the requested secret scope and key."
		}
		diagnostics.AddError("Cannot change a variable with a same-key secret", detail)
		return false
	}
	return true
}

type putBody struct {
	Scope         string `json:"scope,omitempty"`
	Value         string `json:"value"`
	Encoding      string `json:"encoding,omitempty"`
	Description   string `json:"description"`
	InjectionMode string `json:"injectionMode,omitempty"`
	AllowProgeny  bool   `json:"allowProgeny"`
	Type          string `json:"type,omitempty"`
	Target        string `json:"target,omitempty"`
}

func (r *itemResource) write(ctx context.Context, a address, plan credential, config tfsdk.Config, create bool, current *credential, diagnostics *diag.Diagnostics) bool {
	body := putBody{
		Description: plan.common.Description.ValueString(), InjectionMode: plan.common.InjectionMode.ValueString(),
		AllowProgeny: plan.common.AllowProgeny.ValueBool(),
	}
	if a.flat() {
		body.Scope = a.scope
	}
	if plan.env != nil {
		if !create && plan.env.Value == current.env.Value && plan.common.Description == current.common.Description &&
			plan.common.InjectionMode == current.common.InjectionMode && plan.common.AllowProgeny == current.common.AllowProgeny {
			plan.common.Updated = current.common.Updated
			return true
		}
		if !r.checkEnvCollision(ctx, a, plan.common.RemoteScopeID.ValueString(), diagnostics) {
			return false
		}
		body.Value = plan.env.Value.ValueString()
	} else {
		rotate := !create && plan.secret.Signal != current.secret.Signal
		if rotate && plan.secret.Signal.ValueInt64() <= current.secret.Signal.ValueInt64() {
			diagnostics.AddError("Secret signal must increase", "Choose a new value_wo_version greater than the last applied signal.")
			return false
		}
		if !plan.secretBody(a, current, &body, diagnostics) {
			return false
		}
		if !create && !rotate {
			patch := plan.secretPatch(*current, body)
			if len(patch) == 0 {
				plan.common.Updated = current.common.Updated
				plan.secret.RemoteVersion, plan.secret.ValueDrift = current.secret.RemoteVersion, current.secret.ValueDrift
				return true
			}
			return r.persist(ctx, a, plan, patch, false, http.MethodPatch, diagnostics)
		}
		var ok bool
		body.Value, ok = ReadWriteOnly(ctx, config, "value_wo", diagnostics)
		if !ok {
			return false
		}
		body.Encoding = "raw"
	}
	return r.persist(ctx, a, plan, body, create, http.MethodPut, diagnostics)
}

func (m credential) secretBody(a address, current *credential, body *putBody, diagnostics *diag.Diagnostics) bool {
	body.Type, body.Target = m.secret.Type.ValueString(), m.secret.Target.ValueString()
	if m.secret.Target.IsUnknown() && current != nil && current.secret.Type == m.secret.Type {
		body.Target = current.secret.Target.ValueString()
	}
	switch body.Type {
	case "environment":
		if body.Target == "" {
			body.Target = a.key
		}
		if reservedEnvTarget(body.Target) {
			diagnostics.AddError("Reserved secret target", "The target is reserved for Scion.")
			return false
		}
	case "file":
		if strings.Contains(body.Target, "..") || (!strings.HasPrefix(body.Target, "/") && !strings.HasPrefix(body.Target, "~/")) {
			diagnostics.AddError("Invalid file target", "Specify an absolute target or a path beginning with ~/ without '..'.")
			return false
		}
	case "on_demand":
		if a.scope != "project" || body.Target != "" || body.InjectionMode != "as_needed" || body.AllowProgeny {
			diagnostics.AddError("Invalid on-demand secret", "Use project scope, omit target, and leave injection and progeny settings at their defaults.")
			return false
		}
	default:
		diagnostics.AddError("Invalid secret type", "Choose environment, file, or on_demand.")
		return false
	}
	if !m.secret.Target.IsNull() && !m.secret.Target.IsUnknown() && m.secret.Target.ValueString() == "" {
		diagnostics.AddError("Invalid secret target", "Omit the target instead of specifying an empty string.")
		return false
	}
	if body.Target == "" {
		m.secret.Target = types.StringNull()
	} else {
		m.secret.Target = types.StringValue(body.Target)
	}
	return true
}

func (m credential) secretPatch(current credential, body putBody) map[string]any {
	patch := map[string]any{}
	if m.common.Description != current.common.Description {
		patch["description"] = body.Description
	}
	if m.common.AllowProgeny != current.common.AllowProgeny {
		patch["allowProgeny"] = body.AllowProgeny
	}
	if m.secret.Type != current.secret.Type {
		patch["type"] = body.Type
	}
	if m.secret.Target != current.secret.Target && body.Target != "" {
		patch["target"] = body.Target
	}
	if m.common.InjectionMode != current.common.InjectionMode {
		patch["injectionMode"] = body.InjectionMode
	}
	return patch
}

func (r *itemResource) persist(ctx context.Context, a address, plan credential, body any, create bool, method string, diagnostics *diag.Diagnostics) bool {
	req := a.request(method, r.collection, true)
	req.Body = body
	var written struct {
		Env     *remoteItem     `json:"envVar"`
		Secret  *remoteItem     `json:"secret"`
		Created *bool           `json:"created"`
		Error   json.RawMessage `json:"error"`
	}
	var patched remoteItem
	result := any(&written)
	if method == http.MethodPatch {
		result = &patched
	}
	response, err := r.client.Do(ctx, req, result)
	if err != nil || response.StatusCode != http.StatusOK {
		diagnostics.AddError("Cannot confirm credential write", RequestFailure(response.StatusCode, err)+" Verify the target record and do not replay an uncertain write.")
		return false
	}
	item := &patched
	if method == http.MethodPut {
		item = written.Secret
		if plan.env != nil {
			item = written.Env
		}
		if reportsError(written.Error) || written.Created == nil || *written.Created != create {
			diagnostics.AddError("Credential ownership changed during write", "Read the record and review ownership before attempting another write.")
			return false
		}
	}
	scopeID := plan.common.RemoteScopeID.ValueString()
	if item == nil || !item.validIdentity(a, scopeID) {
		diagnostics.AddError("Unexpected credential write response", "The Hub response did not confirm the requested record and scope.")
		return false
	}
	actual, err := readItem(ctx, r.client, a, r.collection)
	if err != nil || actual == nil || actual.ID != item.ID ||
		(plan.secret != nil && !sameVersion(item.Version, actual.Version)) {
		diagnostics.AddError("Cannot read back written credential", "The Hub did not confirm the resulting record. Review it before attempting another write.")
		return false
	}
	readback := r.model()
	readback.bind(plan)
	if !readback.read(a, *actual, diagnostics) {
		return false
	}
	if readback.common.Description != plan.common.Description ||
		readback.common.InjectionMode != plan.common.InjectionMode ||
		readback.common.AllowProgeny != plan.common.AllowProgeny ||
		(plan.env != nil && readback.env.Value != plan.env.Value) ||
		(plan.secret != nil && (readback.secret.Type != plan.secret.Type || readback.secret.Target != plan.secret.Target)) {
		diagnostics.AddError("Credential readback differs from plan", "The Hub did not return the planned fields. Verify the record before attempting another write.")
		return false
	}
	plan.common.RemoteID = readback.common.RemoteID
	plan.common.Updated = readback.common.Updated
	if plan.secret != nil {
		plan.secret.ValueWO = types.StringNull()
		plan.secret.RemoteVersion, plan.secret.ValueDrift = readback.secret.RemoteVersion, readback.secret.ValueDrift
	}
	return true
}

func sameVersion(first, second *int64) bool {
	return (first == nil && second == nil) || (first != nil && second != nil && *first == *second)
}
