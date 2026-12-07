package projectsettings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	policyName = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	uuidSlug   = regexp.MustCompile(`^(?:[0-9a-f]{32}|[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})$`)
	stepID     = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
)

// These are the baseline on_failed_reasons keys for CEL-only chains.
var failureReasons = []string{
	"body_truncated", "budget_exhausted", "canceled", "chain_unsupported",
	"compile_error", "consumer_not_registered", "cost_limit", "dialect_not_allowed",
	"empty_consumer", "facts_unavailable", "invalid_compiled_program", "io_not_allowed",
	"missing_input", "policy_cap_exceeded", "runtime", "system_one_cap_exceeded",
	"timeout", "type", "uninitialized_program", "unknown_dialect", "unsupported_dialect",
}

type policyDefinition struct {
	Name              string            `json:"name"`
	Description       string            `json:"description,omitempty"`
	Enabled           *bool             `json:"enabled"`
	Mode              string            `json:"mode"`
	Scope             policyScope       `json:"scope"`
	Steps             []policyStep      `json:"steps"`
	OnUncertain       string            `json:"on_uncertain,omitempty"`
	OnFailed          string            `json:"on_failed"`
	OnFailedReasons   map[string]string `json:"on_failed_reasons,omitempty"`
	RejectReason      string            `json:"reject_reason,omitempty"`
	RejectRemediation string            `json:"reject_remediation,omitempty"`
}

type policyScope struct {
	Surfaces []string `json:"surfaces"`
	Sender   struct {
		AgentIDs  []string `json:"agent_ids,omitempty"`
		AllAgents bool     `json:"all_agents,omitempty"`
	} `json:"sender"`
	Recipient struct {
		AgentIDs []string `json:"agent_ids,omitempty"`
	} `json:"recipient"`
}

type policyStep struct {
	ID          string `json:"id" tfsdk:"step_id"`
	Role        string `json:"role" tfsdk:"role"`
	Dialect     string `json:"dialect" tfsdk:"dialect"`
	Expr        string `json:"expr" tfsdk:"expr"`
	Reason      string `json:"reason,omitempty" tfsdk:"reason"`
	Remediation string `json:"remediation,omitempty" tfsdk:"remediation"`
}

type policyIdentity struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
}

type policySnapshot struct {
	policyIdentity
	policyDefinition
	Revision       int64           `json:"revision"`
	CreatedAt      json.RawMessage `json:"created_at"`
	UpdatedAt      json.RawMessage `json:"updated_at"`
	CreatedBy      json.RawMessage `json:"created_by"`
	UpdatedBy      json.RawMessage `json:"updated_by"`
	Coverage       json.RawMessage `json:"coverage"`
	ChainAuthoring json.RawMessage `json:"chain_authoring"`
	Capabilities   json.RawMessage `json:"_capabilities"`
	SystemOneRefs  []string        `json:"system_one_refs"`
}

func decodePolicy(raw json.RawMessage, project, id string) (policySnapshot, error) {
	var out policySnapshot
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&out); err != nil {
		return policySnapshot{}, errors.New("the Hub returned an unsupported message policy definition")
	}
	if out.ProjectID != project || !isUUID(out.ID) || (id != "" && out.ID != id) || out.Revision <= 0 {
		return policySnapshot{}, errors.New("the Hub did not confirm the requested policy UUID, project or revision")
	}
	if len(out.SystemOneRefs) != 0 {
		return policySnapshot{}, errors.New("message policies that use System One are not supported")
	}
	if err := out.policyDefinition.validate(); err != nil {
		return policySnapshot{}, err
	}
	out.policyDefinition.normalize()
	return out, nil
}

func (d policyDefinition) validate() error {
	if !policyName.MatchString(d.Name) || len(d.Name) > 63 || uuidSlug.MatchString(d.Name) || d.Name == "test" || d.Name == "decisions" {
		return errors.New("use a nonreserved policy slug of at most 63 lowercase letters, digits or single hyphens")
	}
	if d.Enabled == nil || !validMode(d.Mode) || !validOutcome(d.OnFailed) ||
		(d.OnUncertain != "" && !validOutcome(d.OnUncertain)) {
		return errors.New("the policy must define enabled, a valid mode and valid fallback outcomes")
	}
	for reason, outcome := range d.OnFailedReasons {
		if !slices.Contains(failureReasons, reason) || !validOutcome(outcome) {
			return errors.New("map only baseline CEL failure reasons to admit or reject")
		}
	}
	if len(d.Scope.Surfaces) == 0 || slices.ContainsFunc(d.Scope.Surfaces, func(s string) bool { return !validSurface(s) }) {
		return errors.New("configure at least one baseline-covered message policy surface")
	}
	for _, ids := range [][]string{d.Scope.Sender.AgentIDs, d.Scope.Recipient.AgentIDs} {
		if slices.ContainsFunc(ids, func(id string) bool { return !isUUID(id) }) {
			return errors.New("sender and recipient agent selectors must use canonical UUIDs")
		}
	}
	if len(d.Scope.Recipient.AgentIDs) > 0 && !slices.Contains(d.Scope.Surfaces, "agent_dm") && !slices.Contains(d.Scope.Surfaces, "mention_delivery") {
		return errors.New("recipient agent selectors require an agent-recipient surface")
	}
	if len(d.Steps) < 1 || len(d.Steps) > 8 {
		return errors.New("a supported message policy contains one to eight ordered CEL steps")
	}
	seen := make(map[string]bool)
	for _, step := range d.Steps {
		if !stepID.MatchString(step.ID) || seen[step.ID] || step.Dialect != "cel" ||
			(step.Role != "guard" && step.Role != "violation") || strings.TrimSpace(step.Expr) == "" {
			return errors.New("use distinct step IDs and nonempty CEL expressions in guard or violation steps")
		}
		seen[step.ID] = true
	}
	return nil
}

