// Package trigger implements the wire contract for the GitHub and webhook trigger
// profile of Scion v0.4.0-preview.6 (8333e761f381d4baa0ea8019712aa76ec97ea03d).
package trigger

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/triggerextensions"
)

const requestLimit = 64 * 1024

// Definition holds configured values only. Match types are a set. Rules and
// actions are ordered. An empty AgentRole means the author did not set a role.
type Definition struct {
	Name                    string                    `json:"name"`
	Description             string                    `json:"description,omitempty"`
	Source                  Source                    `json:"source"`
	Match                   Match                     `json:"match"`
	Actions                 []Action                  `json:"actions"`
	Subject                 Subject                   `json:"subject"`
	Notify                  *triggerextensions.Notify `json:"notify,omitempty"`
	MaxFiresPerMinute       int                       `json:"maxFiresPerMinute,omitempty"`
	MaxConcurrentDispatches int                       `json:"maxConcurrentDispatches,omitempty"`
}

type Source struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type Match struct {
	Types []string `json:"types"`
	Rules []Rule   `json:"rules"`
	// Form is the canonical preset metadata object, or nil when absent.
	Form json.RawMessage `json:"form,omitempty"`
}

type Rule struct {
	Dialect string `json:"dialect"`
	Expr    string `json:"expr"`
}

type Action = triggerextensions.Action
type Subject = triggerextensions.Subject

var matchTypePattern = regexp.MustCompile(`^[a-z0-9_]+(\.[a-z0-9_]+)*(\.\*)?$`)

// NormalizeDefinition validates the supported profile and returns an
// independent, canonical value. The Hub still validates CEL and authorizes
// execution. A form does not replace executable rules.
func NormalizeDefinition(def Definition) (Definition, error) {
	if def.Name == "" || def.Name != strings.TrimSpace(def.Name) || len(def.Name) > 128 ||
		!utf8.ValidString(def.Name) || strings.ContainsRune(def.Name, '/') ||
		strings.ContainsFunc(def.Name, invalidTextRune) {
		return Definition{}, errors.New("name must be trimmed, contain 1–128 bytes, and exclude slashes and control or format characters")
	}
	if len(def.Description) > 1024 || !utf8.ValidString(def.Description) ||
		strings.ContainsFunc(def.Description, func(r rune) bool {
			return r != '\n' && r != '\r' && r != '\t' && invalidTextRune(r)
		}) {
		return Definition{}, errors.New("description must contain at most 1024 bytes and exclude control or format characters except line breaks and tabs")
	}
	switch {
	case def.Source.Kind == "github" && def.Source.ID == "":
	case def.Source.Kind == "webhook" && canonicalUUID.MatchString(def.Source.ID):
	default:
		return Definition{}, errors.New("use source kind github without an ID, or webhook with a canonical endpoint UUID")
	}
	if len(def.Match.Types) == 0 || len(def.Match.Types) > 16 {
		return Definition{}, errors.New("match.types must contain 1–16 distinct event types")
	}
	def.Match.Types = slices.Clone(def.Match.Types)
	slices.Sort(def.Match.Types)
	for i, event := range def.Match.Types {
		if len(event) > 128 || !matchTypePattern.MatchString(event) {
			return Definition{}, fmt.Errorf("match.types[%d] is not a valid event type pattern", i)
		}
		if i > 0 && def.Match.Types[i-1] == event {
			return Definition{}, errors.New("match.types contains a duplicate event type")
		}
	}
	if len(def.Match.Rules) > 8 {
		return Definition{}, errors.New("match.rules must contain at most 8 rules")
	}
	def.Match.Rules = append([]Rule{}, def.Match.Rules...)
	for i, rule := range def.Match.Rules {
		if rule.Dialect != "cel" {
			return Definition{}, fmt.Errorf("match.rules[%d].dialect must be cel", i)
		}
		if strings.TrimSpace(rule.Expr) == "" || len(rule.Expr) > 4096 ||
			!utf8.ValidString(rule.Expr) || strings.ContainsFunc(rule.Expr, func(r rune) bool {
			return r != '\n' && r != '\t' && invalidTextRune(r)
		}) {
			return Definition{}, fmt.Errorf("match.rules[%d].expr is empty, exceeds 4096 bytes, or contains invalid characters", i)
		}
	}
	rulesJSON, err := json.Marshal(def.Match.Rules)
	if err != nil {
		return Definition{}, err
	}
	if len(rulesJSON) > 16*1024 {
		return Definition{}, errors.New("encoded match.rules exceeds 16 KiB")
	}
	if def.Source.Kind == "webhook" && len(def.Match.Form) != 0 {
		return Definition{}, errors.New("GitHub preset metadata is not supported on webhook triggers")
	}
	form, err := normalizeForm(def.Match.Form)
	if err != nil {
		return Definition{}, err
	}
	def.Match.Form = form
	def.Subject, err = def.Subject.Normalized()
	if err != nil {
		return Definition{}, err
	}
	if def.Subject.Dialect != "cel" {
		return Definition{}, errors.New("subject.dialect must be cel on this baseline")
	}
	if !utf8.ValidString(def.Subject.Expr) || strings.ContainsFunc(def.Subject.Expr, func(r rune) bool {
		return r != '\n' && r != '\t' && invalidTextRune(r)
	}) {
		return Definition{}, errors.New("subject.expr must not contain control or format characters")
	}
	if def.Subject.Expr == "" {
		// The Hub's readback reports cel even without an expression. A create
		// must omit the dialect in that case, and so must an expression clear.
		def.Subject.Dialect = ""
	}
	if def.Notify != nil {
		notify, err := def.Notify.Normalized()
		if err != nil {
			return Definition{}, err
		}
		def.Notify = &notify
	}
	def.Actions = slices.Clone(def.Actions)
	for i, action := range def.Actions {
		if action.Type == triggerextensions.GitHubComment && action.UntrustedVars != nil && len(*action.UntrustedVars) == 0 {
			// The Hub's comment authoring path drops an empty list before
			// template validation, treating it as permission to derive opt-ins.
			return Definition{}, fmt.Errorf("actions[%d]: GitHub comments cannot specify an empty untrusted_vars list", i)
		}
		def.Actions[i] = normalizeAction(action, def.Source.Kind)
	}
	if _, err := triggerextensions.EncodeActions(def.Actions); err != nil {
		return Definition{}, err
	}
	if err := triggerextensions.ValidateActionContext(def.Actions, def.Source.Kind, def.Match.Types, def.Subject.Mode); err != nil {
		return Definition{}, err
	}
	if def.MaxFiresPerMinute < 0 || def.MaxFiresPerMinute > 600 {
		return Definition{}, errors.New("maxFiresPerMinute must be between 0 and 600")
	}
	if def.MaxConcurrentDispatches < 0 || def.MaxConcurrentDispatches > 50 {
		return Definition{}, errors.New("maxConcurrentDispatches must be between 0 and 50")
	}
	if def.MaxConcurrentDispatches > 0 && !slices.ContainsFunc(def.Actions, func(action Action) bool {
		return action.Type == triggerextensions.DispatchAgent
	}) {
		return Definition{}, errors.New("maxConcurrentDispatches requires a dispatch_agent action")
	}
	return def, nil
}

