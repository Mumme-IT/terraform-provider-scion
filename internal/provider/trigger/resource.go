package trigger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
)

var (
	_ resource.ResourceWithConfigure   = (*triggerResource)(nil)
	_ resource.ResourceWithImportState = (*triggerResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*triggerResource)(nil)
)

type triggerResource struct {
	api triggerAPI
}

// NewResource constructs the scion_trigger resource.
func NewResource() resource.Resource { return &triggerResource{} }

func (r *triggerResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*hub.Client)
	if !ok || client == nil {
		resp.Diagnostics.AddError("Scion trigger client unavailable", "Expected a configured Scion Hub client.")
		return
	}
	r.api = triggerAPI{client: client}
	if endpoint, ok := req.ProviderData.(interface{ Endpoint() string }); ok {
		r.api.namespace = namespaceFingerprint(endpoint.Endpoint())
	}
}

func (r *triggerResource) ready(diagnostics *diag.Diagnostics) bool {
	if r.api.client != nil {
		return true
	}
	diagnostics.AddError("Scion trigger client unavailable", "Configure the Scion provider before accessing a Hub trigger.")
	return false
}

func (r *triggerResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	// A plan is not evidence that the object exists or belongs to this state.
	resp.State.RemoveResource(ctx)
	var plan triggerModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	projectID := plan.ProjectID.ValueString()
	if !canonicalUUID.MatchString(projectID) {
		resp.Diagnostics.AddError("Invalid project UUID", "Use a canonical project UUID.")
		return
	}
	desired, err := plan.definition()
	if err != nil {
		resp.Diagnostics.AddError("Unsupported trigger definition", err.Error())
		return
	}
	body, err := EncodeCreate(desired)
	if err != nil {
		resp.Diagnostics.AddError("Cannot encode trigger creation", err.Error())
		return
	}

	var data json.RawMessage
	meta, err := r.api.client.Do(ctx, hub.Request{
		Method: http.MethodPost, Segments: triggerRoute(projectID), Body: json.RawMessage(body),
	}, &data)
	if proposal(meta, &resp.Diagnostics) {
		return
	}
	if err == nil {
		err = unexpectedStatus(meta)
		if meta.StatusCode == http.StatusCreated {
			created, decodeErr := readHTTPResponse(meta, data, http.StatusCreated, projectID, "")
			if decodeErr == nil {
				r.completeCreate(ctx, created, desired, plan, resp)
				return
			}
			err = decodeErr
		}
	}

	var failure *hub.APIError
	if meta.StatusCode == 0 || meta.StatusCode >= 500 ||
		(meta.StatusCode >= 200 && meta.StatusCode < 300) ||
		(errors.As(err, &failure) && failure.StatusCode == http.StatusConflict && failure.Code == "conflict") {
		detail := r.api.candidates(ctx, projectID, desired)
		resp.Diagnostics.AddError("Trigger creation is unconfirmed",
			err.Error()+" "+detail+" Verify the outcome before another apply. Import a verified candidate only after confirming ownership.")
		return
	}
	resp.Diagnostics.AddError("Cannot create trigger", err.Error())
}

func (r *triggerResource) completeCreate(ctx context.Context, created Snapshot, desired Definition, plan triggerModel, resp *resource.CreateResponse) {
	current, err := r.api.item(ctx, created.ProjectID, created.ID)
	recovery := "Verify the outcome before another apply. To recover the confirmed ID after verification, import " +
		created.ProjectID + "/" + created.ID + "."
	if err != nil {
		resp.Diagnostics.AddError("Created trigger cannot be read", err.Error()+" "+recovery)
		return
	}
	if !sameDefinition(created.Definition, desired) || !sameDefinition(current.Definition, desired) ||
		created.Revision != current.Revision {
		resp.Diagnostics.AddError("Created trigger does not match the plan", recovery)
		return
	}
	r.recordRead(ctx, current, plan, objectScope{}, &resp.State, resp.Private, &resp.Diagnostics)
}

