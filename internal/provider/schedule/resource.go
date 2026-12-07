package schedule

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	pathProject    = path.Root("project_id")
	pathID         = path.Root("id")
	pathScheduleID = path.Root("schedule_id")
)

// NewResource returns the recurring schedule resource.
func NewResource() resource.Resource { return &scheduleResource{} }

type scheduleResource struct{ clientConfig }

var (
	_ resource.ResourceWithConfigure      = (*scheduleResource)(nil)
	_ resource.ResourceWithImportState    = (*scheduleResource)(nil)
	_ resource.ResourceWithValidateConfig = (*scheduleResource)(nil)
)

type resourceState struct {
	scheduleState
	binding
	Payload types.String `tfsdk:"payload_json"`
}

func (s resourceState) address() address {
	return address{project: s.Project.ValueString(), id: s.ID.ValueString()}
}

func (s resourceState) definition() definition {
	zone := s.Zone.ValueString()
	if s.Zone.IsNull() {
		zone = "UTC"
	}
	return definition{s.Name.ValueString(), s.Cron.ValueString(), &zone, s.EventType.ValueString(), s.Payload.ValueString()}
}

func managedState(remote remoteSchedule, scope binding, preferred types.String) resourceState {
	payload := types.StringValue(remote.Payload)
	if !preferred.IsNull() && !preferred.IsUnknown() && equalPayload(remote.EventType, remote.Payload, preferred.ValueString()) {
		payload = preferred
	}
	return resourceState{scheduleState: remote.state(), binding: scope, Payload: payload}
}

func (*scheduleResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_schedule"
}

func (*scheduleResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	attrs := make(map[string]schema.Attribute)
	for _, name := range metadataStrings {
		attrs[name] = schema.StringAttribute{Computed: true}
	}
	for _, name := range metadataCounters {
		attrs[name] = schema.Int64Attribute{Computed: true}
	}
	for _, name := range []string{"hub_fingerprint", "principal_fingerprint", "principal_kind"} {
		attrs[name] = schema.StringAttribute{Computed: true}
	}
	attrs["project_id"] = schema.StringAttribute{
		Required: true, Description: "Canonical UUID of the Hub project.",
		PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
	}
	attrs["name"] = schema.StringAttribute{Required: true}
	attrs["cron_expr"] = schema.StringAttribute{Required: true, Description: "Standard five-field cron expression without a time zone prefix."}
	attrs["time_zone"] = schema.StringAttribute{
		Optional: true, Computed: true, Default: stringdefault.StaticString("UTC"),
		Description: "IANA time zone for cron evaluation. Defaults to UTC.",
	}
	attrs["event_type"] = schema.StringAttribute{Required: true, Description: "The managed event type: message or dispatch_agent."}
	attrs["payload_json"] = schema.StringAttribute{
		Required: true, Sensitive: true,
		Description: "Non-secret JSON definition. Message keys: agentId, agentName, message, interrupt, plain, wake. Dispatch keys: agentName, template, task, branch, noAuth. Terraform persists this value in state. Do not include secrets.",
	}
	resp.Schema = schema.Schema{
		Description: "Manages a recurring schedule. Requires a Hub user who can read their identity and the project. The Hub creates the schedule active. Status is observed; use explicit actions to run, pause or resume. The pinned Hub has no client-side revision precondition. Use one writer per schedule.",
		Attributes:  attrs,
	}
}

func (r *scheduleResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.configure(req.ProviderData, &resp.Diagnostics)
}

func (*scheduleResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config resourceState
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !config.Project.IsNull() && !config.Project.IsUnknown() && !validUUID(config.Project.ValueString()) {
		resp.Diagnostics.AddAttributeError(pathProject, "Invalid project UUID", "Use the canonical lowercase UUID.")
	}
	for _, field := range []types.String{config.Name, config.Cron, config.Zone, config.EventType, config.Payload} {
		if field.IsUnknown() {
			return
		}
	}
	validateDefinition(config.definition(), &resp.Diagnostics)
}

func validateDefinition(def definition, diagnostics *diag.Diagnostics) {
	var validation *definitionError
	if err := def.validate(); errors.As(err, &validation) {
		diagnostics.AddAttributeError(path.Root(validation.attribute), "Invalid schedule definition", validation.detail)
	}
}

func (r *scheduleResource) getManaged(ctx context.Context, a address) (remoteSchedule, error) {
	var item remoteSchedule
	_, err := getSchedule(ctx, r.client, a, &item)
	if err != nil {
		return item, err
	}
	return item, item.checkManaged(a)
}

