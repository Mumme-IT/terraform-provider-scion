package agent

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type model struct {
	ID              types.String `tfsdk:"id"`
	ProjectID       types.String `tfsdk:"project_id"`
	Name            types.String `tfsdk:"name"`
	Slug            types.String `tfsdk:"slug"`
	TemplateID      types.String `tfsdk:"template_id"`
	Labels          types.Map    `tfsdk:"labels"`
	Phase           types.String `tfsdk:"phase"`
	Activity        types.String `tfsdk:"activity"`
	ContainerStatus types.String `tfsdk:"container_status"`
	RuntimeBrokerID types.String `tfsdk:"runtime_broker_id"`
}

func optionalString(value string) types.String {
	if value == "" {
		return types.StringNull()
	}
	return types.StringValue(value)
}

func snapshot(ctx context.Context, row agentRow, diags *diag.Diagnostics) model {
	labels, conversion := types.MapValueFrom(ctx, types.StringType, managedLabels(row.Labels))
	diags.Append(conversion...)
	return model{
		ID: types.StringValue(row.ID), ProjectID: types.StringValue(row.ProjectID),
		Name: types.StringValue(row.Name), Slug: types.StringValue(row.Slug),
		TemplateID: optionalString(row.AppliedConfig.TemplateID), Labels: labels,
		Phase: types.StringValue(row.Phase), Activity: optionalString(row.Activity),
		ContainerStatus: optionalString(row.ContainerStatus), RuntimeBrokerID: optionalString(row.RuntimeBrokerID),
	}
}

type uuidValidator struct{}

func (uuidValidator) Description(context.Context) string {
	return "Must be a nonzero, canonical lowercase UUID."
}

func (v uuidValidator) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v uuidValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() && !validUUID(req.ConfigValue.ValueString()) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid Scion UUID", v.Description(ctx))
	}
}

func configuredClient(data any, diags *diag.Diagnostics) *hub.Client {
	if data == nil {
		return nil
	}
	client, ok := data.(*hub.Client)
	if !ok || client == nil {
		diags.AddError("Unexpected Scion provider configuration", "This operation requires a configured Hub client.")
	}
	return client
}

// NewResource returns the agent definition resource. Destroy is blocked pending
// verification of the Hub's workspace, worktree, and branch deletion effects.
func NewResource() resource.Resource { return &agentResource{} }

type agentResource struct{ client *hub.Client }

var (
	_ resource.ResourceWithConfigure   = (*agentResource)(nil)
	_ resource.ResourceWithImportState = (*agentResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*agentResource)(nil)
)

func (*agentResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_agent"
}

func (*agentResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Provisions an agent without starting it and manages its non-system labels. Lifecycle actions are separate. Destroy is blocked pending verification of workspace deletion effects.",
		Attributes: map[string]schema.Attribute{
			"project_id": schema.StringAttribute{Required: true, Validators: []validator.String{uuidValidator{}}},
			"id":         schema.StringAttribute{Computed: true, Description: "Agent UUID assigned by the Hub."},
			"name": schema.StringAttribute{
				Required:    true,
				Description: "Agent name, set only at creation. New names must be non-reserved canonical slugs of at most 63 characters.",
			},
			"slug": schema.StringAttribute{Computed: true},
			"template_id": schema.StringAttribute{
				Optional: true, Computed: true, Validators: []validator.String{uuidValidator{}},
				Description: "Applied template UUID, set only at creation. If omitted, the Hub resolves the template.",
			},
			"labels": schema.MapAttribute{
				Optional: true, Computed: true, ElementType: types.StringType,
				Description: "Non-system labels. Specify an empty map to clear these labels or omit the map to observe them. Do not put secrets in labels.",
			},
			"phase":             schema.StringAttribute{Computed: true, Description: "Observed lifecycle phase."},
			"activity":          schema.StringAttribute{Computed: true},
			"container_status":  schema.StringAttribute{Computed: true},
			"runtime_broker_id": schema.StringAttribute{Computed: true, Description: "Observed runtime broker UUID. The Hub selects the broker from the project's eligible brokers."},
		},
	}
}

