package jira

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewProjectLinkResource manages the account and access level assigned to a Scion project.
func NewProjectLinkResource() resource.Resource { return &linkResource{} }

type linkResource struct{ clientData }

var _ resource.ResourceWithConfigure = (*linkResource)(nil)
var _ resource.ResourceWithImportState = (*linkResource)(nil)

type linkState struct {
	ID        types.String `tfsdk:"id"`
	ProjectID types.String `tfsdk:"project_id"`
	AccountID types.String `tfsdk:"service_account_id"`
	Access    types.String `tfsdk:"access_level"`
	Updated   types.String `tfsdk:"updated"`
	Status    types.String `tfsdk:"status"`
}

func (p projectJira) linkState(id string) linkState {
	return linkState{ID: types.StringValue(id), ProjectID: types.StringValue(id), AccountID: types.StringValue(p.ServiceAccount.ID),
		Access: types.StringValue(p.AccessLevel), Updated: timeValue(p.Updated), Status: optionalString(p.Status.State)}
}

func projectIDSchema() schema.StringAttribute {
	return schema.StringAttribute{Required: true, Validators: []validator.String{uuidValidator},
		PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}, Description: "Canonical Scion project UUID."}
}

func (*linkResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_jira_link"
}

func (*linkResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Assigns a Jira service account to one Scion project. Writes require an interactive session and hub.jira.update; reads require project.read. Delete individual Jira bindings before destroying the link. Use a single writer: the Hub checks the revision only when a link exists, and deletion has no revision guard.",
		Attributes: map[string]schema.Attribute{
			"id":                 schema.StringAttribute{Computed: true, Description: "Import ID: canonical Scion project UUID."},
			"project_id":         projectIDSchema(),
			"service_account_id": schema.StringAttribute{Required: true, Validators: []validator.String{uuidValidator}},
			"access_level":       schema.StringAttribute{Required: true, Validators: []validator.String{validateString(validAccess, "Use read or read_write.")}},
			"updated":            schema.StringAttribute{Computed: true},
			"status":             schema.StringAttribute{Computed: true},
		},
	}
}

func (r *linkResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.configure(req.ProviderData, &resp.Diagnostics)
}

func (r *linkResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan linkState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := plan.ProjectID.ValueString()
	scope, err := r.currentScope(ctx, id, true)
	if addError(&resp.Diagnostics, "Cannot create Jira project link", err) {
		return
	}
	before, err := r.readProject(ctx, id)
	if addError(&resp.Diagnostics, "Cannot read Jira project", err) {
		return
	}
	if *before.Linked {
		requireImport(&resp.Diagnostics, "Jira project link already exists", "project_id", id)
		return
	}
	if addError(&resp.Diagnostics, "Cannot create Jira project link", before.requirePermission(true)) {
		return
	}
	// In the pinned handler a nonzero timestamp is checked only if a link
	// exists. Use a reserved past timestamp so a concurrent create is not
	// overwritten by PUT's update branch.
	item, err := r.writeLink(ctx, plan, time.Date(1, 1, 1, 0, 0, 1, 0, time.UTC))
	if addError(&resp.Diagnostics, "Cannot confirm Jira project link creation", err) {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, item.linkState(id))...)
	saveScope(ctx, resp.Private, scope, &resp.Diagnostics)
}

func (r *linkResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state linkState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.ProjectID.ValueString()
	scope, ok := r.checkScope(ctx, req.Private, id, false, &resp.Diagnostics)
	if !ok {
		return
	}
	item, err := r.readProject(ctx, id)
	if addError(&resp.Diagnostics, "Cannot read Jira project link", err) {
		return
	}
	if !*item.Linked {
		resp.State.RemoveResource(ctx)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, item.linkState(id))...)
	saveScope(ctx, resp.Private, scope, &resp.Diagnostics)
}

