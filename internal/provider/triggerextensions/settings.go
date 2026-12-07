package triggerextensions

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type Subject struct {
	Mode           string `json:"mode,omitempty"`
	Dialect        string `json:"dialect,omitempty"`
	Expr           string `json:"expr,omitempty"`
	CoalesceWindow string `json:"coalesce_window,omitempty"`
}

// SubjectPatch preserves the difference between omission and clearing a value.
type SubjectPatch struct {
	Mode           *string `json:"mode,omitempty"`
	Dialect        *string `json:"dialect,omitempty"`
	Expr           *string `json:"expr,omitempty"`
	CoalesceWindow *string `json:"coalesce_window,omitempty"`
}

// DecodeSettings reads the subject and optional notification blocks without
// discarding unknown fields. It resolves documented comparison defaults and
// leaves an absent notification policy nil.
func DecodeSettings(definition json.RawMessage) (Subject, *Notify, error) {
	var envelope struct {
		Subject json.RawMessage `json:"subject"`
		Notify  json.RawMessage `json:"notify"`
	}
	if err := json.Unmarshal(definition, &envelope); err != nil {
		return Subject{}, nil, errors.New("invalid Hub trigger definition response")
	}
	var subject Subject
	if envelope.Subject != nil {
		decoder := json.NewDecoder(bytes.NewReader(envelope.Subject))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&subject); err != nil {
			return Subject{}, nil, errors.New("invalid or unsupported Hub subject")
		}
	}
	subject, err := subject.Normalized()
	if err != nil {
		return Subject{}, nil, err
	}
	var notify *Notify
	if envelope.Notify != nil {
		decoder := json.NewDecoder(bytes.NewReader(envelope.Notify))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&notify); err != nil {
			return Subject{}, nil, errors.New("invalid or unsupported Hub notify policy")
		}
	}
	if notify == nil {
		return subject, nil, nil
	}
	normalized, err := notify.Normalized()
	if err != nil {
		return Subject{}, nil, err
	}
	return subject, &normalized, nil
}

// ValidateCreate checks explicit authoring values. Hub-normalized readback may
// contain the default dialect without an expression and uses Normalized.
func (s Subject) ValidateCreate() error {
	if strings.TrimSpace(s.Dialect) != "" && s.Expr == "" {
		return errors.New("subject.dialect requires a non-empty subject.expr")
	}
	_, err := s.Normalized()
	return err
}

var dialectName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// Normalized resolves baseline defaults for semantic comparison. It never
// changes configured Terraform values or decides which dialects the Hub allows.
func (s Subject) Normalized() (Subject, error) {
	s.Mode = strings.TrimSpace(s.Mode)
	if s.Mode == "" {
		s.Mode = "new"
	}
	if !slices.Contains([]string{"new", "skip", "reuse"}, s.Mode) {
		return Subject{}, errors.New("subject.mode must be new, skip, or reuse")
	}
	s.Dialect = strings.TrimSpace(s.Dialect)
	if s.Dialect == "" {
		s.Dialect = "cel"
	}
	if len(s.Dialect) > 32 || !dialectName.MatchString(s.Dialect) {
		return Subject{}, errors.New("invalid subject dialect name")
	}
	window, err := canonicalCoalesceWindow(s.CoalesceWindow)
	if err != nil {
		return Subject{}, err
	}
	s.CoalesceWindow = window
	return s, nil
}

func canonicalCoalesceWindow(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	window, err := time.ParseDuration(raw)
	if err != nil || window < 0 || window > 10*time.Minute || window%time.Second != 0 {
		return "", errors.New("subject.coalesce_window must be a whole-second duration between 0s and 10m")
	}
	if window == 0 {
		return "", nil
	}
	return window.String(), nil
}

type Notify struct {
	OnOutcomes []string `json:"onOutcomes,omitempty"`
	UserNotice *bool    `json:"userNotice,omitempty"`
	AgentID    string   `json:"agentId,omitempty"`
	AgentName  string   `json:"agentName,omitempty"`
}