func invalidTextRune(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r)
}

func defaultGitHubToken(sourceKind string) string {
	if sourceKind == "webhook" {
		return "user_preferred"
	}
	return "installation"
}

func normalizeAction(action Action, sourceKind string) Action {
	switch action.Type {
	case triggerextensions.DispatchAgent:
		if action.GitHubToken == "" {
			action.GitHubToken = defaultGitHubToken(sourceKind)
		}
	case triggerextensions.Message:
		action.AgentID = strings.TrimSpace(action.AgentID)
		action.AgentName = strings.TrimSpace(action.AgentName)
		if action.Offline == "" {
			action.Offline = "skip"
		}
		if action.Offline == "queue" && action.QueueTTLSeconds == 0 {
			action.QueueTTLSeconds = 86400
		}
	case triggerextensions.GitHubComment:
		action.Target = strings.TrimSpace(action.Target)
		if action.Target == "" {
			action.Target = "event"
		}
	case triggerextensions.Exec:
		action.AgentID = strings.TrimSpace(action.AgentID)
		action.AgentName = strings.TrimSpace(action.AgentName)
		action.ContextAttributes = slices.Clone(action.ContextAttributes)
		slices.Sort(action.ContextAttributes)
		action.ContextAttributes = slices.Compact(action.ContextAttributes)
	}
	if len(action.Labels) == 0 {
		action.Labels = nil
	}
	if len(action.ContextAttributes) == 0 {
		action.ContextAttributes = nil
	}
	if len(action.Command) == 0 {
		action.Command = nil
	}
	if action.UntrustedVars != nil {
		values := uniqueStrings(*action.UntrustedVars)
		action.UntrustedVars = &values
	}
	return action
}

func validRole(role string) bool {
	switch role {
	case "", "none", "readonly", "baseline", "full":
		return true
	default:
		return false
	}
}

func normalizeForm(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	if !utf8.Valid(raw) || !json.Valid(raw) || checkDuplicateKeys(json.NewDecoder(bytes.NewReader(raw))) != nil {
		return nil, errors.New("invalid or ambiguous match.form JSON")
	}
	form, err := triggerextensions.DecodePresetForm(raw)
	if err != nil {
		return nil, err
	}
	if err := validatePresetFields(form); err != nil {
		return nil, err
	}
	return json.Marshal(form)
}

