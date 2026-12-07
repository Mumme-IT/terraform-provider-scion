package triggerobservations

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type diagnosticAction[M any] struct {
	client *hub.Client
	name   string
	schema schema.Schema
	run    func(context.Context, *hub.Client, M) (string, error)
}

var _ action.ActionWithConfigure = (*diagnosticAction[struct{}])(nil)

func (a *diagnosticAction[M]) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_trigger_" + a.name
}

func (a *diagnosticAction[M]) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = a.schema
}

func (a *diagnosticAction[M]) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*hub.Client)
	if !ok || client == nil {
		resp.Diagnostics.AddError("Unexpected Scion provider configuration", "Trigger diagnostics require a configured Hub client.")
		return
	}
	a.client = client
}

func (a *diagnosticAction[M]) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var config M
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if a.client == nil {
		resp.Diagnostics.AddError("Hub client not configured", "Configure the Scion provider before invoking trigger diagnostics.")
		return
	}
	message, err := a.run(ctx, a.client, config)
	if err != nil {
		resp.Diagnostics.AddError("Hub trigger diagnostic failed", err.Error())
		return
	}
	resp.SendProgress(action.InvokeProgressEvent{Message: message})
}

type diagnosticInput struct {
	projectInput
	EventID string `tfsdk:"event_id"`
}

func diagnosticAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"project_id": schema.StringAttribute{Required: true, Description: "Hub project UUID."},
		"event_id":   schema.StringAttribute{Required: true, Description: "UUID of an existing trigger event in the project."},
	}
}

type renderInput struct {
	diagnosticInput
	TriggerID   string `tfsdk:"trigger_id"`
	ActionIndex *int64 `tfsdk:"action_index"`
}

// NewTriggerRenderAction returns the trigger render metadata action.
func NewTriggerRenderAction() action.Action {
	attrs := diagnosticAttributes()
	attrs["trigger_id"] = schema.StringAttribute{Required: true, Description: "UUID of an existing trigger in the project."}
	attrs["action_index"] = schema.Int64Attribute{Optional: true, Description: "Zero-based trigger action index. Omit to use the first action."}
	return &diagnosticAction[renderInput]{
		name: "render", schema: schema.Schema{
			Description: "Renders one trigger action against an existing event without executing it. Reports only slot, error, and agent role metadata.",
			Attributes:  attrs,
		},
		run: renderTrigger,
	}
}

type renderResponse struct {
	Slots *struct {
		Task         *struct{}           `json:"task"`
		Name         *struct{}           `json:"name"`
		Branch       *struct{}           `json:"branch"`
		Labels       map[string]struct{} `json:"labels"`
		ReuseMessage *struct{}           `json:"reuseMessage"`
		Message      *struct{}           `json:"message"`
		Body         *struct{}           `json:"body"`
	} `json:"slots"`
	Errors []struct {
		Kind string `json:"kind"`
	} `json:"errors"`
	EffectiveAgentRole *string `json:"effectiveAgentRole"`
	StoredAgentRole    *string `json:"storedAgentRole"`
	AgentRoleSource    *string `json:"agentRoleSource"`
}

var (
	renderErrorKinds = []string{"invalid_payload", "unsupported_action", "invalid_template", "untrusted_var_not_allowed",
		"plain_with_untrusted", "template value missing", "template value rejected"}
	agentRoles  = []string{"none", "readonly", "baseline", "full"}
	roleSources = []string{"explicit", "installation_default", "ladder"}
)

func renderTrigger(ctx context.Context, client *hub.Client, config renderInput) (string, error) {
	if err := validateID(config.EventID, "event_id"); err != nil {
		return "", err
	}
	if err := validateID(config.TriggerID, "trigger_id"); err != nil {
		return "", err
	}
	route, err := config.route("triggers", strings.ToLower(config.TriggerID), "render")
	if err != nil {
		return "", err
	}
	query := url.Values{"eventId": {strings.ToLower(config.EventID)}}
	if index := config.ActionIndex; index != nil {
		if *index < 0 || *index >= 8 {
			return "", errors.New("Specify an action_index from 0 to 7.")
		}
		query.Set("actionIndex", strconv.FormatInt(*index, 10))
	}
	var result renderResponse
	if err := request(ctx, client, hub.Request{Method: http.MethodPost, Segments: route, Query: query}, &result); err != nil {
		return "", err
	}
	if result.Slots == nil || result.Errors == nil {
		return "", errors.New("The Hub returned incomplete render metadata.")
	}
	return result.summary(), nil
}