func (r *agentResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configuredClient(req.ProviderData, &resp.Diagnostics)
}

func (*agentResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() {
		return
	}
	if req.Plan.Raw.IsNull() {
		resp.Diagnostics.AddError("Agent deletion is blocked", deleteBlocked)
		return
	}
	var prior, config model
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if !resp.Diagnostics.HasError() && (changedInput(config.ProjectID, prior.ProjectID) ||
		changedInput(config.Name, prior.Name) || changedInput(config.TemplateID, prior.TemplateID)) {
		resp.Diagnostics.AddError("Agent replacement is blocked",
			"Changing the project, name, or configured template requires replacement. "+deleteBlocked)
	}
}

func changedInput(configured, prior types.String) bool {
	return !configured.IsUnknown() && !configured.IsNull() && !configured.Equal(prior)
}

const bindingKey = "agent_scope_v1"

type privateReader interface {
	GetKey(context.Context, string) ([]byte, diag.Diagnostics)
}

type privateWriter interface {
	SetKey(context.Context, string, []byte) diag.Diagnostics
}

func (r *agentResource) boundScope(ctx context.Context, private privateReader, projectID string, diags *diag.Diagnostics) {
	raw, readDiags := private.GetKey(ctx, bindingKey)
	diags.Append(readDiags...)
	if diags.HasError() {
		return
	}
	var binding string
	if json.Unmarshal(raw, &binding) != nil || len(binding) != 64 {
		diags.AddError("Missing or invalid agent scope binding", "Re-import the agent from its verified Hub and project.")
		return
	}
	if _, err := scope(ctx, r.client, projectID, binding); err != nil {
		diags.AddError("Cannot verify agent project scope", err.Error())
	}
}

func record(ctx context.Context, state *tfsdk.State, private privateWriter, binding string, row agentRow, diags *diag.Diagnostics) {
	stateValue := snapshot(ctx, row, diags)
	if diags.HasError() {
		return
	}
	if binding != "" {
		data, _ := json.Marshal(binding)
		diags.Append(private.SetKey(ctx, bindingKey, data)...)
	}
	if !diags.HasError() {
		diags.Append(state.Set(ctx, stateValue)...)
	}
}

func labelsFrom(ctx context.Context, value types.Map, diags *diag.Diagnostics) map[string]string {
	if value.IsNull() || value.IsUnknown() {
		return nil
	}
	labels := map[string]string{}
	diags.Append(value.ElementsAs(ctx, &labels, false)...)
	for key := range labels {
		if !userLabel(key) {
			diags.AddError("Invalid agent label", "Agent labels cannot use empty keys or reserved system keys.")
			break
		}
	}
	return labels
}

