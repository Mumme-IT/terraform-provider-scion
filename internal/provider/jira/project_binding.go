package jira

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewProjectBindingResource manages one Jira project bound to a Scion project.
func NewProjectBindingResource() resource.Resource { return &bindingResource{} }

type bindingResource struct{ clientData }

var _ resource.ResourceWithConfigure = (*bindingResource)(nil)
var _ resource.ResourceWithImportState = (*bindingResource)(nil)

type bindingState struct {
	ID            types.String `tfsdk:"id"`
	ProjectID     types.String `tfsdk:"project_id"`
	JiraProjectID types.String `tfsdk:"jira_project_id"`
	Key           types.String `tfsdk:"jira_project_key"`
	BindingID     types.String `tfsdk:"binding_id"`
	CloudID       types.String `tfsdk:"cloud_id"`
	Status        types.String `tfsdk:"status"`
}

func (b binding) state(project, priorKey string) bindingState {
	key := b.JiraProjectKey
	if strings.EqualFold(key, priorKey) {
		key = priorKey
	}
	return bindingState{ID: types.StringValue(project + "/" + b.JiraProjectID), ProjectID: types.StringValue(project),
		JiraProjectID: types.StringValue(b.JiraProjectID), Key: types.StringValue(key), BindingID: types.StringValue(b.ID),
		CloudID: types.StringValue(b.CloudID), Status: types.StringValue(b.State)}
}

func (*bindingResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_jira_binding"
}

func (*bindingResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Binds one Jira project to an existing Scion project link. Requires project.read to refresh and an interactive session with project.update or hub.jira.update to write. Destroy removes only the named binding by Jira project ID. Use a single writer per binding because deletion has no revision guard.",
		Attributes: map[string]schema.Attribute{
			"id":              schema.StringAttribute{Computed: true, Description: "Import ID: Scion project UUID followed by a slash and the numeric Jira project ID."},
			"project_id":      projectIDSchema(),
			"jira_project_id": schema.StringAttribute{Computed: true, Description: "Stable project identifier from Jira, not the Scion binding UUID."},
			"jira_project_key": schema.StringAttribute{Required: true, PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators: []validator.String{validateString(jiraKeyPattern.MatchString, "Use a Jira project key starting with an ASCII letter, then up to 63 ASCII letters, digits or underscores.")}},
			"binding_id": schema.StringAttribute{Computed: true, Description: "Scion UUID that identifies the binding row."},
			"cloud_id":   schema.StringAttribute{Computed: true, Description: "Jira Cloud site that owns this binding."},
			"status":     schema.StringAttribute{Computed: true},
		},
	}
}

func (r *bindingResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.configure(req.ProviderData, &resp.Diagnostics)
}

func (r *bindingResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan bindingState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, key := plan.ProjectID.ValueString(), plan.Key.ValueString()
	scope, err := r.currentScope(ctx, id, true)
	if addError(&resp.Diagnostics, "Cannot create Jira binding", err) {
		return
	}
	before, err := r.readProject(ctx, id)
	if addError(&resp.Diagnostics, "Cannot read Jira project", err) {
		return
	}
	if !*before.Linked || !*before.SiteConfigured || !*before.CloudIDResolved {
		resp.Diagnostics.AddError("Cannot create Jira binding", "Set up the project link and resolve the Jira Cloud site before binding a Jira project.")
		return
	}
	if addError(&resp.Diagnostics, "Cannot create Jira binding", before.requirePermission(false)) {
		return
	}
	for _, row := range before.Bindings {
		if strings.EqualFold(row.JiraProjectKey, key) {
			requireImport(&resp.Diagnostics, "Jira project binding already exists", "jira_project_key", id+"/"+row.JiraProjectID)
			return
		}
	}
	var reply struct {
		Binding binding `json:"binding"`
		Created *bool   `json:"created"`
		Updated *bool   `json:"updated"`
	}
	code, err := r.exchange(ctx, http.MethodPost, append(projectRoute(id), "bindings"), map[string]string{"jira_project_key": key}, &reply, http.StatusCreated, http.StatusOK)
	if addError(&resp.Diagnostics, "Cannot create Jira binding", err) {
		return
	}
	row := reply.Binding
	if !row.valid() {
		resp.Diagnostics.AddError("Cannot confirm Jira binding identity", unconfirmed)
		return
	}
	importID := id + "/" + row.JiraProjectID
	if code == http.StatusOK && reply.Created != nil && reply.Updated != nil && !*reply.Created {
		requireImport(&resp.Diagnostics, "The Hub returned an existing Jira binding", "jira_project_key", importID)
		return
	}
	if code != http.StatusCreated || reply.Created == nil || reply.Updated == nil || !*reply.Created || *reply.Updated {
		addError(&resp.Diagnostics, "Cannot confirm Jira binding creation", recovery(importID, errors.New("Unexpected binding creation status.")))
		return
	}
	p, err := r.readProject(ctx, id)
	if err != nil {
		addError(&resp.Diagnostics, "Cannot confirm Jira binding creation", recovery(importID, err))
		return
	}
	item := p.binding(row.JiraProjectID)
	if item.ID != row.ID || item.CloudID != row.CloudID || item.CloudID != before.CloudID ||
		!strings.EqualFold(item.JiraProjectKey, key) || item.State != "ok" {
		addError(&resp.Diagnostics, "Cannot confirm Jira binding creation", recovery(importID, errors.New("The readback did not confirm the requested binding on the same Jira Cloud site.")))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, item.state(id, key))...)
	saveScope(ctx, resp.Private, scope, &resp.Diagnostics)
}

