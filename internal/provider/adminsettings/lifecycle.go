package adminsettings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	hooksRoute = []string{"admin", "lifecycle-hooks"}
	hookName   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_. -]{0,79}$`)
	dnsName    = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// NewLifecycleHookResource returns the resource for a Hub lifecycle webhook.
func NewLifecycleHookResource() resource.Resource { return &hookResource{} }

type hookResource struct{ resourceConnection }

var _ resource.ResourceWithImportState = (*hookResource)(nil)

type hookModel struct {
	ID             types.String `tfsdk:"id"`
	Name           types.String `tfsdk:"name"`
	Trigger        types.String `tfsdk:"trigger"`
	Enabled        types.Bool   `tfsdk:"enabled"`
	Project        types.String `tfsdk:"project_id"`
	WebhookURL     types.String `tfsdk:"webhook_url"`
	OnError        types.String `tfsdk:"on_error"`
	TimeoutSeconds types.Int64  `tfsdk:"timeout_seconds"`
	Version        types.Int64  `tfsdk:"state_version"`
	resourceBinding
}

func (*hookResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_lifecycle_hook"
}

func (*hookResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a Hub-scoped lifecycle webhook by UUID. Only credential-free HTTPS origins and plain webhook actions are supported. Names must be unique within the Hub scope for safe creation. Use one writer; deletion does not accept a version precondition.",
		Attributes: map[string]schema.Attribute{
			"id": itemIDAttribute(), "operator_id": operatorAttribute(),
			"endpoint_fingerprint": endpointAttribute(),
			"name": schema.StringAttribute{Required: true, Validators: []validator.String{stringRule{
				description: "Use 1 to 80 letters, digits, spaces, dots, underscores or hyphens, starting with a letter or digit.", accept: validHookName,
			}}},
			"trigger": schema.StringAttribute{Required: true, Validators: []validator.String{stringRule{
				description: "Use running, suspended, stopped, error or halted.", accept: validHookTrigger,
			}}},
			"enabled": schema.BoolAttribute{Required: true},
			"project_id": schema.StringAttribute{Optional: true, Description: "Optional project UUID selector. The hook remains Hub-scoped.",
				Validators: []validator.String{stringRule{description: "Use a canonical project UUID.", accept: canonicalUUID.MatchString}}},
			"webhook_url": schema.StringAttribute{Required: true, Validators: []validator.String{stringRule{
				description: "Use a credential-free HTTPS DNS origin without a port, path other than /, query, fragment or template.", accept: validWebhookURL,
			}}},
			"on_error": schema.StringAttribute{Required: true, Validators: []validator.String{stringRule{
				description: "Use log or retry.", accept: validHookOnError,
			}}},
			"timeout_seconds": schema.Int64Attribute{Required: true, Description: "Action timeout between 1 and 30 seconds."},
			"state_version":   schema.Int64Attribute{Computed: true},
		},
	}
}

func validHookName(name string) bool {
	return hookName.MatchString(name) && strings.TrimSpace(name) == name
}

func validHookTrigger(trigger string) bool {
	return slices.Contains([]string{"running", "suspended", "stopped", "error", "halted"}, trigger)
}

func validHookOnError(onError string) bool { return onError == "log" || onError == "retry" }

func validWebhookURL(value string) bool {
	parsed, err := url.Parse(value)
	return err == nil && parsed.Scheme == "https" && len(parsed.Host) <= 253 && dnsName.MatchString(parsed.Host) &&
		(parsed.Path == "/" || parsed.Path == "") && value == "https://"+parsed.Host+parsed.Path
}

func (m hookModel) validConfig() bool {
	return validHookName(m.Name.ValueString()) && validHookTrigger(m.Trigger.ValueString()) &&
		!m.Enabled.IsNull() && !m.Enabled.IsUnknown() &&
		(m.Project.IsNull() || canonicalUUID.MatchString(m.Project.ValueString())) &&
		validWebhookURL(m.WebhookURL.ValueString()) && validHookOnError(m.OnError.ValueString()) &&
		m.TimeoutSeconds.ValueInt64() >= 1 && m.TimeoutSeconds.ValueInt64() <= 30
}

func checkHookState(prior hookModel, diags *diag.Diagnostics) bool {
	if prior.validConfig() && canonicalUUID.MatchString(prior.ID.ValueString()) &&
		canonicalUUID.MatchString(prior.Operator.ValueString()) && prior.Version.ValueInt64() > 0 {
		return true
	}
	diags.AddError("Invalid lifecycle hook state", "Expected a supported Hub webhook, a valid item and Hub user UUID, and a positive version.")
	return false
}

type hookSelector struct {
	ProjectID string `json:"projectId,omitempty"`
	Template  string `json:"template,omitempty"`
}

type hookAction struct {
	Type           string          `json:"type"`
	URL            string          `json:"url"`
	Method         string          `json:"method,omitempty"`
	OnError        string          `json:"onError,omitempty"`
	TimeoutSeconds int64           `json:"timeoutSeconds"`
	Headers        json.RawMessage `json:"headers,omitempty"`
	Body           json.RawMessage `json:"body,omitempty"`
	Untrusted      json.RawMessage `json:"allowedUntrustedVars,omitempty"`
}

type hookSpec struct {
	Name     string        `json:"name"`
	Trigger  string        `json:"trigger"`
	Enabled  *bool         `json:"enabled"`
	Selector *hookSelector `json:"selector,omitempty"`
	Action   *hookAction   `json:"action"`
}

func (m hookModel) spec() hookSpec {
	spec := hookSpec{
		Name: m.Name.ValueString(), Trigger: m.Trigger.ValueString(), Enabled: m.Enabled.ValueBoolPointer(),
		Action: &hookAction{
			Type: "webhook", URL: m.WebhookURL.ValueString(), OnError: m.OnError.ValueString(),
			TimeoutSeconds: m.TimeoutSeconds.ValueInt64(),
		},
	}
	if !m.Project.IsNull() {
		spec.Selector = &hookSelector{ProjectID: m.Project.ValueString()}
	}
	return spec
}

func decodeHook(raw json.RawMessage, binding resourceBinding) (hookModel, error) {
	var wire struct {
		hookSpec
		ID                string          `json:"id"`
		ScopeType         string          `json:"scopeType"`
		ScopeID           string          `json:"scopeId"`
		ExecutionIdentity string          `json:"executionIdentity"`
		StateVersion      int64           `json:"stateVersion"`
		Created           json.RawMessage `json:"created"`
		Updated           json.RawMessage `json:"updated"`
		CreatedBy         json.RawMessage `json:"createdBy"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return hookModel{}, errors.New("the Hub returned an unsupported lifecycle hook document")
	}
	action := wire.Action
	if !canonicalUUID.MatchString(wire.ID) || wire.ScopeType != "hub" || wire.ScopeID != "" ||
		wire.ExecutionIdentity != "" || wire.StateVersion <= 0 || action == nil ||
		action.Type != "webhook" || (action.Method != "" && action.Method != "POST") ||
		action.Headers != nil || action.Body != nil || action.Untrusted != nil {
		return hookModel{}, errors.New("the Hub hook has unsupported scope, action fields, identity or version")
	}
	model := hookModel{
		ID: types.StringValue(wire.ID), resourceBinding: binding, Name: types.StringValue(wire.Name),
		Trigger: types.StringValue(wire.Trigger), Enabled: types.BoolPointerValue(wire.Enabled),
		WebhookURL: types.StringValue(action.URL), OnError: types.StringValue(action.OnError),
		TimeoutSeconds: types.Int64Value(action.TimeoutSeconds), Version: types.Int64Value(wire.StateVersion),
	}
	if wire.Selector != nil {
		if wire.Selector.Template != "" {
			return hookModel{}, errors.New("the Hub hook uses an unsupported template selector")
		}
		if wire.Selector.ProjectID != "" {
			model.Project = types.StringValue(wire.Selector.ProjectID)
		}
	}
	if action.OnError == "" {
		model.OnError = types.StringValue("log")
	}
	if !model.validConfig() {
		return hookModel{}, errors.New("the Hub hook contains an unsupported field value")
	}
	return model, nil
}

