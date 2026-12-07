package githubrouting

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const textDescription = "Specify public reply text with valid UTF-8, no NUL bytes, and at most 1024 bytes. Use an empty string to clear the text."

func validReplyText(text string) bool {
	return len(text) <= 1024 && utf8.ValidString(text) && !strings.ContainsRune(text, 0)
}

type settingsValues struct {
	Reply bool   `json:"unmatched_command_reply"`
	Text  string `json:"unmatched_command_text"`
}

type settingsReadiness struct {
	Ready     *bool      `json:"ready"`
	CheckedAt *time.Time `json:"checked_at"`
	Error     string     `json:"error"`
}

func (r settingsReadiness) status() string {
	switch {
	case r.Error != "":
		return "unavailable"
	case *r.Ready:
		return "ready"
	default:
		return "not_ready"
	}
}

type settingsRouting struct {
	IsPrimary *bool  `json:"is_primary"`
	Status    string `json:"status"`
	Primary   *struct {
		ID string `json:"id"`
	} `json:"primary_project"`
}

type settingsSnapshot struct {
	Reply     *bool             `json:"unmatched_command_reply"`
	Text      *string           `json:"unmatched_command_text"`
	Readiness settingsReadiness `json:"readiness"`
	Routing   settingsRouting   `json:"routing"`
	Warnings  []string          `json:"warnings"`
	Error     *struct{}         `json:"error"` // Reject error envelopes without retaining any fields.
}

func (s settingsSnapshot) warnsMultiProject() bool {
	return slices.Contains(s.Warnings, "multi_project_repo")
}

func (s settingsSnapshot) values() settingsValues {
	return settingsValues{Reply: *s.Reply, Text: *s.Text}
}

func (s settingsSnapshot) validate(projectID string) error {
	if s.Error != nil || s.Reply == nil || s.Text == nil || !validReplyText(*s.Text) || s.Readiness.Ready == nil || s.Routing.IsPrimary == nil {
		return errors.New("the Hub did not return a complete GitHub trigger settings response")
	}
	switch s.Routing.Status {
	case activeRoute:
		if s.Routing.Primary == nil || !projectUUID.MatchString(s.Routing.Primary.ID) ||
			*s.Routing.IsPrimary != (s.Routing.Primary.ID == projectID) {
			return errors.New("the Hub returned inconsistent active primary routing for the project")
		}
	case "", noPrimary, stalePrimary:
		if s.Routing.Primary != nil || *s.Routing.IsPrimary {
			return errors.New("the Hub reported an active primary where none was expected")
		}
	default:
		return errors.New("the Hub returned an unsupported project routing status")
	}
	return nil
}

func (p projectScope) readSettings(ctx context.Context, client *hub.Client) (settingsSnapshot, error) {
	if _, err := p.confirm(ctx, client); err != nil {
		return settingsSnapshot{}, err
	}
	result, err := p.settingsRequest(ctx, client, http.MethodGet, nil)
	if err != nil {
		return settingsSnapshot{}, err
	}
	if _, err := p.confirm(ctx, client); err != nil {
		return settingsSnapshot{}, err
	}
	return result, nil
}

func (p projectScope) settingsRequest(ctx context.Context, client *hub.Client, method string, body *settingsValues) (settingsSnapshot, error) {
	req := hub.Request{Method: method, Segments: p.path("trigger-sources", "github")}
	if body != nil {
		req.Body = body
	}
	var result settingsSnapshot
	if err := request(ctx, client, req, &result, http.StatusOK); err != nil {
		return settingsSnapshot{}, err
	}
	return result, result.validate(p.project)
}

func timestampValue(timestamp time.Time) types.String {
	return types.StringValue(timestamp.UTC().Format(time.RFC3339Nano))
}