func validatePresetFields(form *triggerextensions.PresetForm) error {
	var keys string
	switch form.Preset {
	case "github.command":
		keys = "allow_bots allowed_associations command include_body include_forks include_review_comments on"
	case "github.issue_opened":
		keys = "allow_bots allowed_associations labels_any"
	case "github.label_added":
		return validateLabelFields(form.Fields)
	case "github.pr_opened":
		keys = "allow_bots allowed_associations base_branches include_drafts include_forks"
	case "github.pr_updated":
		keys = "allow_bots allowed_associations base_branches coalesce_window include_drafts include_forks"
	case "github.review_submitted":
		keys = "allow_bots allowed_associations include_forks states"
	default:
		return errors.New("match.form preset is unsupported on this baseline")
	}
	var fields map[string]any
	if err := json.Unmarshal(form.Fields, &fields); err != nil {
		return errors.New("invalid match.form.fields")
	}
	expected := strings.Fields(keys + " subject_mode")
	if len(expected) != len(fields) {
		return errors.New("match.form.fields does not match the baseline preset")
	}
	for _, field := range expected {
		var valid bool
		switch field {
		case "allow_bots", "include_body", "include_drafts", "include_forks", "include_review_comments":
			_, valid = fields[field].(bool)
		case "allowed_associations", "base_branches", "labels_any", "states":
			if values, ok := fields[field].([]any); ok {
				valid = !slices.ContainsFunc(values, func(value any) bool {
					_, ok := value.(string)
					return !ok
				})
			}
		case "subject_mode":
			valid = fields[field] == "new" || fields[field] == "skip" || fields[field] == "reuse"
		default:
			_, valid = fields[field].(string)
		}
		if !valid {
			return fmt.Errorf("match.form.fields.%s has an unsupported value", field)
		}
	}
	return nil
}

func validateLabelFields(raw json.RawMessage) error {
	// Retain the existing label form checks for previously authored definitions.
	var form struct {
		Label        string `json:"label"`
		On           string `json:"on"`
		IncludeForks *bool  `json:"include_forks"`
		AllowBots    *bool  `json:"allow_bots"`
		SubjectMode  string `json:"subject_mode"`
	}
	if err := decodeStrict(raw, &form); err != nil {
		return fmt.Errorf("match.form.fields: %w", err)
	}
	if form.Label == "" || len(form.Label) > 100 || form.Label != strings.TrimSpace(form.Label) ||
		strings.ContainsFunc(form.Label, invalidTextRune) {
		return errors.New("match.form.fields.label must be trimmed, contain 1–100 bytes, and exclude control or format characters")
	}
	if form.IncludeForks == nil || form.AllowBots == nil {
		return errors.New("match.form.fields must include both boolean fields")
	}
	switch form.On {
	case "pull_request", "issue", "any":
	default:
		return errors.New("match.form.fields.on is unsupported")
	}
	if form.SubjectMode != "new" && form.SubjectMode != "skip" && form.SubjectMode != "reuse" {
		return errors.New("match.form.fields.subject_mode must be new, skip, or reuse")
	}
	return nil
}

func decodeStrict(data []byte, target any) error {
	if !utf8.Valid(data) || !json.Valid(data) {
		return errors.New("invalid JSON")
	}
	// encoding/json accepts repeated keys and matches struct fields without
	// regard to case. Refuse ambiguous values before selecting a definition.
	scanner := json.NewDecoder(bytes.NewReader(data))
	scanner.UseNumber()
	if err := checkDuplicateKeys(scanner); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		// Avoid printing any values from an unsupported definition.
		return errors.New("unexpected field or invalid JSON shape")
	}
	return nil
}

// checkDuplicateKeys consumes one JSON value that has passed json.Valid.
func checkDuplicateKeys(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return errors.New("invalid JSON")
	}
	switch token {
	case json.Delim('{'):
		seen := make(map[string]struct{})
		for decoder.More() {
			key, _ := decoder.Token()
			name := strings.ToLower(strings.ToUpper(key.(string)))
			if _, duplicate := seen[name]; duplicate {
				return errors.New("duplicate JSON field")
			}
			seen[name] = struct{}{}
			if err := checkDuplicateKeys(decoder); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for decoder.More() {
			if err := checkDuplicateKeys(decoder); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = decoder.Token()
	return err
}

// EncodeCreate encodes CreateTriggerRequest. Create has no status or revision
// input, and only the Hub makes the new trigger active.
func EncodeCreate(def Definition) ([]byte, error) {
	def, err := NormalizeDefinition(def)
	if err != nil {
		return nil, err
	}
	return encodeRequest(def)
}

func encodeRequest(req any) ([]byte, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	if len(body) > requestLimit {
		return nil, errors.New("trigger request exceeds 64 KiB")
	}
	return body, nil
}
