package trigger

import (
	"errors"
	"reflect"
	"slices"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/triggerextensions"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func actionFromModel(object types.Object) (Action, error) {
	if object.IsUnknown() {
		return Action{}, errUnknownDefinition
	}
	if object.IsNull() {
		return Action{}, errors.New("actions cannot contain null entries")
	}
	a := object.Attributes()
	for key, value := range a {
		switch key {
		case "stored_agent_role", "agent_role_source", "effective_agent_role", "resolved_agent_id", "observed_untrusted_vars":
			// Read-only fields can be unknown until apply.
		default:
			if containsUnknown(value) {
				return Action{}, errUnknownDefinition
			}
		}
	}
	role := text(a["agent_role"])
	if knownValue(a["agent_role"]) && role == "" {
		return Action{}, errors.New("omit agent_role to use the Hub default")
	}
	for _, field := range []string{"command", "context_attributes", "labels", "untrusted_vars"} {
		var values []attr.Value
		switch collection := a[field].(type) {
		case types.Map:
			for _, value := range collection.Elements() {
				values = append(values, value)
			}
		case interface{ Elements() []attr.Value }:
			values = collection.Elements()
		}
		if slices.ContainsFunc(values, attr.Value.IsNull) {
			return Action{}, errors.New("action " + field + " cannot contain null values")
		}
	}
	action := Action{
		Type: text(a["type"]), AgentID: text(a["agent_id"]), AgentName: text(a["agent_name"]),
		Message: text(a["message"]), Interrupt: boolean(a["interrupt"]), Plain: boolean(a["plain"]),
		Wake: boolean(a["wake"]), Offline: text(a["offline"]), QueueTTLSeconds: integer(a["queue_ttl_seconds"]),
		Body: text(a["body"]), Target: text(a["target"]), ReplyInThread: boolean(a["reply_in_thread"]),
		NameConflict: text(a["name_conflict"]), Template: text(a["template"]), Task: text(a["task"]),
		Branch: text(a["branch"]), Ephemeral: boolean(a["ephemeral"]), GitHubToken: text(a["github_token"]),
		AgentRole: role, ReuseMessage: text(a["reuse_message"]), NoAuth: boolean(a["no_auth"]),
		TimeoutSeconds: integer(a["timeout_seconds"]), Command: stringsFromModel(a["command"].(types.List).Elements()),
		ContextAttributes: stringsFromModel(a["context_attributes"].(types.Set).Elements()),
	}
	if ack := a["ack_comment"].(types.Object); !ack.IsNull() {
		action.AckComment = &triggerextensions.AckComment{Body: text(ack.Attributes()["body"])}
	}
	if labels := a["labels"].(types.Map).Elements(); len(labels) != 0 {
		action.Labels = make(map[string]string, len(labels))
		for key, value := range labels {
			action.Labels[key] = text(value)
		}
	}
	if knownValue(a["untrusted_vars"]) {
		values := stringsFromModel(a["untrusted_vars"].(types.List).Elements())
		action.UntrustedVars = &values
	}
	if isTargetAction(action) && action.AgentID != "" && action.AgentName != "" {
		return Action{}, errors.New("set only one target selector: agent_id or agent_name")
	}
	return action, nil
}

func hasUnknownSettings(model triggerModel) bool {
	for _, block := range []types.Object{model.Subject, model.Notify} {
		if block.IsUnknown() {
			return true
		}
		for key, value := range block.Attributes() {
			if key != "resolved_agent_id" && containsUnknown(value) {
				return true
			}
		}
	}
	return false
}

