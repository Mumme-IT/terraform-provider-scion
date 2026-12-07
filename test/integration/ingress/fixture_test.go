//go:build scion_ingress_fixture && !no_sqlite

package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/GoogleCloudPlatform/scion/pkg/apiclient"
	"github.com/GoogleCloudPlatform/scion/pkg/hub/githubapp"
	"github.com/GoogleCloudPlatform/scion/pkg/hub/trigger"
	"github.com/GoogleCloudPlatform/scion/pkg/hub/trigger/source"
	"github.com/GoogleCloudPlatform/scion/pkg/store"
	"github.com/GoogleCloudPlatform/scion/pkg/triggerrule"
	"github.com/GoogleCloudPlatform/scion/pkg/util"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

const (
	t06RepoOwner = "ingress-fixture"
	t06Repo      = t06RepoOwner + "/widgets"
	t06AppSlug   = "ingress-fixture-app"
	t06Label     = "agent:review"
	t06SenderID  = 12345
	t06Task      = "Read the trigger event file and report its event ID."
	t06PRLabel   = "github.pull_request.labeled"
)

type t06Fixture struct {
	hub          *Server
	server       *httptest.Server
	token        string
	signingKey   string
	appID        int64
	installation int64
	project      string
	trigger      string
}

func TestScionT06Ingress(t *testing.T) {
	interfaces, err := net.Interfaces()
	require.NoError(t, err)
	require.Len(t, interfaces, 1, "run this fixture with run.sh in a private network namespace")
	require.NotZero(t, interfaces[0].Flags&net.FlagLoopback, "only loopback may be available")

	logger := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	t.Cleanup(func() { slog.SetDefault(logger) })
	f := newT06Fixture(t)

	t.Run("bad_signature", func(t *testing.T) {
		d := f.delivery(t, "pull_request", nil)
		d.signature = signGitHubBody(uuid.NewString(), d.body)
		f.reject(t, d, http.StatusUnauthorized, "unauthorized", "invalid webhook signature")
	})
	t.Run("wrong_app_target", func(t *testing.T) {
		d := f.delivery(t, "pull_request", nil)
		d.appID++
		f.reject(t, d, http.StatusBadRequest, "invalid_request", "wrong target")
	})
	t.Run("github_gate_disabled", func(t *testing.T) {
		setTriggerExperimentsForG1bTest(t, f.hub, true, false)
		defer setTriggerExperimentsForG1bTest(t, f.hub, true, true)
		f.ingress(t, f.delivery(t, "pull_request", nil), http.StatusOK, "ignored", "")
	})
	t.Run("no_sender_object", func(t *testing.T) {
		d := f.delivery(t, "pull_request", func(body map[string]any) { delete(body, "sender") })
		f.reject(t, d, http.StatusBadRequest, "invalid_request", "invalid payload")
	})
	t.Run("own_app_bot", func(t *testing.T) {
		d := f.delivery(t, "pull_request", func(body map[string]any) {
			sender := body["sender"].(map[string]any)
			sender["login"], sender["type"] = t06AppSlug+"[bot]", "Bot"
		})
		f.ingress(t, d, http.StatusAccepted, "ignored", "self")
	})
	require.Empty(t, f.eventIDs(t))
	require.Empty(t, f.fires(t, ""))

	var positiveID string
	t.Run("match_diagnose_and_redeliver", func(t *testing.T) {
		d := f.delivery(t, "pull_request", nil)
		positiveID = f.queued(t, d)
		e := f.processed(t, positiveID, t06PRLabel)
		require.Equal(t, "false", e.Attributes["is_fork"])
		fire := f.failedDispatch(t, e)
		f.simulate(t, positiveID, t06PRLabel, trigger.CandidateOutcomeMatched, "", -1)

		var rendered TriggerRenderResponse
		f.api(t, http.MethodPost, "/triggers/"+f.trigger+"/render?eventId="+positiveID, nil, http.StatusOK, &rendered)
		require.Zero(t, len(rendered.Errors), "render errors")
		require.NotNil(t, rendered.Slots.Task)
		require.True(t, strings.Contains(rendered.Slots.Task.Rendered, t06Task), "render did not include fixture task")
		t.Logf("render event_id=%s HTTP=200 errors=0", positiveID)
		require.Equal(t, []string{fire}, f.fireIDs(t, positiveID))

		replay := f.ingress(t, d, http.StatusAccepted, "duplicate", "")
		require.Equal(t, []source.AcceptedEvent{{ProjectID: f.project, EventID: positiveID, Status: "duplicate"}}, replay.Events)
		require.Equal(t, []string{positiveID}, f.eventIDs(t))
		replayed := f.processed(t, positiveID, t06PRLabel)
		require.Equal(t, e.ProcessedAt, replayed.ProcessedAt)
		require.Equal(t, []string{fire}, f.fireIDs(t, positiveID))
	})

	cases := []struct {
		name       string
		family     string
		action     string
		edit       func(map[string]any)
		reason     string
		falseIndex int
	}{
		{"other_sender", "pull_request", "labeled", func(b map[string]any) {
			b["sender"].(map[string]any)["id"] = t06SenderID + 1
		}, trigger.CandidateReasonElementFalse, 1},
		{"missing_sender_id", "pull_request", "labeled", func(b map[string]any) {
			delete(b["sender"].(map[string]any), "id")
		}, trigger.CandidateReasonElementFalse, 1},
		{"different_label_delta", "pull_request", "labeled", func(b map[string]any) {
			b["label"] = map[string]any{"name": "other-label"}
			b["pull_request"].(map[string]any)["labels"] = []map[string]any{{"name": t06Label}, {"name": "other-label"}}
		}, trigger.CandidateReasonElementFalse, 0},
		{"issue", "issues", "labeled", nil, trigger.CandidateReasonTypes, -1},
		{"unlabeled", "pull_request", "unlabeled", func(b map[string]any) {
			b["action"] = "unlabeled"
			delete(b["pull_request"].(map[string]any), "labels")
		}, trigger.CandidateReasonTypes, -1},
		{"fork", "pull_request", "labeled", func(b map[string]any) {
			head := b["pull_request"].(map[string]any)["head"].(map[string]any)
			head["repo"] = map[string]any{"full_name": "fixture-fork/widgets"}
		}, trigger.CandidateReasonElementFalse, 0},
		{"third_party_bot", "pull_request", "labeled", func(b map[string]any) {
			sender := b["sender"].(map[string]any)
			sender["login"], sender["type"] = "other-fixture-app[bot]", "Bot"
		}, trigger.CandidateReasonElementFalse, 0},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			eid := f.queued(t, f.delivery(t, tt.family, tt.edit))
			eventType := "github." + tt.family + "." + tt.action
			e := f.processed(t, eid, eventType)
			switch tt.name {
			case "missing_sender_id":
				require.NotEmpty(t, e.Attributes["sender"])
				_, present := e.Attributes["sender_id"]
				require.False(t, present, "normalized sender_id exists")
			case "different_label_delta":
				require.Equal(t, "other-label", e.Attributes["label"])
				require.Contains(t, e.Lists["labels"], t06Label)
			case "fork":
				require.Equal(t, "true", e.Attributes["is_fork"])
			case "third_party_bot":
				require.Equal(t, "Bot", e.Attributes["sender_type"])
				require.Equal(t, strconv.Itoa(t06SenderID), e.Attributes["sender_id"])
			}
			require.Zero(t, e.MatchCount)
			require.Zero(t, e.FireCount)
			require.Empty(t, f.fireIDs(t, eid))
			f.simulate(t, eid, eventType, trigger.CandidateOutcomeNoMatch, tt.reason, tt.falseIndex)
			require.Empty(t, f.fireIDs(t, eid))
		})
	}

	t.Run("same_sender_id_after_login_change", func(t *testing.T) {
		eid := f.queued(t, f.delivery(t, "pull_request", func(b map[string]any) {
			b["sender"].(map[string]any)["login"] = "renamed-user"
		}))
		e := f.processed(t, eid, t06PRLabel)
		f.failedDispatch(t, e)
		f.simulate(t, eid, t06PRLabel, trigger.CandidateOutcomeMatched, "", -1)
	})

	t.Run("paused_trigger", func(t *testing.T) {
		var paused TriggerResponse
		f.api(t, http.MethodPost, "/triggers/"+f.trigger+"/pause", nil, http.StatusOK, &paused)
		require.Equal(t, store.TriggerStatusPaused, paused.Status)
		eid := f.queued(t, f.delivery(t, "pull_request", nil))
		e := f.processed(t, eid, t06PRLabel)
		require.Zero(t, e.MatchCount)
		require.Zero(t, e.FireCount)
		require.Empty(t, f.fireIDs(t, eid))
		f.simulate(t, eid, t06PRLabel, trigger.CandidateOutcomeSkipped, trigger.CandidateReasonPaused, -1)
		require.Empty(t, f.fireIDs(t, eid))
	})

	eventCount := len(cases) + 3
	require.Len(t, f.eventIDs(t), eventCount)
	require.Len(t, f.fireIDs(t, positiveID), 1, "redelivery or diagnosis created a second fire")
	require.Len(t, f.fires(t, ""), 2, "unexpected fire in local project")
	var agents ListAgentsResponse
	f.api(t, http.MethodGet, "/agents", nil, http.StatusOK, &agents)
	require.Empty(t, agents.Agents)
	require.Empty(t, agents.NextCursor)
	require.Zero(t, agents.TotalCount)
	require.False(t, agents.TotalCountApproximate)
	t.Logf("summary project_id=%s trigger_id=%s events=%d fires=2 fired=0 agents=0", f.project, f.trigger, eventCount)
}

