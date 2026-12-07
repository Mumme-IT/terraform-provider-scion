package systemone

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.ResourceWithConfigure   = (*instanceResource)(nil)
	_ resource.ResourceWithImportState = (*instanceResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*instanceResource)(nil)
)

type instanceResource struct{ connection }

// NewInstanceResource manages a System One provider instance.
func NewInstanceResource() resource.Resource { return &instanceResource{} }

func (*instanceResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_system_one_instance"
}

func (*instanceResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages an instance addressed by name, with a Hub-assigned UUID. Import using the exact instance name. Changes require replacement. Remove all project bindings before destroying or replacing an instance. Use a single writer per name. Requires the hub.system_one experiment. " + adminAccess,
		Attributes: map[string]schema.Attribute{
			"id":     schema.StringAttribute{Computed: true, Description: "Hub-assigned instance UUID."},
			"caller": schema.StringAttribute{Computed: true, Description: "Hub principal and credential boundary verified for this instance."},
			"name": schema.StringAttribute{
				Required: true, Validators: []validator.String{nameValidator},
			},
			"adapter":  schema.StringAttribute{Required: true, Description: "Adapter ID from the System One adapter catalogue."},
			"model":    schema.StringAttribute{Optional: true},
			"endpoint": schema.StringAttribute{Optional: true, Computed: true, Description: "Defaults to the selected adapter endpoint. Only owned API keys may use a custom HTTPS endpoint."},
			"location": schema.StringAttribute{Optional: true},
			"enabled":  schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true)},
			"auth_mode": schema.StringAttribute{
				Required: true, Description: "One of owned_api_key, secret_ref, or google_access_token.",
			},
			"api_key_wo": schema.StringAttribute{
				Optional: true, Sensitive: true, WriteOnly: true, Description: "Owned API key for create or replacement. Never stored in Terraform state.",
			},
			"api_key_wo_version": schema.Int64Attribute{
				Optional: true, Description: "Positive replacement signal for an owned API key. Change together with the key. Required when creating an owned-key instance.",
			},
			"secret_name":      schema.StringAttribute{Optional: true, Computed: true, Description: "Named secret reference; defaults to the adapter's default when available."},
			"secret_scope":     schema.StringAttribute{Optional: true, Computed: true, Description: "Named secret reference scope: hub, project, or project_or_hub."},
			"scopes":           schema.ListAttribute{Optional: true, ElementType: types.StringType, Description: "Google OAuth scope URLs for Application Default Credentials."},
			"quota_project":    schema.StringAttribute{Optional: true, Description: "Optional GCP project ID used for the ADC quota project."},
			"max_in_flight":    schema.Int64Attribute{Optional: true},
			"rate_per_sec":     schema.Float64Attribute{Optional: true},
			"max_input_tokens": schema.Int64Attribute{Optional: true},
			"call_timeout":     schema.StringAttribute{Optional: true, Description: "Positive Go duration, up to 30s."},
		},
	}
}

func (r *instanceResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.configure(req.ProviderData, &resp.Diagnostics)
}

func (*instanceResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var plan, config, prior instanceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	creating := req.State.Raw.IsNull()
	configValues, priorValues := config.immutableValues(), prior.immutableValues()
	allKnown := !config.APIKey.IsUnknown()
	for _, scope := range config.Scopes.Elements() {
		allKnown = allKnown && !scope.IsUnknown()
	}
	for name, value := range plan.immutableValues() {
		configured := configValues[name]
		derived := name == "endpoint" || name == "secret_name" || name == "secret_scope"
		if configured.IsUnknown() {
			allKnown = false
		}
		// Unspecified defaults of these fields are established by the Hub.
		// Unknown configured fields may also require replacement once resolved.
		if !creating && !(derived && configured.IsNull() && value.IsUnknown()) && !value.Equal(priorValues[name]) {
			resp.RequiresReplace = append(resp.RequiresReplace, path.Root(name))
		}
	}
	replacing := len(resp.RequiresReplace) != 0
	if !creating && !replacing {
		if config.Endpoint.IsNull() {
			plan.Endpoint = prior.Endpoint
		}
		if config.SecretName.IsNull() {
			plan.SecretName = prior.SecretName
		}
		if config.SecretScope.IsNull() {
			plan.SecretScope = prior.SecretScope
		}
		plan.ID, plan.Caller = prior.ID, prior.Caller
		resp.Diagnostics.Append(resp.Plan.Set(ctx, plan)...)
	}
	config.Enabled = plan.Enabled
	if allKnown {
		_, err := config.request(ctx, config.APIKey, creating || replacing, &resp.Diagnostics)
		if err != nil {
			resp.Diagnostics.AddError("Invalid System One instance configuration", err.Error())
		}
	}
}