func (r *linkResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, before linkState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &before)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := before.ProjectID.ValueString()
	_, ok := r.checkScope(ctx, req.Private, id, true, &resp.Diagnostics)
	if !ok {
		return
	}
	current, err := r.readProject(ctx, id)
	if addError(&resp.Diagnostics, "Cannot read Jira project", err) {
		return
	}
	if !sameLink(current, before) {
		resp.Diagnostics.AddError("Cannot update Jira project link", changed)
		return
	}
	if addError(&resp.Diagnostics, "Cannot update Jira project link", current.requirePermission(true)) {
		return
	}
	item, err := r.writeLink(ctx, plan, *current.Updated)
	if addError(&resp.Diagnostics, "Cannot confirm Jira project link update", err) {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, item.linkState(id))...)
}

func sameLink(current projectJira, before linkState) bool {
	return *current.Linked && current.ServiceAccount.ID == before.AccountID.ValueString() &&
		current.AccessLevel == before.Access.ValueString() && timeValue(current.Updated) == before.Updated
}

func (r *linkResource) writeLink(ctx context.Context, plan linkState, updated time.Time) (projectJira, error) {
	id := plan.ProjectID.ValueString()
	body := map[string]any{"service_account_id": plan.AccountID.ValueString(), "access_level": plan.Access.ValueString(), "updated": updated}
	var reply projectJira
	if err := r.request(ctx, http.MethodPut, projectRoute(id), body, &reply, http.StatusOK); err != nil {
		return reply, err
	}
	item, err := r.readProject(ctx, id)
	if err != nil {
		return item, recovery(id, err)
	}
	if reply.valid() != nil || !*reply.Linked || !*item.Linked || item.ServiceAccount.ID != plan.AccountID.ValueString() ||
		reply.ServiceAccount.ID != item.ServiceAccount.ID || item.AccessLevel != plan.Access.ValueString() ||
		reply.AccessLevel != item.AccessLevel || !item.Updated.Equal(*reply.Updated) {
		return item, recovery(id, errors.New("The project readback did not match the requested Jira link."))
	}
	return item, nil
}

func (r *linkResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var before linkState
	resp.Diagnostics.Append(req.State.Get(ctx, &before)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := before.ProjectID.ValueString()
	_, ok := r.checkScope(ctx, req.Private, id, true, &resp.Diagnostics)
	if !ok {
		return
	}
	current, err := r.readProject(ctx, id)
	if addError(&resp.Diagnostics, "Cannot read Jira project", err) || !*current.Linked {
		return
	}
	if !sameLink(current, before) {
		resp.Diagnostics.AddError("Cannot delete Jira project link", changed)
		return
	}
	if addError(&resp.Diagnostics, "Cannot delete Jira project link", current.requirePermission(true)) {
		return
	}
	if len(current.Bindings) != 0 {
		resp.Diagnostics.AddError("Jira project link still has bindings", "Remove individual Jira project bindings before deleting the link. Deleting the link would also delete its bindings.")
		return
	}
	err = r.request(ctx, http.MethodDelete, projectRoute(id), nil, nil, http.StatusNoContent)
	if addError(&resp.Diagnostics, "Cannot delete Jira project link", err) {
		return
	}
	item, err := r.readProject(ctx, id)
	if !addError(&resp.Diagnostics, "Cannot confirm Jira project link deletion", err) && *item.Linked {
		resp.Diagnostics.AddError("Cannot confirm Jira project link deletion", "The Hub still reports a link for this project.")
	}
}

func (r *linkResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !validUUID(req.ID) {
		resp.Diagnostics.AddError("Invalid Jira project link import ID", "Use the canonical Scion project UUID.")
		return
	}
	scope, err := r.currentScope(ctx, req.ID, false)
	if addError(&resp.Diagnostics, "Cannot verify Jira caller", err) {
		return
	}
	item, err := r.readProject(ctx, req.ID)
	if addError(&resp.Diagnostics, "Cannot import Jira project link", err) {
		return
	}
	if !*item.Linked {
		resp.Diagnostics.AddError("Cannot import Jira project link", "The Hub reports no Jira link for this project.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, item.linkState(req.ID))...)
	saveScope(ctx, resp.Private, scope, &resp.Diagnostics)
}