type hookSummary struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	ScopeType string `json:"scopeType"`
	ScopeID   string `json:"scopeId"`
}

func (r *hookResource) hookList(ctx context.Context) ([]hookSummary, error) {
	var body struct {
		Items []hookSummary `json:"items"`
		Total *int          `json:"totalCount"`
	}
	query := url.Values{"scopeType": {"hub"}}
	if err := r.call(ctx, http.MethodGet, hooksRoute, query, nil, &body, http.StatusOK); err != nil {
		return nil, err
	}
	if body.Items == nil || body.Total == nil || *body.Total != len(body.Items) {
		return nil, errors.New("the Hub does not provide a complete lifecycle hook list")
	}
	seen := make(map[string]bool)
	for _, entry := range body.Items {
		if !canonicalUUID.MatchString(entry.ID) || entry.Name == "" || entry.ScopeType != "hub" ||
			entry.ScopeID != "" || seen[entry.ID] {
			return nil, errors.New("the Hub lifecycle hook list does not identify a unique Hub scope")
		}
		seen[entry.ID] = true
	}
	return body.Items, nil
}

func hookItemRoute(id string) []string { return []string{"admin", "lifecycle-hooks", id} }

func (r *hookResource) hook(ctx context.Context, id string, binding resourceBinding) (hookModel, bool, error) {
	var raw json.RawMessage
	err := r.get(ctx, hookItemRoute(id), &raw)
	var apiErr *hub.APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound && apiErr.Code == "not_found" {
		// The shared client does not expose the message for this route.
		// Confirm absence independently with the admin-only, unmasked list.
		items, listErr := r.hookList(ctx)
		if listErr == nil && !slices.ContainsFunc(items, func(entry hookSummary) bool { return entry.ID == id }) {
			return hookModel{}, false, nil
		}
	}
	if err != nil {
		return hookModel{}, false, err
	}
	model, err := decodeHook(raw, binding)
	if err != nil {
		return hookModel{}, false, err
	}
	if model.ID.ValueString() != id {
		return hookModel{}, false, errors.New("the Hub hook identity does not match the requested UUID")
	}
	return model, true, nil
}