func actionToModel(action Action, role ActionRole, sourceKind string, hint map[string]attr.Value) map[string]attr.Value {
	id, name := action.AgentID, action.AgentName
	resolved := ""
	if isTargetAction(action) {
		resolved = id
		id, name = targetToModel(id, name, hint)
	}
	configuredRole := action.AgentRole
	if action.NoAuth && configuredRole == "none" && text(hint["agent_role"]) == "" {
		configuredRole = ""
	}
	var observed []string
	if action.UntrustedVars != nil {
		observed = *action.UntrustedVars
	}
	untrusted := types.ListNull(types.StringType)
	if configured := hint["untrusted_vars"]; knownValue(configured) &&
		slices.Equal(uniqueStrings(stringsFromModel(configured.(types.List).Elements())), observed) {
		untrusted = configured.(types.List)
	}
	ackType := map[string]attr.Type{"body": types.StringType}
	ack := types.ObjectNull(ackType)
	if action.AckComment != nil {
		ack = types.ObjectValueMust(ackType, map[string]attr.Value{"body": types.StringValue(action.AckComment.Body)})
	}
	labels := types.MapNull(types.StringType)
	if len(action.Labels) != 0 || knownValue(hint["labels"]) && len(hint["labels"].(types.Map).Elements()) == 0 {
		values := make(map[string]attr.Value, len(action.Labels))
		for key, value := range action.Labels {
			values[key] = types.StringValue(value)
		}
		labels = types.MapValueMust(types.StringType, values)
	}
	contextAttrs := types.SetNull(types.StringType)
	if len(action.ContextAttributes) != 0 || knownValue(hint["context_attributes"]) && len(hint["context_attributes"].(types.Set).Elements()) == 0 {
		contextAttrs = types.SetValueMust(types.StringType, stringsToModel(action.ContextAttributes))
	}
	return map[string]attr.Value{
		"type":     types.StringValue(action.Type),
		"agent_id": defaultedString(id, "", hint["agent_id"]), "agent_name": defaultedString(name, "", hint["agent_name"]),
		"resolved_agent_id": optionalString(resolved, nil),
		"message":           optionalString(action.Message, hint["message"]), "interrupt": optionalBool(action.Interrupt, hint["interrupt"]),
		"plain": optionalBool(action.Plain, hint["plain"]), "wake": optionalBool(action.Wake, hint["wake"]),
		"offline":           defaultedString(action.Offline, "skip", hint["offline"]),
		"queue_ttl_seconds": defaultedInt(action.QueueTTLSeconds, 86400, hint["queue_ttl_seconds"]),
		"body":              optionalString(action.Body, hint["body"]), "target": defaultedString(action.Target, "event", hint["target"]),
		"reply_in_thread": optionalBool(action.ReplyInThread, hint["reply_in_thread"]),
		"name_conflict":   optionalString(action.NameConflict, hint["name_conflict"]),
		"template":        optionalString(action.Template, hint["template"]), "task": optionalString(action.Task, hint["task"]),
		"branch": optionalString(action.Branch, hint["branch"]), "labels": labels,
		"ephemeral":    optionalBool(action.Ephemeral, hint["ephemeral"]),
		"github_token": defaultedString(action.GitHubToken, defaultGitHubToken(sourceKind), hint["github_token"]),
		"agent_role":   optionalString(configuredRole, hint["agent_role"]), "no_auth": optionalBool(action.NoAuth, hint["no_auth"]),
		"stored_agent_role": optionalString(role.Stored, nil), "agent_role_source": optionalString(role.Source, nil),
		"effective_agent_role": optionalString(role.Effective, nil),
		"reuse_message":        optionalString(action.ReuseMessage, hint["reuse_message"]), "ack_comment": ack,
		"untrusted_vars": untrusted, "observed_untrusted_vars": optionalList(observed, nil),
		"command":            optionalList(action.Command, hint["command"]),
		"timeout_seconds":    defaultedInt(action.TimeoutSeconds, 0, hint["timeout_seconds"]),
		"context_attributes": contextAttrs,
	}
}

func subjectFromModel(object types.Object) Subject {
	a := object.Attributes()
	return Subject{Mode: text(a["mode"]), Dialect: text(a["dialect"]), Expr: text(a["expr"]), CoalesceWindow: text(a["coalesce_window"])}
}

func subjectToModel(subject Subject, hint map[string]attr.Value) map[string]attr.Value {
	parsed, err := (Subject{CoalesceWindow: text(hint["coalesce_window"])}).Normalized()
	window := optionalString(subject.CoalesceWindow, hint["coalesce_window"])
	if value := hint["coalesce_window"]; knownValue(value) && err == nil && parsed.CoalesceWindow == subject.CoalesceWindow {
		window = value.(types.String)
	}
	dialect := subject.Dialect
	if dialect == "" {
		dialect = "cel"
	}
	return map[string]attr.Value{
		"mode": defaultedString(subject.Mode, "new", hint["mode"]), "dialect": defaultedString(dialect, "cel", hint["dialect"]),
		"expr": optionalString(subject.Expr, hint["expr"]), "coalesce_window": window,
	}
}

func notifyFromModel(object types.Object) *triggerextensions.Notify {
	if !knownValue(object) {
		return nil
	}
	a := object.Attributes()
	n := &triggerextensions.Notify{
		AgentID: text(a["agent_id"]), AgentName: text(a["agent_name"]),
		OnOutcomes: stringsFromModel(a["on_outcomes"].(types.List).Elements()),
	}
	if knownValue(a["user_notice"]) {
		enabled := boolean(a["user_notice"])
		n.UserNotice = &enabled
	}
	return n
}