func (d *policyDefinition) normalize() {
	for _, values := range []*[]string{&d.Scope.Surfaces, &d.Scope.Sender.AgentIDs, &d.Scope.Recipient.AgentIDs} {
		slices.Sort(*values)
		*values = slices.Compact(*values)
		if len(*values) == 0 {
			*values = nil
		}
	}
	if len(d.OnFailedReasons) == 0 {
		d.OnFailedReasons = nil
	}
}

func (d policyDefinition) fields() map[string]any {
	reasons := d.OnFailedReasons
	if reasons == nil {
		reasons = map[string]string{}
	}
	return map[string]any{
		"name": d.Name, "description": d.Description, "enabled": *d.Enabled, "mode": d.Mode,
		"scope": d.Scope, "steps": d.Steps, "on_uncertain": d.OnUncertain, "on_failed": d.OnFailed,
		"on_failed_reasons": reasons, "reject_reason": d.RejectReason, "reject_remediation": d.RejectRemediation,
	}
}

type policyModel struct {
	ProjectID         string       `tfsdk:"project_id"`
	ID                types.String `tfsdk:"id"`
	Revision          types.Int64  `tfsdk:"revision"`
	Name              string       `tfsdk:"name"`
	Description       string       `tfsdk:"description"`
	Enabled           bool         `tfsdk:"enabled"`
	Mode              string       `tfsdk:"mode"`
	Surfaces          []string     `tfsdk:"surfaces"`
	SenderAgentIDs    []string     `tfsdk:"sender_agent_ids"`
	AllSenders        bool         `tfsdk:"all_senders"`
	RecipientAgentIDs []string     `tfsdk:"recipient_agent_ids"`
	Steps             []policyStep `tfsdk:"steps"`
	OnUncertain       string       `tfsdk:"on_uncertain"`
	OnFailed          string       `tfsdk:"on_failed"`
	OnFailedReasons   types.Map    `tfsdk:"on_failed_reasons"`
	RejectReason      string       `tfsdk:"reject_reason"`
	RejectRemediation string       `tfsdk:"reject_remediation"`
}

func (m policyModel) definition(ctx context.Context, diags *diag.Diagnostics) policyDefinition {
	var reasons map[string]string
	diags.Append(m.OnFailedReasons.ElementsAs(ctx, &reasons, false)...)
	out := policyDefinition{Name: m.Name, Description: m.Description, Mode: m.Mode, Enabled: &m.Enabled,
		Steps: m.Steps, OnUncertain: m.OnUncertain, OnFailed: m.OnFailed, OnFailedReasons: reasons,
		RejectReason: m.RejectReason, RejectRemediation: m.RejectRemediation}
	out.Scope.Surfaces, out.Scope.Sender.AgentIDs = m.Surfaces, m.SenderAgentIDs
	out.Scope.Sender.AllAgents, out.Scope.Recipient.AgentIDs = m.AllSenders, m.RecipientAgentIDs
	if err := out.validate(); err != nil {
		diags.AddError("Unsupported message policy definition", err.Error())
	}
	out.normalize()
	return out
}

func (p policySnapshot) model(ctx context.Context, diags *diag.Diagnostics) policyModel {
	reasons := p.OnFailedReasons
	if reasons == nil {
		reasons = map[string]string{}
	}
	values, ds := types.MapValueFrom(ctx, types.StringType, reasons)
	diags.Append(ds...)
	return policyModel{
		ProjectID: p.ProjectID, ID: types.StringValue(p.ID), Revision: types.Int64Value(p.Revision),
		Name: p.Name, Description: p.Description, Enabled: *p.Enabled, Mode: p.Mode,
		Surfaces: p.Scope.Surfaces, SenderAgentIDs: nonNullSet(p.Scope.Sender.AgentIDs), AllSenders: p.Scope.Sender.AllAgents,
		RecipientAgentIDs: nonNullSet(p.Scope.Recipient.AgentIDs), Steps: p.Steps,
		OnUncertain: p.OnUncertain, OnFailed: p.OnFailed, OnFailedReasons: values,
		RejectReason: p.RejectReason, RejectRemediation: p.RejectRemediation,
	}
}

func nonNullSet(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}