func (r *hookResource) checkHookName(ctx context.Context, name, exceptID string) error {
	list, err := r.hookList(ctx)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(list, func(entry hookSummary) bool { return entry.Name == name && entry.ID != exceptID }) {
		return errors.New("another Hub hook already has this name; import its UUID or choose a unique name")
	}
	return nil
}

func (r *hookResource) saveHook(ctx context.Context, method string, plan hookModel, segments []string, body any, status int) (hookModel, error) {
	var raw json.RawMessage
	if err := r.call(ctx, method, segments, nil, body, &raw, status); err != nil {
		return hookModel{}, err
	}
	saved, err := decodeHook(raw, plan.resourceBinding)
	if err != nil {
		return hookModel{}, err
	}
	if method == http.MethodPost {
		plan.ID = saved.ID
	}
	if saved != plan {
		return hookModel{}, errors.New("the Hub did not confirm the requested hook definition and version")
	}
	current, found, err := r.hook(ctx, plan.ID.ValueString(), plan.resourceBinding)
	if err != nil {
		return hookModel{}, err
	}
	if !found || current != saved {
		return hookModel{}, errors.New("readback did not confirm the saved hook")
	}
	return current, nil
}

func (r *hookResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan hookModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !plan.validConfig() {
		resp.Diagnostics.AddError("Invalid lifecycle hook", "Supply a name, supported trigger, enabled flag and plain HTTPS webhook action.")
		return
	}
	binding, err := r.bind(ctx, nil)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify Hub user for lifecycle hook create", err.Error())
		return
	}
	if err := r.checkHookName(ctx, plan.Name.ValueString(), ""); err != nil {
		resp.Diagnostics.AddError("Cannot reserve lifecycle hook name", err.Error())
		return
	}
	body := struct {
		hookSpec
		ScopeType string `json:"scopeType"`
	}{hookSpec: plan.spec(), ScopeType: "hub"}
	plan.resourceBinding = binding
	plan.Version = types.Int64Value(1)
	current, err := r.saveHook(ctx, http.MethodPost, plan, hooksRoute, body, http.StatusCreated)
	if err != nil {
		writeError(&resp.Diagnostics, "Cannot create lifecycle hook", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, current)...)
}

