package trigger

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

type matchPatch struct {
	Types []string        `json:"types,omitzero"`
	Rules []Rule          `json:"rules,omitzero"`
	Form  json.RawMessage `json:"form,omitempty"`
}

type updateRequest struct {
	Name                    *string     `json:"name,omitempty"`
	Description             *string     `json:"description,omitempty"`
	Source                  *Source     `json:"source,omitempty"`
	Match                   *matchPatch `json:"match,omitempty"`
	Actions                 []Action    `json:"actions,omitempty"`
	MaxFiresPerMinute       *int        `json:"maxFiresPerMinute,omitempty"`
	MaxConcurrentDispatches *int        `json:"maxConcurrentDispatches,omitempty"`
	ExpectedRevision        int64       `json:"expectedRevision"`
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
	if !slices.Equal(before.Actions, after.Actions) {
		req.Actions, err = patchActions(before.Actions, after.Actions, prior.ActionRoles)
		if err != nil {
			return nil, err
		}
	}
	if req.Name == nil && req.Description == nil && req.Source == nil && req.Match == nil && req.Actions == nil &&
		req.MaxFiresPerMinute == nil && req.MaxConcurrentDispatches == nil {
		return nil, nil
	}
	// Use the body precondition for all revisions. The pinned Hub rejects
	// If-Match: "0" even though it accepts expectedRevision: 0 in JSON.
	req.ExpectedRevision = prior.Revision
	return encodeRequest(req)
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
		if err != nil || configured != before[i].AgentRole {
			return nil, fmt.Errorf("actions[%d]: prior role observations do not match the definition", i)
		}
	}
	if !pairsByIndex(before, after) {
		for i, action := range after {
			if action.AgentRole == "" {
				return nil, fmt.Errorf("actions[%d]: changing action count or order requires an explicit agentRole on every action", i)
			}
		}
		return after, nil
	}
	for i := range after {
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
	if len(before) != len(after) {
		return false
	}
	// The Hub detects an existing action moved to another slot by comparing
	// template, task, agentName and branch. The last two are not part of this
	// profile. An in-place edit to new content still pairs by index.
	for i, action := range after {
		if sameActionContent(before[i], action) {
			continue
		}
		for j, old := range before {
			if j != i && sameActionContent(old, action) {
				return false
			}
		}
	}
	return true
}

func sameActionContent(a, b Action) bool {
	return a.Template == b.Template && a.Task == b.Task
}
