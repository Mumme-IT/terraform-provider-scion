package githubproject

import (
	"context"
	"errors"
	"net/http"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
)

// overrideResource shares the ownership checks for settings whose GET can
// return a default even when no override exists. The read function must
// independently establish whether an override exists.
type overrideResource[State any, Value comparable] struct {
	scopedResource
	suffix, route, label string
	settingsSchema       schema.Schema
	read                 func(context.Context, projectClient, string) (State, *Value, error)
	fromState            func(State) (string, Value)
	confirmedState       func(Value, singleton) State
	validate             func(Value) error
}

func (r *overrideResource[S, V]) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + r.suffix
}

func (r *overrideResource[S, V]) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = r.settingsSchema
}

func (r *overrideResource[S, V]) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan S
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if _, ok := r.initializeCreationScope(ctx, req.Plan, resp.Private, &resp.Diagnostics); !ok {
		return
	}
	if state, ok := r.save(ctx, plan, nil, &resp.Diagnostics); ok {
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	}
}

func (r *overrideResource[S, V]) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior S
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if _, ok := r.verifyScope(ctx, req.Private, &resp.Diagnostics); !ok {
		return
	}
	project, _ := r.fromState(prior)
	state, stored, err := r.read(ctx, r.projectClient, project)
	switch {
	case err != nil:
		resp.Diagnostics.AddError("Cannot read "+r.label, err.Error())
	case stored == nil:
		resp.State.RemoveResource(ctx)
	default:
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	}
}

func (r *overrideResource[S, V]) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, prior S
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if _, ok := r.verifyScope(ctx, req.Private, &resp.Diagnostics); !ok {
		return
	}
	_, expected := r.fromState(prior)
	if state, ok := r.save(ctx, plan, &expected, &resp.Diagnostics); ok {
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	}
}

func (r *overrideResource[S, V]) save(ctx context.Context, plan S, expected *V, diagnostics *diag.Diagnostics) (S, bool) {
	project, desired := r.fromState(plan)
	if err := r.validate(desired); err != nil {
		diagnostics.AddError("Invalid "+r.label, err.Error())
		return plan, false
	}
	defer LockProjectWrites(project)()
	_, stored, err := r.read(ctx, r.projectClient, project)
	switch {
	case err != nil:
		diagnostics.AddError("Cannot check "+r.label, err.Error())
	case expected == nil && stored != nil:
		diagnostics.AddError("Import required", "The project already has a "+r.label+" override. Import it with the project UUID.")
	case expected != nil && (stored == nil || *stored != *expected):
		r.changed(diagnostics)
	}
	if diagnostics.HasError() {
		return plan, false
	}

	var result V
	err = r.call(ctx, project, r.route, http.MethodPut, nil, desired, &result, http.StatusOK)
	if err == nil && result != desired {
		err = errors.New("the write response did not confirm the requested override")
	}
	if err != nil {
		diagnostics.AddError("Cannot verify saved "+r.label, err.Error()+". Review the stored override; if newly created, import it with the project UUID.")
		return plan, false
	}
	current, stored, err := r.read(ctx, r.projectClient, project)
	if err != nil {
		// Record only the fields confirmed by the write.
		diagnostics.AddError("Cannot verify saved "+r.label, err.Error()+". The write confirmed the override; review it before retrying.")
		return r.confirmedState(desired, r.projectState(project)), true
	}
	if stored == nil || *stored != desired {
		diagnostics.AddError("Cannot verify saved "+r.label, "The subsequent read did not confirm the requested override. Review the stored override; if newly created, import it with the project UUID.")
		return plan, false
	}
	return current, true
}

func (r *overrideResource[S, V]) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var prior S
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if _, ok := r.verifyScope(ctx, req.Private, &resp.Diagnostics); !ok {
		return
	}
	project, expected := r.fromState(prior)
	defer LockProjectWrites(project)()
	_, stored, err := r.read(ctx, r.projectClient, project)
	switch {
	case err != nil:
		resp.Diagnostics.AddError("Cannot check "+r.label+" before reset", err.Error())
	case stored == nil:
		return
	case *stored != expected:
		r.changed(&resp.Diagnostics)
	default:
		if err := r.call(ctx, project, r.route, http.MethodDelete, nil, nil, nil, http.StatusNoContent); err != nil {
			resp.Diagnostics.AddError("Cannot reset "+r.label, err.Error())
		}
	}
}

func (r *overrideResource[S, V]) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !validateImport(req.ID, &resp.Diagnostics) {
		return
	}
	if _, ok := r.initializeScope(ctx, resp.Private, &resp.Diagnostics); !ok {
		return
	}
	state, stored, err := r.read(ctx, r.projectClient, req.ID)
	switch {
	case err != nil:
		resp.Diagnostics.AddError("Cannot import "+r.label, err.Error())
	case stored == nil:
		resp.Diagnostics.AddError("Cannot import "+r.label, "The project has no stored override to import.")
	default:
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	}
}

func (r *overrideResource[S, V]) changed(diagnostics *diag.Diagnostics) {
	diagnostics.AddError(r.label+" changed", "The Hub no longer reports the override in the plan. Review the current setting before making changes.")
}
