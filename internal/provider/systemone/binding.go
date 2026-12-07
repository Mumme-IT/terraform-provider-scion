package systemone

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.ResourceWithConfigure   = (*bindingResource)(nil)
	_ resource.ResourceWithImportState = (*bindingResource)(nil)
)

type bindingResource struct{ connection }

// NewProjectBindingResource manages one project allowlist entry.
func NewProjectBindingResource() resource.Resource { return &bindingResource{} }

type bindingModel struct {
	ID        types.String `tfsdk:"id"`
	ProjectID types.String `tfsdk:"project_id"`
	Name      types.String `tfsdk:"name"`
	Caller    types.String `tfsdk:"caller"`
}

func (*bindingResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_system_one_binding"
}

func (*bindingResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages one System One instance allowlist entry in a project. Import with project UUID/instance name. Requires the hub.system_one experiment and project System One management authority. Use a single writer per project and instance pair; the Hub provides no conditional write for that entry.",
		Attributes: map[string]schema.Attribute{
			"id":     schema.StringAttribute{Computed: true, Description: "Project UUID and instance name separated by a slash."},
			"caller": schema.StringAttribute{Computed: true, Description: "Hub principal and credential boundary verified for this binding."},
			"project_id": schema.StringAttribute{
				Required: true, Validators: []validator.String{uuidValidator},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"name": schema.StringAttribute{
				Required: true, Validators: []validator.String{nameValidator},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
		},
	}
}

func (r *bindingResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.configure(req.ProviderData, &resp.Diagnostics)
}

func (r *bindingResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan bindingModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	project, name := plan.ProjectID.ValueString(), plan.Name.ValueString()
	if !uuidPattern.MatchString(project) || !validName(name) {
		resp.Diagnostics.AddError("Invalid System One binding", "Specify a canonical project UUID and a valid instance name.")
		return
	}
	id := project + "/" + name
	caller, err := r.caller(ctx, "")
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify System One binding scope", err.Error())
		return
	}
	present, err := r.hasBinding(ctx, project, name)
	if err != nil {
		resp.Diagnostics.AddError("Cannot check System One binding before create", err.Error())
		return
	}
	if present {
		resp.Diagnostics.AddError("System One binding already exists", "Review the existing entry and import "+id+" to manage it.")
		return
	}

	var result projectBindings
	response, putErr := r.request(ctx, hub.Request{Method: http.MethodPut, Segments: bindingRoute(project, name)}, &result, http.StatusOK)
	if putErr != nil && !uncertain(response) {
		resp.Diagnostics.AddError("Cannot create System One binding", putErr.Error())
		return
	}
	present, err = r.hasBinding(ctx, project, name)
	if putErr != nil || !result.complete(project) || !slices.Contains(result.Instances, name) {
		detail := "The Hub did not confirm the item PUT. Verify " + id + " before applying again."
		if putErr != nil {
			detail = putErr.Error() + ". " + detail
		}
		if err == nil && present {
			detail += " The entry is visible; review ownership and import it explicitly."
		}
		resp.Diagnostics.AddError("System One binding create outcome unconfirmed", detail)
		return
	}
	if err != nil || !present {
		resp.Diagnostics.AddError("System One binding readback failed",
			fmt.Sprintf("Verify %s before applying again. Membership confirmed: %t. Read error: %v.", id, present, err))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, newBindingState(project, name, caller))...)
}

func (r *bindingResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior bindingModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	project, name, present, err := r.readStoredBinding(ctx, prior)
	if err != nil {
		resp.Diagnostics.AddError("Cannot refresh System One binding", err.Error())
		return
	}
	if !present {
		resp.State.RemoveResource(ctx)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, newBindingState(project, name, prior.Caller.ValueString()))...)
}

func (*bindingResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("System One binding requires replacement", "Changing the project or instance name replaces the binding.")
}

func (r *bindingResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var prior bindingModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	project, name, present, err := r.readStoredBinding(ctx, prior)
	if err != nil {
		resp.Diagnostics.AddError("Cannot check System One binding before delete", err.Error())
		return
	}
	if !present {
		resp.State.RemoveResource(ctx)
		return
	}
	var result projectBindings
	response, deleteErr := r.request(ctx, hub.Request{Method: http.MethodDelete, Segments: bindingRoute(project, name)}, &result, http.StatusOK)
	if deleteErr != nil && !uncertain(response) {
		resp.Diagnostics.AddError("Cannot delete System One binding", deleteErr.Error())
		return
	}
	present, err = r.hasBinding(ctx, project, name)
	// Use a fresh project GET as deletion evidence. The mutation response alone
	// might be incomplete, or a concurrent writer might have added the entry.
	if err != nil || present {
		resp.Diagnostics.AddError("System One binding deletion unconfirmed",
			fmt.Sprintf("Verify %s/%s before another apply. Entry still present: %t. Delete error: %v. Read error: %v.", project, name, present, deleteErr, err))
		return
	}
	resp.State.RemoveResource(ctx)
}

func (r *bindingResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	project, name, ok := strings.Cut(req.ID, "/")
	if !ok || !uuidPattern.MatchString(project) || !validName(name) {
		resp.Diagnostics.AddError("Invalid System One binding import ID", "Use a canonical project UUID followed by a slash and the instance name.")
		return
	}
	caller, err := r.caller(ctx, "")
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify System One binding scope", err.Error())
		return
	}
	present, err := r.hasBinding(ctx, project, name)
	if err != nil {
		resp.Diagnostics.AddError("Cannot import System One binding", err.Error())
		return
	}
	if !present {
		resp.Diagnostics.AddError("No System One binding to import", "The project allowlist does not include that instance.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, newBindingState(project, name, caller))...)
}

func (r *bindingResource) readStoredBinding(ctx context.Context, prior bindingModel) (project, name string, present bool, err error) {
	project, name = prior.ProjectID.ValueString(), prior.Name.ValueString()
	if !uuidPattern.MatchString(project) || !validName(name) || prior.ID.ValueString() != project+"/"+name || prior.Caller.ValueString() == "" {
		return "", "", false, fmt.Errorf("the state does not identify a valid System One binding and caller")
	}
	if _, err := r.caller(ctx, prior.Caller.ValueString()); err != nil {
		return "", "", false, err
	}
	present, err = r.hasBinding(ctx, project, name)
	return project, name, present, err
}

func newBindingState(project, name, caller string) bindingModel {
	return bindingModel{
		ID: types.StringValue(project + "/" + name), ProjectID: types.StringValue(project),
		Name: types.StringValue(name), Caller: types.StringValue(caller),
	}
}