func (r *bindingResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var before bindingState
	resp.Diagnostics.Append(req.State.Get(ctx, &before)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := before.ProjectID.ValueString()
	scope, ok := r.checkScope(ctx, req.Private, id, false, &resp.Diagnostics)
	if !ok {
		return
	}
	p, err := r.readProject(ctx, id)
	if addError(&resp.Diagnostics, "Cannot read Jira project binding", err) {
		return
	}
	item := p.binding(before.JiraProjectID.ValueString())
	if item.ID == "" {
		resp.State.RemoveResource(ctx)
		return
	}
	if !sameBinding(item, before) {
		resp.Diagnostics.AddError("Cannot confirm Jira project binding identity", "The Jira project ID now identifies a different binding or Cloud site. Check the target before re-importing.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, item.state(id, before.Key.ValueString()))...)
	saveScope(ctx, resp.Private, scope, &resp.Diagnostics)
}

func (*bindingResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Jira project binding cannot be updated", "Changes to the project or Jira project key require replacement.")
}

func sameBinding(item binding, before bindingState) bool {
	return item.ID == before.BindingID.ValueString() && item.CloudID == before.CloudID.ValueString()
}

func (r *bindingResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var before bindingState
	resp.Diagnostics.Append(req.State.Get(ctx, &before)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, jiraID := before.ProjectID.ValueString(), before.JiraProjectID.ValueString()
	_, ok := r.checkScope(ctx, req.Private, id, true, &resp.Diagnostics)
	if !ok {
		return
	}
	p, err := r.readProject(ctx, id)
	if addError(&resp.Diagnostics, "Cannot read Jira project binding", err) {
		return
	}
	item := p.binding(jiraID)
	if item.ID == "" {
		return
	}
	if !sameBinding(item, before) {
		resp.Diagnostics.AddError("Cannot delete Jira project binding", changed)
		return
	}
	if addError(&resp.Diagnostics, "Cannot delete Jira project binding", p.requirePermission(false)) {
		return
	}
	err = r.request(ctx, http.MethodDelete, append(projectRoute(id), "bindings", jiraID), nil, nil, http.StatusNoContent)
	if addError(&resp.Diagnostics, "Cannot delete Jira project binding", err) {
		return
	}
	p, err = r.readProject(ctx, id)
	if !addError(&resp.Diagnostics, "Cannot confirm Jira project binding deletion", err) && p.binding(jiraID).ID != "" {
		resp.Diagnostics.AddError("Cannot confirm Jira project binding deletion", "The Jira project ID is still bound.")
	}
}

func (r *bindingResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	id, jiraID, ok := strings.Cut(req.ID, "/")
	if !ok || !validUUID(id) || !jiraIDPattern.MatchString(jiraID) {
		resp.Diagnostics.AddError("Invalid Jira binding import ID", "Use the canonical Scion project UUID and numeric Jira project ID, separated by a slash.")
		return
	}
	scope, err := r.currentScope(ctx, id, false)
	if addError(&resp.Diagnostics, "Cannot verify Jira caller", err) {
		return
	}
	p, err := r.readProject(ctx, id)
	if addError(&resp.Diagnostics, "Cannot import Jira project binding", err) {
		return
	}
	item := p.binding(jiraID)
	if item.ID == "" {
		resp.Diagnostics.AddError("Cannot import Jira project binding", "The Jira project ID is absent from the complete project response.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, item.state(id, ""))...)
	saveScope(ctx, resp.Private, scope, &resp.Diagnostics)
}