func (r renderResponse) summary() string {
	var slots []string
	for _, slot := range []struct {
		name   string
		result *struct{}
	}{
		{"task", r.Slots.Task}, {"name", r.Slots.Name}, {"branch", r.Slots.Branch},
		{"reuse_message", r.Slots.ReuseMessage}, {"message", r.Slots.Message}, {"body", r.Slots.Body},
	} {
		if slot.result != nil {
			slots = append(slots, slot.name)
		}
	}
	if len(slots) == 0 {
		slots = append(slots, "none")
	}
	counts := make(map[string]int)
	for _, failure := range r.Errors {
		kind := failure.Kind
		if !slices.Contains(renderErrorKinds, kind) {
			kind = "other"
		}
		counts[kind]++
	}
	var message strings.Builder
	fmt.Fprintf(&message, "Trigger render: slots=%s; label count=%d; errors=%d.",
		strings.Join(slots, ", "), len(r.Slots.Labels), len(r.Errors))
	for _, kind := range renderErrorKinds {
		if count := counts[kind]; count != 0 {
			fmt.Fprintf(&message, " %s=%d.", kind, count)
		}
	}
	if count := counts["other"]; count != 0 {
		fmt.Fprintf(&message, " Other errors=%d.", count)
	}
	for _, field := range []struct {
		label string
		value *string
	}{
		{"Effective agent role", allowed(r.EffectiveAgentRole, agentRoles)},
		{"Stored agent role", allowed(r.StoredAgentRole, agentRoles)},
		{"Agent role source", allowed(r.AgentRoleSource, roleSources)},
	} {
		if field.value != nil {
			fmt.Fprintf(&message, " %s=%s.", field.label, *field.value)
		}
	}
	return message.String()
}

type simulateInput struct {
	diagnosticInput
	TriggerIDs []string `tfsdk:"trigger_ids"`
}

// NewTriggerSimulateAction returns the redacted trigger simulation action.
func NewTriggerSimulateAction() action.Action {
	attrs := diagnosticAttributes()
	attrs["trigger_ids"] = schema.ListAttribute{
		Optional: true, ElementType: types.StringType,
		Description: "Trigger UUIDs to simulate. Omit to use visible active triggers for the event source.",
	}
	return &diagnosticAction[simulateInput]{
		name: "simulate", schema: schema.Schema{
			Description: "Simulates trigger matching for an existing event and reports candidate outcomes without event values. Invocation creates a Hub audit entry and consumes a rate allowance.",
			Attributes:  attrs,
		},
		run: simulateTriggers,
	}
}

type simulateRequest struct {
	EventID       string   `json:"eventId"`
	TriggerIDs    []string `json:"triggerIds,omitempty"`
	IncludeValues bool     `json:"includeValues"`
}

type simulateResponse struct {
	Event struct {
		ID string `json:"id"`
	} `json:"event"`
	Candidates []struct {
		Trigger struct {
			ID string `json:"id"`
		} `json:"trigger"`
		Outcome string `json:"outcome"`
	} `json:"candidates"`
}

var simulationOutcomes = []string{"matched", "no_match", "skipped", "undetermined"}

func simulateTriggers(ctx context.Context, client *hub.Client, config simulateInput) (string, error) {
	if err := validateID(config.EventID, "event_id"); err != nil {
		return "", err
	}
	route, err := config.route("triggers", "simulate")
	if err != nil {
		return "", err
	}
	if len(config.TriggerIDs) > 200 {
		return "", errors.New("Specify at most 200 trigger_ids.")
	}
	body := simulateRequest{EventID: strings.ToLower(config.EventID), IncludeValues: false}
	requested := make(map[string]bool)
	for _, id := range config.TriggerIDs {
		if err := validateID(id, "trigger_ids"); err != nil {
			return "", err
		}
		id = strings.ToLower(id)
		if requested[id] {
			return "", errors.New("Specify distinct trigger_ids.")
		}
		requested[id] = true
		body.TriggerIDs = append(body.TriggerIDs, id)
	}
	var result simulateResponse
	if err := request(ctx, client, hub.Request{Method: http.MethodPost, Segments: route, Body: body}, &result); err != nil {
		return "", err
	}
	if !sameID(result.Event.ID, body.EventID) || result.Candidates == nil ||
		(len(requested) != 0 && len(result.Candidates) != len(requested)) {
		return "", errors.New("The Hub returned incomplete simulation metadata or a different event.")
	}
	seen := make(map[string]bool)
	counts := make(map[string]int)
	var candidates strings.Builder
	for _, candidate := range result.Candidates {
		id := strings.ToLower(candidate.Trigger.ID)
		if !uuidPattern.MatchString(id) || seen[id] || (len(requested) != 0 && !requested[id]) ||
			!slices.Contains(simulationOutcomes, candidate.Outcome) {
			return "", errors.New("The Hub returned an invalid or unexpected simulation candidate.")
		}
		seen[id] = true
		counts[candidate.Outcome]++
		fmt.Fprintf(&candidates, "\n%s: %s", id, candidate.Outcome)
	}
	return fmt.Sprintf("Trigger simulation: %d candidates; matched=%d, no_match=%d, skipped=%d, undetermined=%d.%s",
		len(result.Candidates), counts["matched"], counts["no_match"], counts["skipped"], counts["undetermined"], candidates.String()), nil
}