func (r *instanceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, config instanceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	config.Enabled = plan.Enabled
	body, err := config.request(ctx, config.APIKey, true, &resp.Diagnostics)
	if err != nil {
		resp.Diagnostics.AddError("Invalid System One instance configuration", err.Error())
	}
	if resp.Diagnostics.HasError() {
		return
	}
	caller, err := r.caller(ctx, "")
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify System One instance scope", err.Error())
		return
	}
	existing, err := r.getInstance(ctx, body.Name)
	if err != nil {
		resp.Diagnostics.AddError("Cannot check System One instance before create", err.Error())
		return
	}
	if existing != nil {
		resp.Diagnostics.AddError("System One instance already exists", "Review the existing instance and import it by its exact name.")
		return
	}
	if err := r.resolveDefaults(ctx, config.AuthMode.ValueString(), &body); err != nil {
		resp.Diagnostics.AddError("Cannot validate System One adapter configuration", err.Error())
		return
	}

	var result instanceDTO
	response, postErr := r.request(ctx, hub.Request{Method: http.MethodPost, Segments: instanceRoute(), Body: body}, &result, http.StatusCreated)
	safeDetail := func(detail string) string {
		if body.APIKey != "" {
			return strings.ReplaceAll(detail, body.APIKey, "[redacted]")
		}
		return detail
	}
	if postErr != nil && !uncertain(response) {
		resp.Diagnostics.AddError("Cannot create System One instance", safeDetail(postErr.Error()))
		return
	}
	observed, err := r.getInstance(ctx, body.Name)
	if postErr != nil || !result.matches(body.Name) || result.Error != nil {
		detail := "Verify the named instance before applying again. Import any matching instance only after reviewing ownership."
		if postErr != nil {
			detail = postErr.Error() + ". " + detail
		}
		detail += readbackDetail(observed, err)
		resp.Diagnostics.AddError("System One instance create outcome unconfirmed", safeDetail(detail))
		return
	}
	if err != nil || observed == nil || observed.ID != result.ID {
		resp.Diagnostics.AddError("System One instance readback failed",
			safeDetail("The Hub did not confirm the UUID from create. Verify the named instance before applying again."+readbackDetail(observed, err)))
		return
	}
	state, err := observed.toState(plan, caller)
	if err != nil || !sameInstanceConfig(body, result, observed, plan, state) {
		resp.Diagnostics.AddError("System One instance configuration not confirmed", "Readback did not confirm the requested configuration. Verify the named instance before applying again.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func sameInstanceConfig(body createInstance, result instanceDTO, observed *instanceDTO, plan, state instanceModel) bool {
	ack, err := result.toState(plan, state.Caller.ValueString())
	if err != nil ||
		observed.Endpoint != body.Endpoint || observed.Auth.Kind != body.Auth.Kind {
		return false
	}
	if body.Auth.SecretRef != nil && (observed.Auth.SecretRef == nil || *observed.Auth.SecretRef != *body.Auth.SecretRef) {
		return false
	}
	if state.AuthMode.ValueString() != plan.AuthMode.ValueString() {
		return false
	}
	actual := state.immutableValues()
	for name, value := range ack.immutableValues() {
		if !value.Equal(actual[name]) {
			return false
		}
	}
	for name, value := range plan.immutableValues() {
		if !value.IsUnknown() && !value.Equal(actual[name]) {
			return false
		}
	}
	return true
}

func readbackDetail(observed *instanceDTO, err error) string {
	if err != nil {
		return " Readback failed: " + err.Error() + "."
	}
	if observed != nil {
		return " The name is now visible with UUID " + observed.ID + "."
	}
	return " Readback currently shows no instance with that name."
}

func (c connection) resolveDefaults(ctx context.Context, mode string, body *createInstance) error {
	adapters, err := c.adapters(ctx)
	if err != nil {
		return err
	}
	for _, adapter := range adapters {
		if adapter.ID != body.Adapter {
			continue
		}
		for _, auth := range adapter.AuthModes {
			if auth.Mode != mode || auth.AuthKind != body.Auth.Kind {
				continue
			}
			pinned := mode != ownedKey
			expected := normalizedEndpoint(adapter.DefaultEndpoint, pinned)
			if body.Endpoint == "" {
				body.Endpoint = expected
			}
			if !validEndpoint(body.Endpoint) || (pinned || !*auth.CustomEndpointAllowed) && body.Endpoint != expected {
				return errors.New("use a valid HTTPS endpoint permitted for the chosen adapter and authentication mode")
			}
			if *adapter.ModelRequired && body.Model == "" {
				return errors.New("the selected adapter requires a model")
			}
			if ref := body.Auth.SecretRef; ref != nil {
				if ref.Name == "" {
					ref.Name = adapter.DefaultSecretName
				}
				if ref.Scope == "" {
					ref.Scope = adapter.DefaultSecretScope
				}
				if !slices.Contains(adapter.AllowedSecretNames, ref.Name) || !slices.Contains(adapter.AllowedSecretScopes, ref.Scope) {
					return errors.New("the adapter did not advertise that secret reference or scope")
				}
			}
			return nil
		}
	}
	return errors.New("the adapter catalogue did not advertise the configured adapter and authentication mode")
}

func (r *instanceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior instanceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	item, err := r.readStoredInstance(ctx, prior)
	if err != nil {
		resp.Diagnostics.AddError("Cannot refresh System One instance", err.Error())
		return
	}
	if item == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	state, err := item.toState(prior, prior.Caller.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Cannot read System One configuration", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (*instanceResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("System One instance requires replacement", "The Hub has no item update operation.")
}

func (r *instanceResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var prior instanceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	item, err := r.readStoredInstance(ctx, prior)
	if err != nil {
		resp.Diagnostics.AddError("Cannot check System One instance before delete", err.Error())
		return
	}
	if item == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	if _, err := item.toState(prior, prior.Caller.ValueString()); err != nil {
		resp.Diagnostics.AddError("Cannot verify System One configuration before delete", err.Error())
		return
	}
	projects, err := r.instanceProjects(ctx, item.Name)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify System One project bindings", err.Error())
		return
	}
	if len(projects) > 0 {
		resp.Diagnostics.AddError("System One instance is still bound to projects",
			fmt.Sprintf("Remove all %d project bindings before deleting the instance. The Hub would otherwise prune those entries.", len(projects)))
		return
	}
	response, deleteErr := r.request(ctx, hub.Request{Method: http.MethodDelete, Segments: instanceRoute(item.Name)}, nil, http.StatusNoContent)
	if deleteErr != nil && !uncertain(response) {
		resp.Diagnostics.AddError("Cannot delete System One instance", deleteErr.Error())
		return
	}
	observed, err := r.getInstance(ctx, item.Name)
	if err != nil || observed != nil {
		resp.Diagnostics.AddError("System One instance deletion unconfirmed",
			fmt.Sprintf("Verify the named instance before applying again. Delete error: %v.%s", deleteErr, readbackDetail(observed, err)))
		return
	}
	resp.State.RemoveResource(ctx)
}

func (r *instanceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !validName(req.ID) {
		resp.Diagnostics.AddError("Invalid System One instance import ID", "Use the exact instance name.")
		return
	}
	caller, err := r.caller(ctx, "")
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify System One instance scope", err.Error())
		return
	}
	item, err := r.getInstance(ctx, req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot import System One instance", err.Error())
		return
	}
	if item == nil {
		resp.Diagnostics.AddError("No System One instance to import", "The Hub does not have an instance with that name.")
		return
	}
	state, err := item.toState(instanceModel{}, caller)
	if err != nil {
		resp.Diagnostics.AddError("Cannot import System One instance", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (r *instanceResource) readStoredInstance(ctx context.Context, prior instanceModel) (*instanceDTO, error) {
	name, id, caller := prior.Name.ValueString(), prior.ID.ValueString(), prior.Caller.ValueString()
	if !validName(name) || !uuidPattern.MatchString(id) || caller == "" {
		return nil, errors.New("the state does not identify a valid System One instance and caller")
	}
	if _, err := r.caller(ctx, caller); err != nil {
		return nil, err
	}
	item, err := r.getInstance(ctx, name)
	if err != nil || item == nil {
		return item, err
	}
	if item.ID != id {
		return nil, errors.New("the instance name now resolves to a different UUID; verify ownership before changing state")
	}
	return item, nil
}