func newT06Fixture(t *testing.T) t06Fixture {
	t.Helper()
	ctx := t.Context()
	// All IDs and credentials are synthetic. The Scion broker path is real,
	// but no broker is configured, so a matching dispatch cannot start an agent.
	token, err := apiclient.GenerateDevToken()
	require.NoError(t, err)
	f := t06Fixture{
		token: token, signingKey: uuid.NewString(), project: uuid.NewString(),
		appID: 1 + rand.Int64N(1_000_000_000), installation: 1 + rand.Int64N(1_000_000_000),
	}
	localGitHub := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(localGitHub.Close)
	cfg := testServerConfig()
	cfg.DevAuthToken = f.token
	cfg.GitHubAppConfig.AppID = f.appID
	cfg.GitHubAppConfig.AppSlug = t06AppSlug
	cfg.GitHubAppConfig.APIBaseURL = localGitHub.URL
	cfg.GitHubAppConfig.WebhookSecret = f.signingKey
	cfg.GitHubAppConfig.WebhooksEnabled = true
	s, err := newTestStore(t, filepath.Join(t.TempDir(), "hub.db"))
	require.NoError(t, err)
	f.hub, _ = testServerWithStoreConfig(t, s, cfg)

	admin := createAssocAdmin(t, s, "ingress-"+uuid.NewString())
	require.NoError(t, s.CreateGitHubInstallation(ctx, &store.GitHubInstallation{
		InstallationID: f.installation, AppID: f.appID, AccountLogin: t06RepoOwner,
		AccountType: "Organization", Repositories: []string{t06Repo}, Status: store.GitHubInstallationStatusActive,
	}))
	project := &store.Project{
		ID: f.project, Slug: "ingress-fixture", Name: "Ingress fixture",
		GitRemote: "https://" + githubapp.WebHostForAPIBaseURL(localGitHub.URL) + "/" + t06Repo + ".git",
		OwnerID:   DevUserID, CreatedBy: DevUserID, GitHubInstallationID: &f.installation,
	}
	require.NoError(t, s.CreateProject(ctx, project))
	require.NoError(t, f.hub.createProjectOwnerRoleBinding(ctx, f.project, DevUserID))
	setAdminBinding(t, s, project, f.installation, util.NormalizeGitRemote(project.GitRemote), admin.ID)

	templateID := uuid.NewString()
	require.NoError(t, s.CreateTemplate(ctx, &store.Template{
		ID: templateID, Name: "Local ingress fixture", Slug: "local-ingress-fixture", Harness: "claude",
		Scope: store.TemplateScopeProject, ScopeID: f.project, ProjectID: f.project, Status: store.TemplateStatusActive,
	}))
	setTriggerExperimentsForG1bTest(t, f.hub, true, true)
	f.hub.SetTriggerSimulateRateWindow(-1)
	require.NotNil(t, f.hub.startTriggerDrainer(ctx), "durable queue worker did not start")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		f.hub.stopTriggerDrainer(ctx)
	})
	f.server = httptest.NewServer(f.hub.Handler())
	f.server.Client().Timeout = 2 * time.Second
	f.server.Client().CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	t.Cleanup(f.server.Close)

	var compiled struct {
		Match   TriggerMatchSpec   `json:"match"`
		Subject TriggerSubjectSpec `json:"subject"`
	}
	body := compileTriggerPresetRequest{
		Preset: "github.label_added",
		Fields: map[string]any{
			"on": "pull_request", "label": t06Label,
			"include_forks": false, "allow_bots": false, "subject_mode": "new",
		},
	}
	f.jsonRequest(t, http.MethodPost, "/api/v1/trigger-presets/compile", body, http.StatusOK, &compiled)
	require.Equal(t, []string{t06PRLabel}, compiled.Match.Types)
	require.Len(t, compiled.Match.Rules, 1)
	require.Equal(t, "new", compiled.Subject.Mode)
	compiled.Match.Rules = append(compiled.Match.Rules, TriggerMatchRuleSpec{
		Dialect: "cel", Expr: fmt.Sprintf("('sender_id' in event.attributes) && event.attributes.sender_id == '%d'", t06SenderID),
	})
	compiled.Match.Form = nil
	var created TriggerResponse
	f.api(t, http.MethodPost, "/triggers", CreateTriggerRequest{
		Name: "pr-label-review", Source: TriggerSourceSpec{Kind: store.TriggerSourceKindGitHub},
		Match: &compiled.Match, Subject: &compiled.Subject,
		Actions: &[]TriggerActionSpec{{
			Type: store.TriggerActionDispatchAgent, Template: templateID, Task: t06Task,
			GithubToken: DispatchAgentGitHubTokenInstallation,
		}},
	}, http.StatusCreated, &created)
	_, err = uuid.Parse(created.ID)
	require.NoError(t, err)
	require.Equal(t, f.project, created.ProjectID)
	require.Equal(t, compiled.Match.Rules, created.Match.Rules)
	require.Empty(t, created.Match.Form)
	require.Equal(t, store.TriggerStatusActive, created.Status)
	f.trigger = created.ID
	return f
}

