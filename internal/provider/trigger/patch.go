package trigger

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/triggerextensions"
)

type matchPatch struct {
	Types []string        `json:"types,omitzero"`
	Rules []Rule          `json:"rules,omitzero"`
	Form  json.RawMessage `json:"form,omitempty"`
}

type updateRequest struct {
	Name                    *string                         `json:"name,omitempty"`
	Description             *string                         `json:"description,omitempty"`
	Source                  *Source                         `json:"source,omitempty"`
	Match                   *matchPatch                     `json:"match,omitempty"`
	Actions                 []Action                        `json:"actions,omitempty"`
	Subject                 *triggerextensions.SubjectPatch `json:"subject,omitempty"`
	Notify                  *triggerextensions.NotifyPatch  `json:"notify,omitempty"`
	MaxFiresPerMinute       *int                            `json:"maxFiresPerMinute,omitempty"`
	MaxConcurrentDispatches *int                            `json:"maxConcurrentDispatches,omitempty"`
	ExpectedRevision        int64                           `json:"expectedRevision"`
}

// EncodePatch compares desired with the snapshot used to build the plan.
// It returns nil when no fields changed. Do not replace prior with a newer
// refresh: the original revision must protect this mutation. The caller must
// expose the removal of an obsolete form in desired when match criteria change.
func EncodePatch(prior Snapshot, desired Definition) ([]byte, error) {
	if prior.Revision < 0 {
		return nil, errors.New("invalid plan revision")
	}
	before, err := NormalizeDefinition(prior.Definition)
	if err != nil {
		return nil, fmt.Errorf("prior trigger: %w", err)
	}
	after, err := NormalizeDefinition(desired)
	if err != nil {
		return nil, err
	}
	var req updateRequest
	if before.Source.Kind != after.Source.Kind {
		return nil, errors.New("changing source kind requires trigger replacement")
	}
	if before.Source != after.Source {
		req.Source = &after.Source
	}
	if before.Name != after.Name {
		req.Name = &after.Name
	}
	if before.Description != after.Description {
		req.Description = &after.Description
	}
	if before.MaxFiresPerMinute != after.MaxFiresPerMinute {
		req.MaxFiresPerMinute = &after.MaxFiresPerMinute
	}
	if before.MaxConcurrentDispatches != after.MaxConcurrentDispatches {
		req.MaxConcurrentDispatches = &after.MaxConcurrentDispatches
	}
	req.Match = diffMatch(before.Match, after.Match)
	req.Subject = diffSubject(before.Subject, after.Subject)
	req.Notify, err = diffNotify(before.Notify, after.Notify)
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(before.Actions, after.Actions) {
		if err := retainUnchangedOptIns(before.Actions, after.Actions, prior.ObservedUntrustedVars); err != nil {
			return nil, err
		}
		req.Actions, err = patchActions(before.Actions, after.Actions, prior.ActionRoles)
		if err != nil {
			return nil, err
		}
	}
	if req.Name == nil && req.Description == nil && req.Source == nil && req.Match == nil && req.Actions == nil &&
		req.Subject == nil && req.Notify == nil &&
		req.MaxFiresPerMinute == nil && req.MaxConcurrentDispatches == nil {
		return nil, nil
	}
	// Use the body precondition for all revisions. The pinned Hub rejects
	// If-Match: "0" even though it accepts expectedRevision: 0 in JSON.
	req.ExpectedRevision = prior.Revision
	return encodeRequest(req)
}

// An action list is replaced in full. Retain the stored opt-ins for unchanged
// actions, including moved actions, rather than asking the Hub to infer them
// again. An explicit configuration change still goes through Hub validation.
func retainUnchangedOptIns(before, after []Action, observed [][]string) error {
	for i, action := range after {
		if action.UntrustedVars != nil {
			continue
		}
		var retained *[]string
		for j, previous := range before {
			if j >= len(observed) || !reflect.DeepEqual(previous, action) {
				continue
			}
			values := observed[j]
			if retained != nil && !slices.Equal(*retained, values) {
				return fmt.Errorf("actions[%d]: identical prior actions have different Hub opt-ins; specify untrusted_vars explicitly", i)
			}
			retained = &values
		}
		if retained != nil && len(*retained) != 0 {
			after[i].UntrustedVars = retained
		}
	}
	return nil
}

func diffSubject(before, after Subject) *triggerextensions.SubjectPatch {
	if before == after {
		return nil
	}
	var patch triggerextensions.SubjectPatch
	if before.Mode != after.Mode {
		patch.Mode = &after.Mode
	}
	if before.Expr != after.Expr {
		patch.Expr = &after.Expr
	}
	if before.CoalesceWindow != after.CoalesceWindow {
		patch.CoalesceWindow = &after.CoalesceWindow
	}
	return &patch
}

