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
	projectClient
	suffix, route, label string
	settingsSchema       schema.Schema
	read                 func(context.Context, projectClient, string) (State, *Value, error)
	fromState            func(State) (string, Value)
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
	defer lockProjectWrites(project)()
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
	if err == nil {
		var current S
		current, stored, err = r.read(ctx, r.projectClient, project)
		if err == nil && stored != nil && *stored == desired {
			return current, true
		}
		if err == nil {
			err = errors.New("the subsequent read did not confirm the requested override")
		}
	}
	diagnostics.AddError("Cannot verify saved "+r.label, err.Error()+". Review the stored override; if newly created, import it with the project UUID.")
	return plan, false
}

func (r *overrideResource[S, V]) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var prior S
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	project, expected := r.fromState(prior)
	defer lockProjectWrites(project)()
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
