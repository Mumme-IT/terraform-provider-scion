package schedule

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"strings"
	"time"
	_ "time/tzdata" // Terraform installations need not provide an IANA zone database.
)

// definition contains only owned fields. In particular, status cannot enter a
// create or patch request, and omitted PATCH fields remain untouched on the Hub.
type definition struct {
	Name      string  `json:"name,omitempty"`
	Cron      string  `json:"cronExpr,omitempty"`
	Zone      *string `json:"timeZone,omitempty"`
	EventType string  `json:"eventType,omitempty"`
	Payload   string  `json:"payload,omitempty"`
}

func normalizeZone(zone string) string {
	if zone == "" {
		return "UTC"
	}
	return zone
}

func (s remoteSchedule) definition() definition {
	zone := normalizeZone(s.Zone)
	return definition{s.Name, s.Cron, &zone, s.EventType, s.Payload}
}

type definitionError struct{ attribute, detail string }

func (e *definitionError) Error() string { return e.detail }

func (d definition) validate() error {
	if d.Name == "" {
		return &definitionError{"name", "Use a nonempty schedule name."}
	}
	switch fields := strings.Fields(d.Cron); {
	case len(fields) != 5, strings.HasPrefix(fields[0], "CRON_TZ="), strings.HasPrefix(fields[0], "TZ="), strings.HasPrefix(fields[0], "@"):
		return &definitionError{"cron_expr", "Use five standard cron fields without a descriptor or time zone prefix."}
	}
	if d.Zone == nil || *d.Zone == "" || *d.Zone == "Local" || len(*d.Zone) > 64 || strings.TrimSpace(*d.Zone) != *d.Zone {
		return &definitionError{"time_zone", "Use UTC or an IANA time zone name."}
	}
	if _, err := time.LoadLocation(*d.Zone); err != nil {
		return &definitionError{"time_zone", "Use UTC or an IANA time zone name."}
	}
	if d.EventType != "message" && d.EventType != "dispatch_agent" {
		return &definitionError{"event_type", "Only message and dispatch_agent definitions can be managed. Exec schedules are available as metadata only."}
	}
	if _, err := parsePayload(d.EventType, d.Payload); err != nil {
		return &definitionError{"payload_json", err.Error()}
	}
	return nil
}

// parsePayload accepts only the pinned API's non-exec field names and types.
// Check duplicates before comparing objects because the Hub uses Go JSON
// decoding and would otherwise silently interpret the last occurrence.
func parsePayload(eventType, payload string) (map[string]any, error) {
	textFields, boolFields := []string{"agentId", "agentName", "message"}, []string{"interrupt", "plain", "wake"}
	if eventType == "dispatch_agent" {
		textFields, boolFields = []string{"agentName", "template", "task", "branch"}, []string{"noAuth"}
	}
	fields := map[string]bool{}
	for _, field := range textFields {
		fields[field] = true
	}
	for _, field := range boolFields {
		fields[field] = false
	}
	decoder := json.NewDecoder(strings.NewReader(payload))
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return nil, errors.New("Use a JSON object for the schedule payload.")
	}
	values := map[string]any{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, errors.New("Use a valid JSON object for the schedule payload.")
		}
		key, ok := token.(string)
		text, allowed := fields[key]
		if !ok || !allowed || values[key] != nil {
			return nil, errors.New("The schedule payload has an unknown or duplicate field.")
		}
		value, err := decoder.Token()
		if err != nil {
			return nil, errors.New("Use a valid JSON object for the schedule payload.")
		}
		switch value.(type) {
		case string:
			if text {
				values[key] = value
			}
		case bool:
			if !text {
				values[key] = value
			}
		}
		if values[key] == nil {
			return nil, errors.New("A schedule payload field has the wrong type.")
		}
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return nil, errors.New("Use a valid JSON object for the schedule payload.")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("Use a single JSON object for the schedule payload.")
	}
	return values, nil
}

func (d definition) patch(desired definition) definition {
	var patch definition
	if d.Name != desired.Name {
		patch.Name = desired.Name
	}
	if d.Cron != desired.Cron {
		patch.Cron = desired.Cron
	}
	if *d.Zone != *desired.Zone {
		patch.Zone = desired.Zone
	}
	if d.EventType != desired.EventType {
		patch.EventType = desired.EventType
		patch.Payload = desired.Payload
	} else if !equalPayload(d.EventType, d.Payload, desired.Payload) {
		patch.Payload = desired.Payload
	}
	return patch
}

func (d definition) matches(other definition) bool {
	return d.patch(other) == (definition{})
}

func equalPayload(eventType, left, right string) bool {
	if left == right {
		return true
	}
	a, errA := parsePayload(eventType, left)
	b, errB := parsePayload(eventType, right)
	return errA == nil && errB == nil && maps.Equal(a, b)
}