// NotifyPatch models the Hub merge semantics. An empty outcomes list resets its
// defaults. Setting either target field replaces both selectors; an empty
// string clears the target. A nil patch leaves the policy alone.
type NotifyPatch struct {
	OnOutcomes *[]string `json:"onOutcomes,omitempty"`
	UserNotice *bool     `json:"userNotice,omitempty"`
	AgentID    *string   `json:"agentId,omitempty"`
	AgentName  *string   `json:"agentName,omitempty"`
}

// Normalized resolves the defaults of a present notify block for comparison.
// Callers should keep an absent block nil. Target resolution belongs to the Hub.
func (n Notify) Normalized() (Notify, error) {
	if len(n.OnOutcomes) == 0 {
		n.OnOutcomes = []string{"failed", "refused", "expired"}
	} else {
		outcomes := make([]string, 0, len(n.OnOutcomes))
		for _, raw := range n.OnOutcomes {
			outcome := strings.TrimSpace(raw)
			if !slices.Contains([]string{"failed", "refused", "expired", "skipped"}, outcome) {
				return Notify{}, errors.New("notify.onOutcomes supports failed, refused, expired, and skipped")
			}
			if !slices.Contains(outcomes, outcome) {
				outcomes = append(outcomes, outcome)
			}
		}
		n.OnOutcomes = outcomes
	}
	if n.UserNotice == nil {
		enabled := true
		n.UserNotice = &enabled
	}
	n.AgentID = strings.TrimSpace(n.AgentID)
	n.AgentName = strings.TrimSpace(n.AgentName)
	return n, nil
}

const presetFormVersion = 1

// PresetForm is the provider's supported version of the opaque Hub match.form.
// Fields retain their JSON types; a form is never reconstructed from rules.
type PresetForm struct {
	Preset  string          `json:"preset"`
	Version int             `json:"version"`
	Fields  json.RawMessage `json:"fields"`
}

// DecodePresetForm accepts an omitted or null match.form as absent. It rejects
// forms that this provider could not preserve faithfully.
func DecodePresetForm(data json.RawMessage) (*PresetForm, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		return nil, nil
	}
	compact := new(bytes.Buffer)
	if len(data) > 16*1024 || !utf8.Valid(data) || json.Compact(compact, data) != nil {
		return nil, errors.New("match.form must be valid JSON of at most 16 KiB")
	}
	var form PresetForm
	decoder := json.NewDecoder(compact)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&form); err != nil {
		return nil, errors.New("invalid or unsupported match.form")
	}
	if strings.TrimSpace(form.Preset) == "" || form.Version != presetFormVersion {
		return nil, errors.New("match.form requires a preset identifier and version 1")
	}
	var fields map[string]any
	decoder = json.NewDecoder(bytes.NewReader(form.Fields))
	decoder.UseNumber()
	if err := decoder.Decode(&fields); err != nil || fields == nil {
		return nil, errors.New("match.form.fields must be an object")
	}
	fieldsJSON, err := json.Marshal(fields)
	if err != nil {
		return nil, errors.New("invalid match.form.fields")
	}
	form.Fields = fieldsJSON
	return &form, nil
}

// PlanPresetFormPatch returns the optional match.form field and whether the
// planned update detaches an existing form. Pass only a form that describes the
// desired match. A types or rules edit without a form omits it from the patch;
// the Hub then performs the detachment.
func PlanPresetFormPatch(current, desired *PresetForm, matchChanged bool) (*json.RawMessage, bool, error) {
	if desired == nil {
		if current == nil || matchChanged {
			return nil, current != nil, nil
		}
		clear := json.RawMessage("null")
		return &clear, true, nil
	}
	want, err := encodePresetForm(desired)
	if err != nil {
		return nil, false, err
	}
	if current != nil && !matchChanged {
		have, err := encodePresetForm(current)
		if err != nil {
			return nil, false, err
		}
		if bytes.Equal(have, want) {
			return nil, false, nil
		}
	}
	return &want, false, nil
}

func encodePresetForm(form *PresetForm) (json.RawMessage, error) {
	data, err := json.Marshal(form)
	if err != nil {
		return nil, errors.New("invalid match.form")
	}
	normalized, err := DecodePresetForm(data)
	if err != nil {
		return nil, err
	}
	return json.Marshal(normalized)
}
