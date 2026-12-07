// Package triggerextensions describes the Hub trigger definition's declarative
// actions, subject, notifications, and preset form. It does not invoke actions.
package triggerextensions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	Message       = "message"
	GitHubComment = "github.comment"
	DispatchAgent = "dispatch_agent"
	Exec          = "exec"
	MaxActions    = 8
)

var ErrRedactedAction = errors.New("Hub did not disclose the complete trigger action; cannot manage it")

// Action is the writable action payload. On message and dispatch actions an
// explicit empty UntrustedVars list differs from omission, which lets the Hub
// derive the opt-ins.
type Action struct {
	Type              string            `json:"type"`
	AgentID           string            `json:"agentId,omitempty"`
	AgentName         string            `json:"agentName,omitempty"`
	Message           string            `json:"message,omitempty"`
	Interrupt         bool              `json:"interrupt,omitempty"`
	Plain             bool              `json:"plain,omitempty"`
	Wake              bool              `json:"wake,omitempty"`
	Offline           string            `json:"offline,omitempty"`
	QueueTTLSeconds   int               `json:"queueTtlSeconds,omitempty"`
	Body              string            `json:"body,omitempty"`
	Target            string            `json:"target,omitempty"`
	ReplyInThread     bool              `json:"replyInThread,omitempty"`
	NameConflict      string            `json:"nameConflict,omitempty"`
	Template          string            `json:"template,omitempty"`
	Task              string            `json:"task,omitempty"`
	Branch            string            `json:"branch,omitempty"`
	Labels            map[string]string `json:"labels,omitempty"`
	Ephemeral         bool              `json:"ephemeral,omitempty"`
	GitHubToken       string            `json:"githubToken,omitempty"`
	AgentRole         string            `json:"agentRole,omitempty"`
	ReuseMessage      string            `json:"reuseMessage,omitempty"`
	AckComment        *AckComment       `json:"ackComment,omitempty"`
	UntrustedVars     *[]string         `json:"untrustedVars,omitempty"`
	NoAuth            bool              `json:"noAuth,omitempty"`
	Command           []string          `json:"command,omitempty"`
	TimeoutSeconds    int               `json:"timeoutSeconds,omitempty"`
	ContextAttributes []string          `json:"contextAttributes,omitempty"`
}

type AckComment struct {
	Body string `json:"body"`
}

// ReadAction separates writable fields from Hub authority observations.
// Request retains an explicit role, including legacy explicit roles. A stored
// default is never converted into a new explicit role. The Hub can return both
// target selectors and omit an empty opt-in list. Reconcile those projections
// with the declared configuration before using Request in a PATCH.
type ReadAction struct {
	Request            Action
	StoredAgentRole    string
	AgentRoleSource    string
	EffectiveAgentRole string
}

// DecodeActions accepts a trigger definition response. Only an absent actions
// field permits fallback to the legacy action. An unreadable element makes the
// entire list unusable, even for metadata-only planning.
func DecodeActions(definition json.RawMessage) ([]ReadAction, error) {
	var envelope struct {
		Action        json.RawMessage `json:"action"`
		Actions       json.RawMessage `json:"actions"`
		ActionsBroken bool            `json:"actionsBroken"`
	}
	if err := json.Unmarshal(definition, &envelope); err != nil {
		return nil, errors.New("invalid Hub trigger definition response")
	}
	if envelope.ActionsBroken {
		return nil, errors.New("Hub reports a broken trigger action list")
	}
	var entries []json.RawMessage
	if envelope.Actions == nil {
		entries = []json.RawMessage{envelope.Action}
	} else if err := json.Unmarshal(envelope.Actions, &entries); err != nil {
		return nil, errors.New("invalid Hub trigger actions array")
	}
	if err := validateActionCount(len(entries)); err != nil {
		return nil, err
	}
	actions := make([]ReadAction, 0, len(entries))
	for i, entry := range entries {
		action, err := decodeAction(entry)
		if err != nil {
			return nil, fmt.Errorf("actions[%d]: %w", i, err)
		}
		actions = append(actions, action)
	}
	return actions, nil
}

