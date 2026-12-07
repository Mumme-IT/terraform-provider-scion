package triggeraction

import (
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

const fixtureToken = "fixture-only-bearer"

type fixtureTrigger struct {
	ID                    string `json:"id"`
	ProjectID             string `json:"projectId"`
	Status                string `json:"status"`
	StatusReason          string `json:"statusReason,omitempty"`
	AuthorizationRevision *int64 `json:"authorizationRevision,omitempty"`
}

type fixtureResponse struct {
	StatusCode int
	ErrorCode  string
	RequestID  string
	RetryAfter string
	ETag       string
	Body       string
	Trigger    fixtureTrigger
}

func triggerResult(status, reason string, revision int64) fixtureResponse {
	return fixtureResponse{
		StatusCode: http.StatusOK,
		ETag:       strconv.Quote(strconv.FormatInt(revision, 10)),
		Trigger: fixtureTrigger{
			ProjectID:             testProjectID,
			ID:                    testTriggerID,
			Status:                status,
			StatusReason:          reason,
			AuthorizationRevision: &revision,
		},
	}
}

func (res fixtureResponse) write(w http.ResponseWriter) error {
	if res.ETag != "" {
		w.Header().Set("ETag", res.ETag)
	}
	if res.RequestID != "" {
		w.Header().Set("X-Request-ID", res.RequestID)
	}
	if res.RetryAfter != "" {
		w.Header().Set("Retry-After", res.RetryAfter)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(res.StatusCode)
	switch {
	case res.Body != "":
		_, err := io.WriteString(w, res.Body)
		return err
	case res.StatusCode >= 400:
		_, err := fmt.Fprintf(w, `{"error":{"code":%q,"message":"fixture-body-secret"}}`, res.ErrorCode)
		return err
	default:
		return json.NewEncoder(w).Encode(res.Trigger)
	}
}

type clientStep struct {
	call         string
	result       fixtureResponse
	dropResponse bool
}

type scriptedHub struct {
	mu    sync.Mutex
	steps []clientStep
	calls []string
}

func (f *scriptedHub) start(t *testing.T) *hub.Client {
	t.Helper()
	server := f.serve(t)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL, fixtureToken, roots)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func (f *scriptedHub) serve(t *testing.T) *httptest.Server {
	t.Helper()
	item := "/api/v1/projects/" + testProjectID + "/triggers/" + testTriggerID
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		checkFixtureRequest(t, req)
		f.mu.Lock()
		defer f.mu.Unlock()
		call := req.Method + " " + req.URL.EscapedPath()
		switch call {
		case http.MethodGet + " " + item:
			call = "read"
		case http.MethodPost + " " + item + "/pause":
			call = "pause"
		case http.MethodPost + " " + item + "/resume":
			call = "resume"
		}
		index := len(f.calls)
		f.calls = append(f.calls, call)
		if index >= len(f.steps) || call != f.steps[index].call {
			t.Errorf("unexpected Hub fixture call %q", call)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		step := f.steps[index]
		if step.dropResponse {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error("cannot drop fixture response:", err)
				return
			}
			if err := conn.Close(); err != nil {
				t.Error("cannot close fixture connection:", err)
			}
			return
		}
		if err := step.result.write(w); err != nil {
			t.Error("cannot send fixture response:", err)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func (f *scriptedHub) checkCalls(t *testing.T, want ...string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.calls, want) {
		t.Fatalf("Hub fixture calls %v, want %v", f.calls, want)
	}
}

func checkFixtureRequest(t *testing.T, req *http.Request) {
	t.Helper()
	if req.TLS == nil || req.Header.Get("Authorization") != "Bearer "+fixtureToken {
		t.Error("fixture did not receive HTTPS with its synthetic token")
	}
	if req.URL.RawQuery != "" || req.Header.Get("If-Match") != "" ||
		req.Header.Get("Idempotency-Key") != "" || req.Header.Get("X-Idempotency-Key") != "" {
		t.Error("action sent an unexpected query or write precondition")
	}
	if body, err := io.ReadAll(req.Body); err != nil || len(body) != 0 {
		t.Error("action sent an unexpected request body")
	}
}