func (item remoteSchedule) checkManaged(a address) error {
	if err := item.check(a); err != nil {
		return err
	}
	if item.Status == "deleted" {
		return errors.New("the Hub returned a deleted schedule instead of a manageable definition")
	}
	if err := item.definition().validate(); err != nil {
		return fmt.Errorf("the Hub definition cannot be represented safely: %w", err)
	}
	return nil
}

func (r *scheduleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan resourceState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	a := address{project: plan.Project.ValueString()}
	if !validUUID(a.project) {
		resp.Diagnostics.AddAttributeError(pathProject, "Invalid project UUID", "Use the canonical lowercase UUID.")
	}
	desired := plan.definition()
	validateDefinition(desired, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	scope, err := currentBinding(ctx, r.client, a.project, nil)
	if err != nil {
		addError(&resp.Diagnostics, "Cannot verify schedule scope", a, err)
		return
	}
	var created remoteSchedule
	reply, err := request(ctx, r.client, hub.Request{Method: http.MethodPost, Segments: a.segments(), Body: desired}, &created, http.StatusCreated)
	if err != nil {
		if uncertainWrite(reply, err) || reply.StatusCode == http.StatusConflict {
			err = r.resolveCreate(ctx, a, desired, err)
		}
		addError(&resp.Diagnostics, "Cannot create schedule", a, err)
		return
	}
	if !validUUID(created.ID) || created.Project != a.project {
		addError(&resp.Diagnostics, "Cannot verify created schedule", a,
			r.resolveCreate(ctx, a, desired, errors.New("HTTP 201 did not identify a schedule in the requested project")))
		return
	}
	a.id = created.ID
	var item remoteSchedule
	read, err := getSchedule(ctx, r.client, a, &item)
	if err == nil {
		err = item.checkManaged(a)
	}
	if err != nil {
		if (read.StatusCode == 0 || read.StatusCode >= 500) &&
			created.checkManaged(a) == nil && desired.matches(created.definition()) {
			// A matching scoped 201 proves creation. Record its ID so an
			// unavailable follow-up read cannot cause a second create.
			resp.Diagnostics.Append(resp.State.Set(ctx, managedState(created, scope, plan.Payload))...)
			resp.Diagnostics.AddWarning("Created schedule could not be refreshed", fmt.Sprintf("The Hub created %s, but the follow-up GET failed: %s. Verify this schedule before changing it.", a, err))
			return
		}
		addError(&resp.Diagnostics, "Cannot verify created schedule", a, fmt.Errorf("%w. Verify the schedule and import this scoped ID before creating it again", err))
		return
	}
	if !desired.matches(item.definition()) {
		addError(&resp.Diagnostics, "Created schedule differs from the plan", a, errors.New("the read-back definition differs. Inspect and import this scoped ID before creating it again"))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, managedState(item, scope, plan.Payload))...)
}

func (r *scheduleResource) resolveCreate(ctx context.Context, a address, desired definition, cause error) error {
	items, scope, err := listSchedules(ctx, r.client, a, desired.Name)
	if err != nil {
		return fmt.Errorf("%w. The candidate search failed: %s. Confirm absence or explicitly import before applying again", cause, err)
	}
	if scope != "" {
		return fmt.Errorf("%w. The candidate search did not have project-wide visibility. Confirm absence or explicitly import before applying again", cause)
	}
	var candidates []string
	for _, item := range items {
		if item.Name != desired.Name {
			continue
		}
		candidate := address{project: a.project, id: item.ID}
		found, err := r.getManaged(ctx, candidate)
		match := "definition could not be verified"
		if err == nil {
			match = "different definition"
			if desired.matches(found.definition()) {
				match = "matching definition, ownership unverified"
			}
		}
		candidates = append(candidates, candidate.String()+" ("+match+")")
	}
	if len(candidates) == 0 {
		return fmt.Errorf("%w. No candidate was found; this does not prove the POST failed. Confirm absence before applying again", cause)
	}
	return fmt.Errorf("%w. Candidate import ID(s): %s. Verify ownership before importing; the provider did not adopt or recreate a schedule", cause, strings.Join(candidates, ", "))
}

func (r *scheduleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state resourceState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	a, err := r.verifyState(ctx, state)
	if err != nil {
		addError(&resp.Diagnostics, "Cannot verify schedule scope", a, err)
		return
	}
	item, err := r.getManaged(ctx, a)
	if err != nil {
		if err = confirmAbsent(ctx, r.client, a, err); err != nil {
			addError(&resp.Diagnostics, "Cannot refresh schedule; retaining state", a, err)
		} else {
			resp.State.RemoveResource(ctx)
		}
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, managedState(item, state.binding, state.Payload))...)
}