type t06Delivery struct {
	id        string
	event     string
	appID     int64
	body      []byte
	signature string
}

func (f t06Fixture) delivery(t *testing.T, event string, edit func(map[string]any)) t06Delivery {
	t.Helper()
	id := uuid.NewString()
	body := map[string]any{
		"action": "labeled", "number": 42,
		"installation": map[string]any{"id": f.installation},
		"repository":   map[string]any{"full_name": t06Repo, "private": true, "default_branch": "main"},
		"sender":       map[string]any{"id": t06SenderID, "login": "fixture-user", "type": "User"},
		"label":        map[string]any{"name": t06Label},
		// Make the signed body unique without changing the PR number or any rule input.
		"fixture_nonce": uuid.NewString(),
	}
	item := map[string]any{
		"number": 42, "user": map[string]any{"login": "fixture-author"},
		"labels": []map[string]any{{"name": t06Label}},
	}
	if event == "issues" {
		body["issue"] = item
	} else {
		repo := map[string]any{"full_name": t06Repo}
		item["base"] = map[string]any{"ref": "main", "sha": strings.Repeat("a", 40), "repo": repo}
		item["head"] = map[string]any{"ref": "fixture", "sha": strings.Repeat("b", 40), "repo": repo}
		body["pull_request"] = item
	}
	if edit != nil {
		edit(body)
	}
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	return t06Delivery{id: id, event: event, appID: f.appID, body: raw, signature: signGitHubBody(f.signingKey, raw)}
}

