// Package trigger implements the wire contract for the GitHub and webhook trigger
// profile of Scion v0.4.0-preview.6 (8333e761f381d4baa0ea8019712aa76ec97ea03d).
package trigger

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const requestLimit = 64 * 1024

// Definition holds configured values only. Match types are a set. Rules and
// actions are ordered. An empty AgentRole means the author did not set a role.
type Definition struct {
	Name                    string   `json:"name"`
	Description             string   `json:"description,omitempty"`
	Source                  Source   `json:"source"`
	Match                   Match    `json:"match"`
	Actions                 []Action `json:"actions"`
	Subject                 Subject  `json:"subject"`
	MaxFiresPerMinute       int      `json:"maxFiresPerMinute,omitempty"`
	MaxConcurrentDispatches int      `json:"maxConcurrentDispatches,omitempty"`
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

type Action struct {
	Type        string `json:"type"`
	Template    string `json:"template"`
	Task        string `json:"task,omitempty"`
	GitHubToken string `json:"githubToken"`
	AgentRole   string `json:"agentRole,omitempty"`
}

type Subject struct {
	Mode string `json:"mode"`
}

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
	if def.Subject.Mode == "" {
		def.Subject.Mode = "new"
	}
	if def.Subject.Mode != "new" {
		return Definition{}, errors.New("subject.mode must be new")
	}
	if len(def.Actions) == 0 || len(def.Actions) > 8 {
		return Definition{}, errors.New("actions must contain 1–8 elements")
	}
	def.Actions = slices.Clone(def.Actions)
	for i, action := range def.Actions {
		action, err = normalizeAction(action, def.Source.Kind)
		if err != nil {
			return Definition{}, fmt.Errorf("actions[%d]: %w", i, err)
		}
		def.Actions[i] = action
	}
	if def.MaxFiresPerMinute < 0 || def.MaxFiresPerMinute > 600 {
		return Definition{}, errors.New("maxFiresPerMinute must be between 0 and 600")
	}
	if def.MaxConcurrentDispatches < 0 || def.MaxConcurrentDispatches > 50 {
		return Definition{}, errors.New("maxConcurrentDispatches must be between 0 and 50")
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

func normalizeAction(action Action, sourceKind string) (Action, error) {
	if action.Type != "dispatch_agent" {
		return Action{}, errors.New("type must be dispatch_agent")
	}
	template := action.Template
	if strings.TrimSpace(template) == "" || !utf8.ValidString(template) || !filepath.IsLocal(template) ||
		template == "." || strings.ContainsAny(template, "/\\\x00") || strings.HasPrefix(template, ":") ||
		strings.Contains(template, "${") {
		return Action{}, errors.New("template must be a non-empty literal template name or ID")
	}
	if len(action.Task) > 16*1024 || !utf8.ValidString(action.Task) || hasPlaceholder(action.Task) {
		return Action{}, errors.New("task must be a literal of at most 16 KiB")
	}
	if action.GitHubToken == "" {
		action.GitHubToken = defaultGitHubToken(sourceKind)
	}
	switch action.GitHubToken {
	case "installation", "user_preferred":
	default:
		return Action{}, errors.New("githubToken must be installation or user_preferred")
	}
	if !validRole(action.AgentRole) {
		return Action{}, errors.New("agentRole must be none, readonly, baseline, full, or omitted")
	}
	return action, nil
}

func hasPlaceholder(task string) bool {
	for {
		index := strings.Index(task, "${")
		if index < 0 {
			return false
		}
		// The Hub's task parser renders "$${" as literal "${".
		if index == 0 || task[index-1] != '$' {
			return true
		}
		task = task[index+2:]
	}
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
	// The Hub stores this object opaquely. T03 covers this preset and version
	// only. Keep boolean values typed and refuse unknown metadata.
	var form struct {
		Preset  string `json:"preset"`
		Version int    `json:"version"`
		Fields  struct {
			Label        string `json:"label"`
			On           string `json:"on"`
			IncludeForks *bool  `json:"include_forks"`
			AllowBots    *bool  `json:"allow_bots"`
			SubjectMode  string `json:"subject_mode"`
		} `json:"fields"`
	}
	if len(bytes.TrimSpace(raw)) > 16*1024 {
		return nil, errors.New("match.form exceeds 16 KiB")
	}
	if err := decodeStrict(raw, &form); err != nil {
		return nil, fmt.Errorf("match.form: %w", err)
	}
	if form.Preset != "github.label_added" || form.Version != 1 {
		return nil, errors.New("match.form must use github.label_added version 1")
	}
	fields := form.Fields
	if fields.Label == "" || len(fields.Label) > 100 || fields.Label != strings.TrimSpace(fields.Label) ||
		strings.ContainsFunc(fields.Label, invalidTextRune) {
		return nil, errors.New("match.form.fields.label must be trimmed, contain 1–100 bytes, and exclude control or format characters")
	}
	if fields.IncludeForks == nil || fields.AllowBots == nil {
		return nil, errors.New("match.form.fields must include both boolean fields")
	}
	switch fields.On {
	case "pull_request", "issue", "any":
	default:
		return nil, errors.New("match.form.fields.on is unsupported")
	}
	if fields.SubjectMode != "new" {
		return nil, errors.New("match.form.fields.subject_mode must be new")
	}
	return json.Marshal(form)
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
