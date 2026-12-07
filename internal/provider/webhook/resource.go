package webhook

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
)

// NewResource returns the scion_webhook_endpoint resource.
func NewResource() resource.Resource { return &endpointResource{} }

type endpointResource struct {
	client *hub.Client
}

var (
	_ resource.ResourceWithConfigure   = (*endpointResource)(nil)
	_ resource.ResourceWithImportState = (*endpointResource)(nil)
)

func (*endpointResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_webhook_endpoint"
}

func (*endpointResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a hub_token webhook endpoint. Import with project UUID/endpoint UUID. " +
			"Use a separate trigger resource to attach triggers. HMAC creation, secret rotation, and atomic default triggers are unavailable. " +
			"Deletion can pause dependent triggers. The Hub has no write precondition for endpoints; use a single writer.",
		Attributes: resourceAttributes(),
	}
}

func (r *endpointResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

func configureClient(providerData any, diagnostics *diag.Diagnostics) *hub.Client {
	if providerData == nil {
		return nil
	}
	client, ok := providerData.(*hub.Client)
	if !ok || client == nil {
		diagnostics.AddError("Unexpected Scion provider configuration", "Webhook endpoints require a configured Hub client.")
	}
	return client
}

func clientReady(client *hub.Client, diagnostics *diag.Diagnostics) bool {
	if client == nil {
		diagnostics.AddError("Webhook endpoint client unavailable", "Configure the Scion provider before accessing a Hub webhook endpoint.")
	}
	return client != nil
}

func endpointIdentity(projectID, id string) error {
	if !canonicalUUID.MatchString(projectID) || !canonicalUUID.MatchString(id) {
		return errors.New("use a canonical lowercase project UUID and webhook endpoint UUID")
	}
	return nil
}

func (r *endpointResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan endpointModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !clientReady(r.client, &resp.Diagnostics) {
		return
	}
	projectID := plan.ProjectID.ValueString()
	if !canonicalUUID.MatchString(projectID) {
		resp.Diagnostics.AddError("Invalid webhook endpoint project", "Use a canonical lowercase project UUID.")
		return
	}
	desired, err := plan.desired()
	if err != nil {
		resp.Diagnostics.AddError("Invalid webhook endpoint settings", err.Error())
		return
	}
	scope := currentScope(ctx, r.client, projectID)
	var row endpointResponse
	response, err := r.client.Do(ctx, hub.Request{
		Method: http.MethodPost, Segments: endpointRoute(projectID), Body: desired,
	}, &row)
	if err := expectStatus(response, err, http.StatusCreated); err != nil {
		resp.Diagnostics.AddError("Cannot confirm webhook endpoint creation", err.Error()+
			". Verify the outcome before another apply. Import an existing endpoint only after confirming its identity and ownership.")
		return
	}
	recordMutation(ctx, row, desired, projectID, "", scope, &resp.State, resp.Private, &resp.Diagnostics)
}

func (r *endpointResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state endpointModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !clientReady(r.client, &resp.Diagnostics) {
		return
	}
	projectID, id := state.ProjectID.ValueString(), state.ID.ValueString()
	if err := endpointIdentity(projectID, id); err != nil {
		resp.Diagnostics.AddError("Invalid webhook endpoint state", err.Error())
		return
	}
	scope, verified := checkScope(ctx, r.client, req.Private, projectID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	row, err := readEndpoint(ctx, r.client, projectID, id)
	if endpointNotFound(err) {
		if err := confirmAbsence(ctx, r.client, projectID, id, verified); err != nil {
			resp.Diagnostics.AddError("Cannot confirm webhook endpoint absence", err.Error())
			return
		}
		resp.State.RemoveResource(ctx)
		return
	}
	if err == nil {
		err = row.manageable()
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot read managed webhook endpoint", err.Error())
		return
	}
	recordState(ctx, row, scope, &resp.State, resp.Private, &resp.Diagnostics)
}

func (r *endpointResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !clientReady(r.client, &resp.Diagnostics) {
		return
	}
	projectID, id, _ := strings.Cut(req.ID, "/")
	if err := endpointIdentity(projectID, id); err != nil {
		resp.Diagnostics.AddError("Invalid webhook endpoint import ID", "Use project UUID/endpoint UUID with canonical lowercase UUIDs.")
		return
	}
	row, err := readEndpoint(ctx, r.client, projectID, id)
	if err == nil {
		err = row.manageable()
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot import webhook endpoint", err.Error())
		return
	}
	scope := currentScope(ctx, r.client, projectID)
	recordState(ctx, row, scope, &resp.State, resp.Private, &resp.Diagnostics)
}

func (r *endpointResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state endpointModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !clientReady(r.client, &resp.Diagnostics) {
		return
	}
	projectID, id := state.ProjectID.ValueString(), state.ID.ValueString()
	desired, err := plan.desired()
	if err != nil {
		resp.Diagnostics.AddError("Invalid webhook endpoint settings", err.Error())
		return
	}
	if err := endpointIdentity(projectID, id); err != nil || projectID != plan.ProjectID.ValueString() || state.Name != plan.Name {
		resp.Diagnostics.AddError("Invalid webhook endpoint update", "The endpoint UUID, project, and name must match the planned update.")
		return
	}
	scope, _ := checkScope(ctx, r.client, req.Private, projectID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	row, err := readEndpoint(ctx, r.client, projectID, id)
	if err := validateWriteBase(row, state, err); err != nil {
		resp.Diagnostics.AddError("Cannot update webhook endpoint", err.Error())
		return
	}
	patch := endpointPatch(state.settings(), desired)
	if patch != (updateRequest{}) {
		row = endpointResponse{}
		response, err := r.client.Do(ctx, hub.Request{
			Method: http.MethodPatch, Segments: endpointRoute(projectID, id), Body: patch,
		}, &row)
		if err := expectStatus(response, err, http.StatusOK); err != nil {
			resp.Diagnostics.AddError("Cannot confirm webhook endpoint update", err.Error()+". Refresh and plan again before retrying.")
			return
		}
	}
	recordMutation(ctx, row, desired, projectID, id, scope, &resp.State, resp.Private, &resp.Diagnostics)
}

func (r *endpointResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state endpointModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !clientReady(r.client, &resp.Diagnostics) {
		return
	}
	projectID, id := state.ProjectID.ValueString(), state.ID.ValueString()
	if err := endpointIdentity(projectID, id); err != nil {
		resp.Diagnostics.AddError("Invalid webhook endpoint state", err.Error())
		return
	}
	_, verified := checkScope(ctx, r.client, req.Private, projectID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	row, err := readEndpoint(ctx, r.client, projectID, id)
	if endpointNotFound(err) {
		if err := confirmAbsence(ctx, r.client, projectID, id, verified); err != nil {
			resp.Diagnostics.AddError("Cannot confirm webhook endpoint absence", err.Error())
		}
		return
	}
	if err := validateWriteBase(row, state, err); err != nil {
		resp.Diagnostics.AddError("Cannot delete webhook endpoint", err.Error())
		return
	}
	response, err := r.client.Do(ctx, hub.Request{Method: http.MethodDelete, Segments: endpointRoute(projectID, id)}, nil)
	if err := expectStatus(response, err, http.StatusNoContent); err != nil {
		if endpointNotFound(err) {
			// A concurrent deletion is confirmed only by a fresh item read.
			_, readErr := readEndpoint(ctx, r.client, projectID, id)
			if endpointNotFound(readErr) && confirmAbsence(ctx, r.client, projectID, id, verified) == nil {
				return
			}
		}
		resp.Diagnostics.AddError("Cannot confirm webhook endpoint deletion", err.Error()+". Refresh and plan again before retrying.")
	}
}

func validateWriteBase(row endpointResponse, state endpointModel, err error) error {
	if err != nil {
		return err
	}
	if err := row.manageable(); err != nil {
		return err
	}
	if row.ConfigVersion != state.ConfigVersion.ValueInt64() || row.model().settings() != state.settings() {
		return errors.New("the endpoint configuration changed after planning; refresh and plan again")
	}
	return nil
}

func recordMutation(ctx context.Context, row endpointResponse, want createRequest, projectID, id string, scope endpointScope, state *tfsdk.State, private scopeWriter, diagnostics *diag.Diagnostics) {
	err := row.validate(projectID, id)
	if err == nil && row.model().settings() != want {
		err = errors.New("the Hub did not return the planned webhook endpoint configuration")
	}
	if err != nil {
		detail := "Verify the outcome before another apply."
		if row.ProjectID == projectID && canonicalUUID.MatchString(row.ID) && id == "" {
			detail = fmt.Sprintf("Verify the new endpoint before importing %s/%s.", projectID, row.ID)
		}
		diagnostics.AddError("Webhook endpoint mutation is unconfirmed", err.Error()+". "+detail)
		return
	}
	recordState(ctx, row, scope, state, private, diagnostics)
}

func recordState(ctx context.Context, row endpointResponse, scope endpointScope, state *tfsdk.State, private scopeWriter, diagnostics *diag.Diagnostics) {
	saveScope(ctx, private, scope, diagnostics)
	if !diagnostics.HasError() {
		diagnostics.Append(state.Set(ctx, row.model())...)
	}
}