func diffNotify(before, after *triggerextensions.Notify) (*triggerextensions.NotifyPatch, error) {
	if reflect.DeepEqual(before, after) {
		return nil, nil
	}
	if after == nil {
		return nil, errors.New("the Hub cannot remove a notification policy; use user_notice=false and omit the target to disable delivery")
	}
	var patch triggerextensions.NotifyPatch
	if before == nil || !slices.Equal(before.OnOutcomes, after.OnOutcomes) {
		patch.OnOutcomes = &after.OnOutcomes
	}
	if before == nil || *before.UserNotice != *after.UserNotice {
		patch.UserNotice = after.UserNotice
	}
	if before == nil || before.AgentID != after.AgentID || before.AgentName != after.AgentName {
		switch {
		case after.AgentID != "":
			patch.AgentID = &after.AgentID
		case after.AgentName != "":
			patch.AgentName = &after.AgentName
		default:
			// A present empty selector clears both stored fields.
			patch.AgentID = &after.AgentID
		}
	}
	return &patch, nil
}

func diffMatch(before, after Match) *matchPatch {
	var patch matchPatch
	if !slices.Equal(before.Types, after.Types) {
		patch.Types = after.Types
	}
	if !slices.Equal(before.Rules, after.Rules) {
		patch.Rules = after.Rules
	}
	if patch.Types != nil || patch.Rules != nil {
		// The Hub drops the saved form implicitly if criteria change and
		// Form is absent. Otherwise include the planned form explicitly.
		patch.Form = after.Form
	} else if !bytes.Equal(before.Form, after.Form) {
		patch.Form = after.Form
		if patch.Form == nil {
			patch.Form = json.RawMessage("null")
		}
	}
	if patch.Types == nil && patch.Rules == nil && patch.Form == nil {
		return nil
	}
	return &patch
}

func patchActions(before, after []Action, roles []ActionRole) ([]Action, error) {
	if len(roles) != len(before) {
		return nil, errors.New("missing prior action role observations")
	}
	for i, role := range roles {
		configured, err := role.configured()
		if err != nil || (configured != before[i].AgentRole && !(before[i].NoAuth && configured == "none" && before[i].AgentRole == "")) {
			return nil, fmt.Errorf("actions[%d]: prior role observations do not match the definition", i)
		}
	}
	if !pairsByIndex(before, after) {
		for i, action := range after {
			if action.Type == triggerextensions.DispatchAgent && action.AgentRole == "" && !action.NoAuth {
				return nil, fmt.Errorf("actions[%d]: changing dispatch positions requires an explicit role or no_auth on every dispatch action", i)
			}
		}
		return after, nil
	}
	for i := range after {
		if after[i].Type != triggerextensions.DispatchAgent || after[i].NoAuth ||
			i >= len(before) || before[i].Type != triggerextensions.DispatchAgent {
			continue
		}
		role := roles[i]
		if role.Source != "installation_default" && role.Source != "ladder" {
			continue
		}
		switch {
		case after[i].AgentRole == role.Stored:
			return nil, fmt.Errorf("actions[%d]: the Hub cannot set the stored default role explicitly by echoing that role", i)
		case after[i].AgentRole == "":
			// With the same token, echo preserves the stored role and its
			// default source. With a different token, echo lets the Hub
			// re-resolve the default for that token. Omission signals clear.
			// Never use the live effective role in the request.
			after[i].AgentRole = role.Stored
		}
	}
	return after, nil
}

func pairsByIndex(before, after []Action) bool {
	dispatchIndexes := func(actions []Action) []int {
		var positions []int
		for i, action := range actions {
			if action.Type == triggerextensions.DispatchAgent {
				positions = append(positions, i)
			}
		}
		return positions
	}
	prev, next := dispatchIndexes(before), dispatchIndexes(after)
	if len(prev) == 0 || len(next) == 0 {
		return true
	}
	if !slices.Equal(prev, next) {
		return false
	}
	// The Hub detects an existing action moved to another slot by comparing
	// template, task, agentName and branch. New content still pairs by index.
	for _, i := range next {
		action := after[i]
		if sameActionContent(before[i], action) {
			continue
		}
		for _, j := range prev {
			if j != i && sameActionContent(before[j], action) {
				return false
			}
		}
	}
	return true
}

func sameActionContent(a, b Action) bool {
	return a.Template == b.Template && a.Task == b.Task && a.AgentName == b.AgentName && a.Branch == b.Branch
}