func (f t06Fixture) post(t *testing.T, d t06Delivery, status int, out any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, f.server.URL+"/api/v1/webhooks/github", bytes.NewReader(d.body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", d.event)
	req.Header.Set("X-GitHub-Delivery", d.id)
	req.Header.Set("X-Hub-Signature-256", d.signature)
	req.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
	req.Header.Set("X-GitHub-Hook-Installation-Target-ID", strconv.FormatInt(d.appID, 10))
	f.request(t, req, status, out)
}

func (f t06Fixture) reject(t *testing.T, d t06Delivery, status int, code, message string) {
	t.Helper()
	var response ErrorResponse
	f.post(t, d, status, &response)
	require.Equal(t, code, response.Error.Code)
	require.True(t, response.Error.Message == message, "unexpected ingress error class")
	t.Logf("local signed fixture delivery=%s HTTP=%d error=%s reason=%q", d.id, status, code, message)
}

func (f t06Fixture) ingress(t *testing.T, d t06Delivery, status int, result, reason string) source.AcceptedResponse {
	t.Helper()
	var response source.AcceptedResponse
	f.post(t, d, status, &response)
	require.Equal(t, result, response.Status)
	require.Equal(t, reason, response.Reason)
	if status == http.StatusAccepted {
		require.Equal(t, d.id, response.Delivery)
	}
	if result == "ignored" {
		require.Empty(t, response.Events)
	}
	require.Empty(t, response.SkippedProjects)
	t.Logf("local signed fixture delivery=%s HTTP=%d status=%s reason=%s events=%+v skipped_projects=%+v",
		d.id, status, result, reason, response.Events, response.SkippedProjects)
	return response
}

func (f t06Fixture) queued(t *testing.T, d t06Delivery) string {
	t.Helper()
	response := f.ingress(t, d, http.StatusAccepted, "queued", "")
	require.Len(t, response.Events, 1)
	event := response.Events[0]
	_, err := uuid.Parse(event.EventID)
	require.NoError(t, err)
	require.Equal(t, f.project, event.ProjectID)
	require.Equal(t, "queued", event.Status)
	return event.EventID
}

func (f t06Fixture) processed(t *testing.T, eventID, eventType string) TriggerEventSummaryResponse {
	t.Helper()
	var event TriggerEventSummaryResponse
	deadline := time.Now().Add(10 * time.Second)
	for {
		f.api(t, http.MethodGet, "/trigger-events/"+eventID, nil, http.StatusOK, &event)
		if event.Status != store.TriggerEventStatusPending {
			break
		}
		require.True(t, time.Now().Before(deadline), "worker did not process event %s within 10 seconds", eventID)
		time.Sleep(25 * time.Millisecond)
	}
	require.Equal(t, store.TriggerEventStatusProcessed, event.Status)
	require.NotNil(t, event.ProcessedAt)
	require.Equal(t, f.project, event.ProjectID)
	require.Equal(t, eventID, event.ID)
	require.Equal(t, eventType, event.Type)
	require.Equal(t, TriggerSourceSpec{Kind: "github", ID: strconv.FormatInt(f.installation, 10)}, event.Source)
	t.Logf("worker event_id=%s type=%s status=%s match_count=%d fire_count=%d", event.ID, event.Type, event.Status, event.MatchCount, event.FireCount)
	return event
}

func (f t06Fixture) simulate(t *testing.T, eventID, eventType, outcome, reason string, falseIndex int) {
	t.Helper()
	includeValues := false
	var response SimulateTriggersResponse
	f.api(t, http.MethodPost, "/triggers/simulate", SimulateTriggersRequest{
		EventID: eventID, TriggerIDs: []string{f.trigger}, IncludeValues: &includeValues,
	}, http.StatusOK, &response)
	require.Equal(t, eventID, response.Event.ID)
	require.Equal(t, eventType, response.Event.Type)
	require.False(t, response.Event.Synthetic)
	require.True(t, response.Event.Subject == "" && len(response.Event.Attributes) == 0, "simulate returned event values")
	require.Len(t, response.Candidates, 1)
	candidate := response.Candidates[0]
	require.Equal(t, f.trigger, candidate.Trigger.ID)
	require.Equal(t, outcome, candidate.Outcome)
	require.Equal(t, reason, candidate.Reason)
	require.True(t, candidate.Subject == nil || candidate.Subject.Value == "", "simulate returned subject value")
	switch {
	case outcome == trigger.CandidateOutcomeMatched:
		require.Len(t, candidate.Elements, 2)
		for i, element := range candidate.Elements {
			require.Equal(t, i, element.Index)
			require.Equal(t, "cel", element.Dialect)
			require.Equal(t, triggerrule.MatchClassMatched, element.Class)
		}
	case falseIndex >= 0:
		require.Len(t, candidate.Elements, falseIndex+1)
		element := candidate.Elements[falseIndex]
		require.Equal(t, falseIndex, element.Index)
		require.Equal(t, "cel", element.Dialect)
		require.Equal(t, triggerrule.MatchClassFalse, element.Class, "expected false, without a CEL error")
	}
	t.Logf("simulation event_id=%s trigger_id=%s include_values=false outcome=%s reason=%s false_rule_index=%d",
		eventID, f.trigger, outcome, reason, falseIndex)
}

func (f t06Fixture) failedDispatch(t *testing.T, event TriggerEventSummaryResponse) string {
	t.Helper()
	require.Equal(t, 1, event.MatchCount)
	require.Zero(t, event.FireCount, "event fireCount counts successful fires")
	fires := f.fires(t, event.ID)
	require.Len(t, fires, 1)
	fire := fires[0]
	require.NotNil(t, fire.FinishedAt)
	require.Equal(t, event.ID, fire.EventID)
	require.Equal(t, f.trigger, fire.TriggerID)
	require.Equal(t, f.project, fire.ProjectID)
	require.Equal(t, store.TriggerActionDispatchAgent, fire.ActionType)
	require.Equal(t, store.TriggerFireStatusFailed, fire.Status)
	require.True(t, strings.Contains(fire.Error, "No runtime brokers available for this project"), "unexpected failure class")
	require.Empty(t, fire.ResultRef)
	require.Empty(t, fire.TargetAgentID)
	t.Logf("fire id=%s event_id=%s trigger_id=%s action=%s status=%s cause=no_local_runtime_broker",
		fire.ID, event.ID, f.trigger, fire.ActionType, fire.Status)
	return fire.ID
}

func (f t06Fixture) fireIDs(t *testing.T, eventID string) []string {
	t.Helper()
	var ids []string
	for _, fire := range f.fires(t, eventID) {
		ids = append(ids, fire.ID)
	}
	return ids
}

func (f t06Fixture) fires(t *testing.T, eventID string) []TriggerFireResponse {
	t.Helper()
	// A single project has at most two expected fires. Fail instead of
	// mistaking an incomplete or caller-filtered page for a negative result.
	var response ListTriggerFiresResponse
	query := "/trigger-fires?limit=200"
	if eventID != "" {
		query += "&eventId=" + eventID
	}
	f.api(t, http.MethodGet, query, nil, http.StatusOK, &response)
	require.Empty(t, response.Scope)
	require.Empty(t, response.NextCursor)
	require.Equal(t, response.TotalCount, len(response.Fires))
	return response.Fires
}

func (f t06Fixture) eventIDs(t *testing.T) []string {
	t.Helper()
	var response ListTriggerEventsResponse
	f.api(t, http.MethodGet, "/trigger-events?limit=200", nil, http.StatusOK, &response)
	require.Empty(t, response.Scope)
	require.Empty(t, response.NextCursor)
	require.Equal(t, response.TotalCount, len(response.Events))
	var ids []string
	for _, event := range response.Events {
		ids = append(ids, event.ID)
	}
	return ids
}

func (f t06Fixture) api(t *testing.T, method, path string, body any, status int, out any) {
	t.Helper()
	f.jsonRequest(t, method, "/api/v1/projects/"+f.project+path, body, status, out)
}

func (f t06Fixture) jsonRequest(t *testing.T, method, path string, body any, status int, out any) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, f.server.URL+path, reader)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("Content-Type", "application/json")
	f.request(t, req, status, out)
}

func (f t06Fixture) request(t *testing.T, req *http.Request, status int, out any) {
	t.Helper()
	response, err := f.server.Client().Do(req)
	require.NoError(t, err)
	defer response.Body.Close()
	if response.StatusCode != status {
		var apiError ErrorResponse
		_ = json.NewDecoder(response.Body).Decode(&apiError)
		t.Fatalf("%s %s: HTTP %d, want %d (code=%s)", req.Method, req.URL.Path, response.StatusCode, status, apiError.Error.Code)
	}
	require.NoError(t, json.NewDecoder(response.Body).Decode(out), "%s %s", req.Method, req.URL.Path)
}