func (r *scheduleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	project, id, ok := strings.Cut(req.ID, "/")
	if !ok || !validUUID(project) || !validUUID(id) {
		resp.Diagnostics.AddError("Invalid schedule import ID", "Use the canonical lowercase projectUUID/scheduleUUID form.")
		return
	}
	a := address{project, id}
	scope, err := currentBinding(ctx, r.client, project, nil)
	if err != nil {
		addError(&resp.Diagnostics, "Cannot verify schedule import scope", a, err)
		return
	}
	item, err := r.getManaged(ctx, a)
	if err != nil {
		addError(&resp.Diagnostics, "Cannot import schedule", a, err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, managedState(item, scope, types.StringNull()))...)
}

func (r *scheduleResource) verifyState(ctx context.Context, state resourceState) (address, error) {
	a := state.address()
	if !validUUID(a.project) || !validUUID(a.id) {
		return address{}, errors.New("state lacks canonical project and schedule UUIDs")
	}
	_, err := currentBinding(ctx, r.client, a.project, &state.binding)
	return a, err
}

func (r *scheduleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var state, plan resourceState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	desired := plan.definition()
	validateDefinition(desired, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	a, err := r.verifyState(ctx, state)
	if err != nil {
		addError(&resp.Diagnostics, "Cannot verify schedule scope", a, err)
		return
	}
	if a.project != plan.Project.ValueString() {
		addError(&resp.Diagnostics, "Cannot move a schedule to another project", a, errors.New("a project change requires replacement"))
		return
	}
	before, err := r.getManaged(ctx, a)
	if err != nil {
		addError(&resp.Diagnostics, "Cannot read schedule before update", a, err)
		return
	}
	if !state.definition().matches(before.definition()) {
		addError(&resp.Diagnostics, "Schedule definition changed outside Terraform", a, errors.New("refresh and plan again before updating"))
		return
	}
	patch := before.definition().patch(desired)
	if patch == (definition{}) {
		resp.Diagnostics.Append(resp.State.Set(ctx, managedState(before, state.binding, plan.Payload))...)
		return
	}
	var updated remoteSchedule
	reply, writeErr := request(ctx, r.client, hub.Request{Method: http.MethodPatch, Segments: a.segments(), Body: patch}, &updated, http.StatusOK)
	if writeErr == nil {
		writeErr = updated.checkManaged(a)
	}
	if writeErr != nil && !uncertainWrite(reply, writeErr) {
		addError(&resp.Diagnostics, "Cannot update schedule", a, writeErr)
		return
	}
	after, err := r.getManaged(ctx, a)
	if err != nil {
		if writeErr != nil {
			err = fmt.Errorf("%w. Follow-up GET failed: %s", writeErr, err)
		}
		addError(&resp.Diagnostics, "Schedule update could not be confirmed; retaining state", a, err)
		return
	}
	if !desired.matches(after.definition()) {
		if writeErr == nil {
			writeErr = errors.New("the read-back definition differs from the planned definition")
		}
		addError(&resp.Diagnostics, "Schedule update could not be confirmed; retaining state", a, writeErr)
		return
	}
	if writeErr != nil {
		resp.Diagnostics.AddWarning("Schedule update confirmed by read-back", fmt.Sprintf("Schedule %s matches the plan after an uncertain PATCH. No additional write was sent.", a))
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, managedState(after, state.binding, plan.Payload))...)
}

func (r *scheduleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state resourceState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	a, err := r.verifyState(ctx, state)
	if err != nil {
		addError(&resp.Diagnostics, "Cannot verify schedule scope", a, err)
		return
	}
	before, err := r.getManaged(ctx, a)
	if err != nil {
		if err = confirmAbsent(ctx, r.client, a, err); err != nil {
			addError(&resp.Diagnostics, "Cannot verify schedule before deletion; retaining state", a, err)
		}
		return
	}
	if !state.definition().matches(before.definition()) {
		addError(&resp.Diagnostics, "Schedule definition changed outside Terraform", a, errors.New("refresh and plan again before deleting"))
		return
	}
	reply, err := request(ctx, r.client, hub.Request{Method: http.MethodDelete, Segments: a.segments()}, nil, http.StatusNoContent)
	if err == nil {
		return
	}
	if uncertainWrite(reply, err) || reply.StatusCode == http.StatusNotFound {
		_, readErr := r.getManaged(ctx, a)
		if readErr != nil {
			readErr = confirmAbsent(ctx, r.client, a, readErr)
			if readErr == nil {
				return
			}
			err = fmt.Errorf("%w. Follow-up absence check failed: %s", err, readErr)
		}
	}
	addError(&resp.Diagnostics, "Schedule deletion could not be confirmed; retaining state", a, err)
}