func (r *hookResource) observedHook(ctx context.Context, prior hookModel) (hookModel, bool, error) {
	if _, err := r.bind(ctx, &prior.resourceBinding); err != nil {
		return hookModel{}, false, err
	}
	return r.hook(ctx, prior.ID.ValueString(), prior.resourceBinding)
}

func (r *hookResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior hookModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !checkHookState(prior, &resp.Diagnostics) {
		return
	}
	current, found, err := r.observedHook(ctx, prior)
	if err != nil {
		resp.Diagnostics.AddError("Cannot refresh lifecycle hook", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	if current.Version.ValueInt64() < prior.Version.ValueInt64() || (current.Version.Equal(prior.Version) && current != prior) {
		resp.Diagnostics.AddError("Stale or inconsistent lifecycle hook version", "Verify the Hub and refresh against a current replica.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, current)...)
}

func (r *hookResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, prior hookModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !checkHookState(prior, &resp.Diagnostics) {
		return
	}
	if !plan.validConfig() {
		resp.Diagnostics.AddError("Invalid lifecycle hook", "Supply a supported hook definition.")
		return
	}
	current, found, err := r.observedHook(ctx, prior)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify lifecycle hook before update", err.Error())
		return
	}
	if !found || current != prior {
		resp.Diagnostics.AddError("Lifecycle hook changed since the prior state", "Refresh and plan again before updating.")
		return
	}
	plan.ID, plan.resourceBinding, plan.Version = prior.ID, prior.resourceBinding, prior.Version
	if plan == prior {
		resp.Diagnostics.Append(resp.State.Set(ctx, prior)...)
		return
	}
	if !plan.Name.Equal(prior.Name) {
		if err := r.checkHookName(ctx, plan.Name.ValueString(), prior.ID.ValueString()); err != nil {
			resp.Diagnostics.AddError("Cannot reserve lifecycle hook name", err.Error())
			return
		}
	}
	body := struct {
		hookSpec
		StateVersion int64 `json:"stateVersion"`
	}{hookSpec: plan.spec(), StateVersion: prior.Version.ValueInt64()}
	plan.Version = types.Int64Value(body.StateVersion + 1)
	current, err = r.saveHook(ctx, http.MethodPut, plan, hookItemRoute(prior.ID.ValueString()), body, http.StatusOK)
	if err != nil {
		writeError(&resp.Diagnostics, "Cannot update lifecycle hook", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, current)...)
}

func (r *hookResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var prior hookModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !checkHookState(prior, &resp.Diagnostics) {
		return
	}
	current, found, err := r.observedHook(ctx, prior)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify lifecycle hook before removal", err.Error())
		return
	}
	if !found {
		return
	}
	if current != prior {
		resp.Diagnostics.AddError("Lifecycle hook changed since the prior state", "Refresh and plan again before removing it.")
		return
	}
	err = r.call(ctx, http.MethodDelete, hookItemRoute(prior.ID.ValueString()), nil, nil, nil, http.StatusNoContent)
	if err != nil {
		writeError(&resp.Diagnostics, "Cannot remove lifecycle hook", err)
	}
}

func (r *hookResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !canonicalUUID.MatchString(req.ID) {
		resp.Diagnostics.AddError("Invalid lifecycle hook import ID", "Use the UUID of an existing Hub-scoped lifecycle webhook.")
		return
	}
	binding, err := r.bind(ctx, nil)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify Hub user for lifecycle hook import", err.Error())
		return
	}
	current, found, err := r.hook(ctx, req.ID, binding)
	if err != nil {
		resp.Diagnostics.AddError("Cannot import lifecycle hook", err.Error())
	} else if !found {
		resp.Diagnostics.AddError("Cannot import lifecycle hook", "The Hub does not contain this hook UUID.")
	} else {
		resp.Diagnostics.Append(resp.State.Set(ctx, current)...)
	}
}