func proposal(response hub.Response, diagnostics *diag.Diagnostics) bool {
	if response.StatusCode != http.StatusAccepted {
		return false
	}
	diagnostics.AddError("Hub returned a trigger proposal (HTTP 202)",
		"The Hub did not confirm a trigger mutation. Resolve the proposal outside Terraform and verify the outcome before another apply.")
	return true
}

func (r *triggerResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state triggerModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	projectID, id, err := ParseImportID(state.ProjectID.ValueString() + "/" + state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Invalid trigger identity in state", err.Error())
		return
	}
	scope := r.existingScope(ctx, req.Private, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	item, err := r.api.item(ctx, projectID, id)
	if triggerNotFound(err) {
		if err := r.api.confirmAbsence(ctx, projectID, scope); err != nil {
			resp.Diagnostics.AddError("Cannot confirm trigger absence", err.Error())
			return
		}
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot read trigger", err.Error())
		return
	}
	r.recordRead(ctx, item, state, scope, &resp.State, resp.Private, &resp.Diagnostics)
}

func (r *triggerResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !r.ready(&resp.Diagnostics) {
		return
	}
	projectID, id, err := ParseImportID(req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Invalid trigger import ID", err.Error())
		return
	}
	item, err := r.api.item(ctx, projectID, id)
	if err != nil {
		resp.Diagnostics.AddError("Cannot import trigger", err.Error())
		return
	}
	r.recordRead(ctx, item, triggerModel{}, objectScope{}, &resp.State, resp.Private, &resp.Diagnostics)
}

func (r *triggerResource) recordRead(ctx context.Context, item Snapshot, hint triggerModel, scope objectScope, state *tfsdk.State, private privateWriter, diagnostics *diag.Diagnostics) {
	scope, err := r.api.bindScope(ctx, item.ProjectID, scope)
	if err != nil {
		diagnostics.AddError("Cannot bind trigger scope", err.Error())
		return
	}
	saveScope(ctx, private, diagnostics, scope)
	if !diagnostics.HasError() {
		recordSnapshot(ctx, item, hint, state, diagnostics)
	}
}

func recordSnapshot(ctx context.Context, item Snapshot, hint triggerModel, state *tfsdk.State, diagnostics *diag.Diagnostics) {
	model, diags := modelFromSnapshot(ctx, item, hint)
	diagnostics.Append(diags...)
	if !diagnostics.HasError() {
		diagnostics.Append(state.Set(ctx, &model)...)
	}
}

func (r *triggerResource) existingScope(ctx context.Context, private privateReader, diagnostics *diag.Diagnostics) objectScope {
	scope := getScope(ctx, private, diagnostics)
	if err := r.api.checkNamespace(scope); err != nil {
		diagnostics.AddError("Cannot verify trigger Hub", err.Error())
	}
	return scope
}

func (r *triggerResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	// The framework initializes UpdateResponse.State from the plan. Return the
	// last confirmed state until both the PATCH response and readback agree.
	resp.State = req.State
	var plan, state triggerModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	prior, err := state.snapshot()
	if err != nil {
		resp.Diagnostics.AddError("Cannot use trigger plan revision", err.Error())
		return
	}
	if prior.ProjectID != plan.ProjectID.ValueString() {
		resp.Diagnostics.AddError("Cannot move trigger", "A different project requires trigger replacement.")
		return
	}
	desired, err := plan.definition()
	if err != nil {
		resp.Diagnostics.AddError("Unsupported trigger definition", err.Error())
		return
	}
	body, err := EncodePatch(prior, desired)
	if err != nil {
		resp.Diagnostics.AddError("Cannot encode trigger update", err.Error())
		return
	}
	scope := r.existingScope(ctx, req.Private, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	bound, err := r.api.bindScope(ctx, prior.ProjectID, scope)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify trigger scope", err.Error())
		return
	}
	current, err := r.api.item(ctx, prior.ProjectID, prior.ID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify the trigger before update", err.Error())
		return
	}
	if len(body) == 0 && sameDefinition(current.Definition, desired) {
		saveScope(ctx, resp.Private, &resp.Diagnostics, bound)
		recordSnapshot(ctx, current, plan, &resp.State, &resp.Diagnostics)
		return
	}
	if !sameWriteBase(prior, current) {
		resp.Diagnostics.AddError("Trigger changed since planning", "Refresh and create a new plan. The provider did not send a PATCH.")
		return
	}

	var raw json.RawMessage
	meta, err := r.api.client.Do(ctx, hub.Request{
		Method: http.MethodPatch, Segments: triggerRoute(prior.ProjectID, prior.ID), Body: json.RawMessage(body),
	}, &raw)
	if proposal(meta, &resp.Diagnostics) {
		return
	}
	var patched Snapshot
	if err == nil {
		patched, err = readHTTPResponse(meta, raw, http.StatusOK, prior.ProjectID, prior.ID)
	}
	if err != nil {
		var failure *hub.APIError
		if errors.As(err, &failure) && failure.StatusCode == http.StatusConflict && failure.Code == "revision_conflict" {
			resp.Diagnostics.AddError("Trigger revision conflict", err.Error()+" Refresh and create a new plan.")
			return
		}
		resp.Diagnostics.AddError("Cannot confirm trigger update", err.Error()+" Refresh and verify the outcome before another apply.")
		return
	}

	// Authorization revision may remain unchanged for metadata, and the Hub
	// cannot use store CAS for revision zero. Compare both visible write results.
	after, err := r.api.item(ctx, prior.ProjectID, prior.ID)
	if err != nil {
		resp.Diagnostics.AddError("Updated trigger cannot be read", err.Error()+" Refresh and verify the outcome before another apply.")
		return
	}
	if !sameDefinition(patched.Definition, desired) || !sameWriteBase(patched, after) {
		resp.Diagnostics.AddError("Trigger update did not confirm the planned definition", "A concurrent change or unexpected response is visible. Refresh and create a new plan.")
		return
	}
	saveScope(ctx, resp.Private, &resp.Diagnostics, bound)
	recordSnapshot(ctx, after, plan, &resp.State, &resp.Diagnostics)
}

func (r *triggerResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state triggerModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	prior, err := state.snapshot()
	if err != nil {
		resp.Diagnostics.AddError("Cannot identify trigger for deletion", err.Error())
		return
	}
	scope := r.existingScope(ctx, req.Private, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	bound, err := r.api.bindScope(ctx, prior.ProjectID, scope)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify trigger scope", err.Error())
		return
	}
	current, err := r.api.item(ctx, prior.ProjectID, prior.ID)
	if triggerNotFound(err) {
		r.deleteAbsent(ctx, prior.ProjectID, scope, &resp.State, &resp.Diagnostics)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify the trigger before deletion", err.Error())
		return
	}
	if !sameWriteBase(prior, current) {
		resp.Diagnostics.AddError("Trigger changed since planning", "Refresh and create a new destroy plan. The provider did not send a DELETE.")
		return
	}
	meta, err := r.api.client.Do(ctx, hub.Request{
		Method: http.MethodDelete, Segments: triggerRoute(prior.ProjectID, prior.ID),
	}, nil)
	if err == nil && meta.StatusCode == http.StatusNoContent {
		resp.State.RemoveResource(ctx)
		return
	}
	if proposal(meta, &resp.Diagnostics) {
		return
	}
	_, readErr := r.api.item(ctx, prior.ProjectID, prior.ID)
	if triggerNotFound(readErr) {
		r.deleteAbsent(ctx, prior.ProjectID, bound, &resp.State, &resp.Diagnostics)
		return
	}
	if err == nil {
		err = unexpectedStatus(meta)
	}
	resp.Diagnostics.AddError("Cannot confirm trigger deletion",
		fmt.Sprintf("%s. Refresh and verify the outcome before another destroy.", err))
}

func (r *triggerResource) deleteAbsent(ctx context.Context, projectID string, scope objectScope, state *tfsdk.State, diagnostics *diag.Diagnostics) {
	if err := r.api.confirmAbsence(ctx, projectID, scope); err != nil {
		diagnostics.AddError("Cannot confirm trigger absence", err.Error())
		return
	}
	if !diagnostics.HasError() {
		state.RemoveResource(ctx)
	}
}