func decodeAction(raw json.RawMessage) (ReadAction, error) {
	var wire struct {
		Action
		AgentRoleSource    string `json:"agentRoleSource"`
		EffectiveAgentRole string `json:"effectiveAgentRole"`
		CommandRedacted    bool   `json:"commandRedacted"`
		Argc               int    `json:"argc"`
		CommandSHA256      string `json:"commandSha256"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return ReadAction{}, errors.New("invalid or unsupported Hub action payload")
	}
	if wire.CommandRedacted || wire.Argc != 0 || wire.CommandSHA256 != "" {
		return ReadAction{}, ErrRedactedAction
	}
	if err := validateAction(wire.Action); err != nil {
		return ReadAction{}, err
	}
	action := ReadAction{Request: wire.Action}
	if wire.Type != DispatchAgent {
		if wire.AgentRoleSource != "" || wire.EffectiveAgentRole != "" {
			return ReadAction{}, errors.New("unexpected Hub action authority fields")
		}
		return action, nil
	}
	if !validRole(wire.EffectiveAgentRole) {
		return ReadAction{}, errors.New("unsupported effective Hub action role")
	}
	action.StoredAgentRole = wire.AgentRole
	action.AgentRoleSource = wire.AgentRoleSource
	action.EffectiveAgentRole = wire.EffectiveAgentRole
	switch wire.AgentRoleSource {
	case "", "explicit":
	case "installation_default", "ladder":
		action.Request.AgentRole = ""
	default:
		return ReadAction{}, errors.New("unsupported Hub action role source")
	}
	return action, nil
}

// EncodeActions validates and encodes the canonical request array without
// mirroring a legacy action. Source policies and permissions remain Hub checks.
func EncodeActions(actions []Action) (json.RawMessage, error) {
	if err := validateActionCount(len(actions)); err != nil {
		return nil, err
	}
	for i, action := range actions {
		if err := validateAction(action); err != nil {
			return nil, fmt.Errorf("actions[%d]: %w", i, err)
		}
	}
	encoded, err := json.Marshal(actions)
	if err != nil {
		return nil, err
	}
	if len(encoded) > 64*1024 {
		return nil, errors.New("trigger actions exceed 64 KiB")
	}
	return encoded, nil
}

// ValidateActionContext checks deterministic restrictions across definition
// blocks. It does not evaluate experiment gates, source replay protection,
// delegation, target capabilities, or live rights.
func ValidateActionContext(actions []Action, sourceKind string, matchTypes []string, subjectMode string) error {
	for i, action := range actions {
		if sourceKind != "github" && (action.Type == GitHubComment || action.AckComment != nil) {
			return fmt.Errorf("actions[%d]: GitHub comments require a GitHub source", i)
		}
		if action.Type == GitHubComment && action.ReplyInThread {
			if len(matchTypes) == 0 || slices.ContainsFunc(matchTypes, func(matchType string) bool {
				return !strings.HasPrefix(matchType, "github.pull_request_review_comment.")
			}) {
				return fmt.Errorf("actions[%d]: replyInThread requires only pull request review comment event types", i)
			}
		}
		if action.Type == Exec && subjectMode == "reuse" {
			return fmt.Errorf("actions[%d]: exec does not support subject mode reuse", i)
		}
	}
	return nil
}

func validateActionCount(count int) error {
	if count < 1 || count > MaxActions {
		return fmt.Errorf("specify between 1 and %d trigger actions", MaxActions)
	}
	return nil
}

func validateAction(action Action) error {
	var allowed []string
	switch action.Type {
	case Message:
		allowed = []string{"agentId", "agentName", "message", "interrupt", "plain", "wake", "offline", "queueTtlSeconds", "untrustedVars"}
		if (action.AgentID == "" && action.AgentName == "") || action.Message == "" || len(action.Message) > 16*1024 {
			return errors.New("message action requires a target agent and a non-empty message of at most 16 KiB")
		}
		if !slices.Contains([]string{"", "skip", "queue"}, action.Offline) {
			return errors.New("message offline must be skip or queue")
		}
		if ttl := action.QueueTTLSeconds; ttl != 0 && (action.Offline != "queue" || ttl < 60 || ttl > 172800) {
			return errors.New("queueTtlSeconds requires offline queue and must be between 60 and 172800")
		}
	case GitHubComment:
		allowed = []string{"body", "target", "replyInThread", "untrustedVars"}
		target := strings.TrimSpace(action.Target)
		if action.Body == "" || len(action.Body) > 65536 || !utf8.ValidString(action.Body) ||
			strings.ContainsRune(action.Body, 0) || (target != "" && target != "event") {
			return errors.New("github.comment requires a non-empty body of at most 65536 bytes and supports only the event target")
		}
	case DispatchAgent:
		allowed = []string{"agentName", "nameConflict", "template", "task", "branch", "labels", "ephemeral", "githubToken", "agentRole", "reuseMessage", "ackComment", "untrustedVars", "noAuth"}
		if err := validateDispatch(action); err != nil {
			return err
		}
	case Exec:
		allowed = []string{"agentId", "agentName", "command", "timeoutSeconds", "contextAttributes"}
		if err := validateExec(action); err != nil {
			return err
		}
	default:
		return errors.New("unsupported trigger action type")
	}
	// Match the allow-list against the serialized fields so the check follows
	// the DTO's presence and omission rules.
	encoded, err := json.Marshal(action)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		return err
	}
	for name := range fields {
		if name != "type" && !slices.Contains(allowed, name) {
			return fmt.Errorf("field %s is not supported on %s actions", name, action.Type)
		}
	}
	return nil
}

func validateDispatch(action Action) error {
	switch {
	case action.Template != "" && (!utf8.ValidString(action.Template) || !filepath.IsLocal(action.Template) ||
		strings.Contains(action.Template, "${") || strings.ContainsAny(action.Template, "/\\\x00") ||
		strings.HasPrefix(action.Template, ":") || action.Template == "." || action.Template == ".."):
		return errors.New("dispatch template must be a literal reference")
	case len(action.Task) > 16*1024:
		return errors.New("dispatch task exceeds 16 KiB")
	case !slices.Contains([]string{"", "suffix", "skip"}, action.NameConflict):
		return errors.New("nameConflict must be suffix or skip")
	case action.Ephemeral:
		return errors.New("ephemeral dispatch is not supported by the Hub")
	case !slices.Contains([]string{"", "installation", "user_preferred"}, action.GitHubToken):
		return errors.New("githubToken must be installation or user_preferred")
	case !validRole(action.AgentRole) || (action.NoAuth && action.AgentRole != "" && action.AgentRole != "none"):
		return errors.New("invalid dispatch role or role and noAuth combination")
	case len(action.Labels) > 13:
		return errors.New("dispatch supports at most 13 author labels")
	}
	for _, key := range []string{"trigger", "trigger_event", "trigger_source", "scion.dev/github-token-source-project"} {
		if _, ok := action.Labels[key]; ok {
			return errors.New("dispatch labels cannot set Hub provenance keys")
		}
	}
	return nil
}

func validRole(role string) bool {
	return slices.Contains([]string{"", "none", "readonly", "baseline", "full"}, role)
}

func validateExec(action Action) error {
	if action.AgentID == "" && action.AgentName == "" {
		return errors.New("exec action requires a target agent")
	}
	if n := len(action.Command); n < 1 || n > 64 || action.Command[0] == "" {
		return errors.New("exec command requires between 1 and 64 arguments and a non-empty executable")
	}
	total := 0
	for _, arg := range action.Command {
		total += len(arg)
		if len(arg) > 4096 || strings.ContainsRune(arg, 0) || strings.Contains(arg, "${") {
			return errors.New("exec arguments cannot exceed 4096 bytes or contain NUL or template placeholders")
		}
	}
	if total > 16384 {
		return errors.New("exec command exceeds 16384 bytes")
	}
	if action.TimeoutSeconds < 0 || action.TimeoutSeconds > 3600 {
		return errors.New("exec timeoutSeconds must be between 0 and 3600")
	}
	if len(action.ContextAttributes) > 32 {
		return errors.New("exec supports at most 32 contextAttributes keys")
	}
	for _, key := range action.ContextAttributes {
		if len(key) < 1 || len(key) > 64 || strings.Trim(key, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_.-") != "" {
			return errors.New("invalid exec contextAttributes key")
		}
	}
	return nil
}