func (r *agentResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan model
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	labels := labelsFrom(ctx, plan.Labels, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	name, projectID, templateID := plan.Name.ValueString(), plan.ProjectID.ValueString(), plan.TemplateID.ValueString()
	if !validName(name) {
		resp.Diagnostics.AddError("Invalid name for a new agent", "Use a non-reserved lowercase slug of 1–63 letters, digits, or single internal hyphens. UUIDs are not allowed as names.")
		return
	}
	project, err := scope(ctx, r.client, projectID, "")
	if err == nil {
		err = project.validateWorkspace()
	}
	if err == nil && templateID != "" {
		err = checkTemplate(ctx, r.client, projectID, templateID)
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify agent creation scope", err.Error())
		return
	}

	candidate, err := r.candidate(ctx, projectID, name)
	if err != nil {
		resp.Diagnostics.AddError("Cannot check existing agents before creation", err.Error())
		return
	}
	if candidate != "" {
		resp.Diagnostics.AddError("Agent slug already exists", importCandidate(projectID, candidate))
		return
	}

	// No broker override: the Hub can link an explicitly supplied broker to
	// the project, a mutation owned by the project_provider resource.
	request := provisionRequest{Name: name, ProjectID: projectID, Template: templateID, Labels: labels, ProvisionOnly: true}
	var reply provisionResponse
	err = exchange(ctx, r.client, hub.Request{Method: http.MethodPost, Segments: projectAgents(projectID), Body: request}, http.StatusCreated, &reply)
	if err == nil {
		err = reply.Agent.verify(projectID, "")
	}
	if err == nil && (reply.Error != nil || reply.AlreadyRunning || len(reply.UploadURLs) != 0 || reply.EnvGather != nil ||
		reply.Provisioned == nil || !*reply.Provisioned || !provisionMatches(reply.Agent, request)) {
		err = errors.New("the Hub did not confirm a newly provisioned, unstarted agent with the requested definition")
	}
	if err == nil {
		// The creation response proves the UUID is a recovery candidate even
		// if the follow-up GET fails. It is not safe to adopt without that GET.
		candidate = reply.Agent.ID
		current, readErr := getLiveAgent(ctx, r.client, projectID, reply.Agent.ID)
		if readErr == nil && provisionMatches(current, request) {
			record(ctx, &resp.State, resp.Private, project.binding, current, &resp.Diagnostics)
			if len(reply.Warnings) != 0 {
				resp.Diagnostics.AddWarning("Hub reported agent provisioning warnings", "Verify the agent in the Hub before invoking a lifecycle action.")
			}
			return
		}
		err = readErr
		if err == nil {
			err = errors.New("the requested agent definition and initial phase were not confirmed by the Hub read-back")
		}
	}

	// Never repeat POST or adopt an agent after an unverified outcome. A
	// later apply also checks the slug; the pinned Hub's per-project
	// uniqueness constraint and provision-only collision handler cover races.
	detail := err.Error() + ". The provider did not repeat the create request."
	if candidate == "" && validUUID(reply.Agent.ID) && reply.Agent.ProjectID == projectID && reply.Agent.Slug == name {
		if current, readErr := getLiveAgent(ctx, r.client, projectID, reply.Agent.ID); readErr == nil && current.Slug == name {
			candidate = current.ID
		}
	}
	if candidate == "" && ctx.Err() == nil {
		candidate, _ = r.candidate(ctx, projectID, name)
	}
	if candidate == "" {
		detail += " Verify the project and agent slug in the Hub before retrying Terraform."
	} else {
		detail += " " + importCandidate(projectID, candidate)
	}
	resp.Diagnostics.AddError("Agent creation not verified", detail)
}

func provisionMatches(row agentRow, request provisionRequest) bool {
	return row.live() && row.ProvisionedOnly && !row.pendingLifecycle() && validUUID(row.RuntimeBrokerID) &&
		row.Phase == "created" && row.Name == request.Name && row.Slug == request.Name &&
		(request.Template == "" || row.AppliedConfig.TemplateID == request.Template) &&
		(request.Labels == nil || maps.Equal(managedLabels(row.Labels), request.Labels))
}

func (r *agentResource) candidate(ctx context.Context, projectID, slug string) (string, error) {
	rows, _, err := listAgents(ctx, r.client, projectID)
	if err != nil {
		return "", err
	}
	for _, row := range rows {
		if row.Slug == slug {
			current, err := getLiveAgent(ctx, r.client, projectID, row.ID)
			if err != nil {
				return "", err
			}
			if current.Slug != slug {
				return "", errors.New("the agent slug changed while checking for an existing agent")
			}
			return current.ID, nil
		}
	}
	return "", nil
}

func importCandidate(projectID, id string) string {
	return "If this is the intended agent, review its definition and import it as " + projectID + "/" + id + "."
}

func (r *agentResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior model
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	projectID := prior.ProjectID.ValueString()
	r.boundScope(ctx, req.Private, projectID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	row, err := getLiveAgent(ctx, r.client, projectID, prior.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify agent during refresh", err.Error()+". Terraform retains state because agent absence is not confirmed.")
		return
	}
	record(ctx, &resp.State, resp.Private, "", row, &resp.Diagnostics)
}

func (r *agentResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	projectID, id, found := strings.Cut(req.ID, "/")
	if !found || !validUUID(projectID) || !validUUID(id) {
		resp.Diagnostics.AddError("Invalid agent import ID", "Use projectUUID/agentUUID with canonical lowercase UUIDs.")
		return
	}
	project, err := scope(ctx, r.client, projectID, "")
	if err == nil {
		row, readErr := getLiveAgent(ctx, r.client, projectID, id)
		err = readErr
		if err == nil {
			record(ctx, &resp.State, resp.Private, project.binding, row, &resp.Diagnostics)
			return
		}
	}
	resp.Diagnostics.AddError("Cannot verify agent for import", err.Error())
}

func (r *agentResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var prior, plan model
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	wanted := labelsFrom(ctx, plan.Labels, &resp.Diagnostics)
	previous := labelsFrom(ctx, prior.Labels, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if !plan.ProjectID.Equal(prior.ProjectID) || !plan.Name.Equal(prior.Name) || changedInput(plan.TemplateID, prior.TemplateID) {
		resp.Diagnostics.AddError("Agent replacement is blocked",
			"Changing the project, name, or configured template requires replacement. "+deleteBlocked)
		return
	}
	projectID, id := prior.ProjectID.ValueString(), prior.ID.ValueString()
	r.boundScope(ctx, req.Private, projectID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	current, err := getLiveAgent(ctx, r.client, projectID, id)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify agent before updating labels", err.Error())
		return
	}
	if !sameDefinition(current, prior) || !maps.Equal(managedLabels(current.Labels), previous) {
		resp.Diagnostics.AddError("Agent definition changed since the plan", "Refresh and create a new plan before updating the labels.")
		return
	}
	if wanted == nil || maps.Equal(previous, wanted) {
		record(ctx, &resp.State, resp.Private, "", current, &resp.Diagnostics)
		return
	}
	if current.StateVersion <= 0 {
		resp.Diagnostics.AddError("Missing agent state version", "The Hub did not return a version for the conditional label update.")
		return
	}
	patch := labelPatch{Set: map[string]string{}, StateVersion: current.StateVersion}
	for key, value := range wanted {
		if old, found := previous[key]; !found || old != value {
			patch.Set[key] = value
		}
	}
	for key := range previous {
		if _, retained := wanted[key]; !retained {
			patch.Remove = append(patch.Remove, key)
		}
	}
	slices.Sort(patch.Remove)

	var reply agentRow
	err = exchange(ctx, r.client, hub.Request{Method: http.MethodPatch, Segments: append(agentPath(id), "labels"), Body: patch}, http.StatusOK, &reply)
	if err == nil {
		err = reply.verify(projectID, id)
	}
	if err == nil && (!reply.live() || !sameDefinition(reply, prior) || !maps.Equal(managedLabels(reply.Labels), wanted)) {
		err = errors.New("the Hub did not acknowledge the requested label change")
	}
	if err == nil {
		current, err = getLiveAgent(ctx, r.client, projectID, id)
		if err == nil && (!sameDefinition(current, prior) || !maps.Equal(managedLabels(current.Labels), wanted)) {
			err = errors.New("the Hub read-back did not confirm the requested label change")
		}
	}
	if err != nil {
		resp.Diagnostics.AddError("Agent label update not verified", err.Error()+". The provider did not repeat the update. Refresh before trying again.")
		return
	}
	record(ctx, &resp.State, resp.Private, "", current, &resp.Diagnostics)
}

func sameDefinition(row agentRow, state model) bool {
	return row.Name == state.Name.ValueString() && row.Slug == state.Slug.ValueString() &&
		row.AppliedConfig.TemplateID == state.TemplateID.ValueString()
}

const deleteBlocked = "Scion agent deletion can affect workspaces, worktrees, and branches. Terraform did not send a delete request and retains the agent in state."

func (*agentResource) Delete(_ context.Context, _ resource.DeleteRequest, resp *resource.DeleteResponse) {
	resp.Diagnostics.AddError("Agent deletion is blocked", deleteBlocked)
}