func notifyToModel(notify *triggerextensions.Notify, hint map[string]attr.Value) map[string]attr.Value {
	id, name := targetToModel(notify.AgentID, notify.AgentName, hint)
	outcomes := types.ListValueMust(types.StringType, stringsToModel(notify.OnOutcomes))
	if value := hint["on_outcomes"]; knownValue(value) {
		configured := triggerextensions.Notify{OnOutcomes: stringsFromModel(value.(types.List).Elements())}
		if normalized, err := configured.Normalized(); err == nil && slices.Equal(normalized.OnOutcomes, notify.OnOutcomes) {
			outcomes = value.(types.List)
		}
	}
	return map[string]attr.Value{
		"on_outcomes": outcomes, "user_notice": types.BoolValue(*notify.UserNotice),
		"agent_id": defaultedString(id, "", hint["agent_id"]), "agent_name": defaultedString(name, "", hint["agent_name"]),
		"resolved_agent_id": optionalString(notify.AgentID, nil),
	}
}

func isTargetAction(action Action) bool {
	return action.Type == triggerextensions.Message || action.Type == triggerextensions.Exec
}

func targetToModel(id, name string, hint map[string]attr.Value) (string, string) {
	switch {
	case strings.TrimSpace(text(hint["agent_id"])) == id && id != "":
		return id, ""
	case strings.TrimSpace(text(hint["agent_name"])) == name && name != "":
		return "", name
	case id != "":
		return id, ""
	default:
		return "", name
	}
}

// definitionMatches compares normalized readback to authored settings. The
// Hub reports both target aliases, hides empty opt-ins, and can derive opt-ins
// when absent on writes. Only confirmation of a new write permits derivation.
func definitionMatches(actual, desired Definition, allowDerived bool) bool {
	if len(actual.Actions) != len(desired.Actions) {
		return false
	}
	actual.Actions = slices.Clone(actual.Actions)
	for i := range actual.Actions {
		got, want := &actual.Actions[i], desired.Actions[i]
		if isTargetAction(want) && sameTarget(got.AgentID, got.AgentName, want.AgentID, want.AgentName) {
			got.AgentID, got.AgentName = want.AgentID, want.AgentName
		}
		if got.NoAuth && want.NoAuth && got.AgentRole == "none" && want.AgentRole == "" {
			got.AgentRole = ""
		}
		switch {
		case want.UntrustedVars == nil && allowDerived:
			got.UntrustedVars = nil
		case got.UntrustedVars == nil && want.UntrustedVars != nil && len(*want.UntrustedVars) == 0:
			got.UntrustedVars = want.UntrustedVars
		}
	}
	if actual.Notify != nil && desired.Notify != nil &&
		sameTarget(actual.Notify.AgentID, actual.Notify.AgentName, desired.Notify.AgentID, desired.Notify.AgentName) {
		notify := *actual.Notify
		notify.AgentID, notify.AgentName = desired.Notify.AgentID, desired.Notify.AgentName
		actual.Notify = &notify
	}
	return reflect.DeepEqual(actual, desired)
}

func sameTarget(actualID, actualName, desiredID, desiredName string) bool {
	return (desiredID != "" || desiredName != "" || actualID == "" && actualName == "") &&
		(desiredID == "" || actualID == desiredID) && (desiredName == "" || actualName == desiredName)
}

func knownValue(value attr.Value) bool {
	return value != nil && !value.IsNull() && !value.IsUnknown()
}

func boolean(value attr.Value) bool {
	return value.(types.Bool).ValueBool()
}

func integer(value attr.Value) int {
	return int(value.(types.Int64).ValueInt64())
}

func stringsFromModel(elements []attr.Value) []string {
	values := make([]string, len(elements))
	for i, value := range elements {
		values[i] = text(value)
	}
	return values
}

func uniqueStrings(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if !slices.Contains(out, value) {
			out = append(out, value)
		}
	}
	return out
}

func stringsToModel(values []string) []attr.Value {
	out := make([]attr.Value, len(values))
	for i, value := range values {
		out[i] = types.StringValue(value)
	}
	return out
}

func optionalBool(actual bool, hint attr.Value) types.Bool {
	if actual || knownValue(hint) && !boolean(hint) {
		return types.BoolValue(actual)
	}
	return types.BoolNull()
}

func defaultedString(actual, defaultValue string, hint attr.Value) types.String {
	if knownValue(hint) {
		configured := strings.TrimSpace(text(hint))
		if actual == configured || configured == "" && actual == defaultValue {
			return hint.(types.String)
		}
	}
	return optionalString(actual, hint)
}

func defaultedInt(actual, defaultValue int, hint attr.Value) types.Int64 {
	if knownValue(hint) && integer(hint) == 0 && (actual == defaultValue || actual == 0) {
		return types.Int64Value(0)
	}
	if actual != 0 {
		return types.Int64Value(int64(actual))
	}
	return types.Int64Null()
}

func optionalList(actual []string, hint attr.Value) types.List {
	if len(actual) != 0 || knownValue(hint) && len(hint.(types.List).Elements()) == 0 {
		return types.ListValueMust(types.StringType, stringsToModel(actual))
	}
	return types.ListNull(types.StringType)
}
