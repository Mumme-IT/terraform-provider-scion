package webhook_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
)

func TestWebhookTriggerTLSContract(t *testing.T) {
	raw, err := os.ReadFile("testdata/8333e761/webhook-trigger.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Baseline      string          `json:"baseline"`
		ProjectID     string          `json:"projectId"`
		EndpointID    string          `json:"endpointId"`
		TriggerID     string          `json:"triggerId"`
		Create        json.RawMessage `json:"create"`
		Active        json.RawMessage `json:"active"`
		SourceDeleted json.RawMessage `json:"sourceDeleted"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Baseline != "8333e761f381d4baa0ea8019712aa76ec97ea03d" ||
		fixture.ProjectID != projectID || fixture.EndpointID != endpointID {
		t.Fatal("Fixture does not identify the pinned baseline and endpoint")
	}
	triggerCollection := strings.TrimSuffix(collection, "webhook-endpoints") + "triggers"
	triggerItem := triggerCollection + "/" + fixture.TriggerID
	var phase atomic.Int32
	server, schema, client := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/auth/me":
			_, _ = fmt.Fprint(w, callerJSON)
		case r.Method == http.MethodGet && r.URL.Path == item && phase.Load() < 3:
			_, _ = fmt.Fprint(w, endpointJSON)
		case r.Method == http.MethodPost && r.URL.Path == triggerCollection && phase.CompareAndSwap(0, 1):
			requireJSONBody(t, r, string(fixture.Create))
			w.Header().Set("ETag", `"1"`)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(fixture.Active)
		case r.Method == http.MethodGet && r.URL.Path == triggerItem && phase.CompareAndSwap(1, 2):
			w.Header().Set("ETag", `"1"`)
			_, _ = w.Write(fixture.Active)
		case r.Method == http.MethodDelete && r.URL.Path == item && phase.CompareAndSwap(2, 3):
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == triggerItem && phase.CompareAndSwap(3, 4):
			w.Header().Set("ETag", `"1"`)
			_, _ = w.Write(fixture.SourceDeleted)
		default:
			t.Errorf("Unexpected contract request at phase %d: %s %s", phase.Load(), r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	// Drive the trigger side with the Hub client until scion_trigger supports
	// webhook sources. The endpoint side runs through the Terraform protocol.
	trigger := func(request hub.Request, wantHTTP int, wantStatus, wantReason string) {
		t.Helper()
		var row struct {
			ID        string `json:"id"`
			ProjectID string `json:"projectId"`
			Source    struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"source"`
			Status   string `json:"status"`
			Reason   string `json:"statusReason"`
			Revision int64  `json:"authorizationRevision"`
		}
		response, err := client.Do(t.Context(), request, &row)
		if err != nil || response.StatusCode != wantHTTP ||
			response.ETag == nil || *response.ETag != 1 || row.Revision != 1 ||
			row.ID != fixture.TriggerID || row.ProjectID != projectID || row.Source.Kind != "webhook" ||
			row.Source.ID != endpointID || row.Status != wantStatus || row.Reason != wantReason {
			t.Fatalf("Unexpected trigger response: %+v %+v %v", response, row, err)
		}
	}
	routes := []string{"projects", projectID, "triggers"}
	trigger(hub.Request{Method: http.MethodPost, Segments: routes, Body: fixture.Create}, http.StatusCreated, "active", "")
	get := hub.Request{Method: http.MethodGet, Segments: append(routes, fixture.TriggerID)}
	trigger(get, http.StatusOK, "active", "")
	imported, err := server.ImportResourceState(t.Context(), &tfprotov6.ImportResourceStateRequest{
		TypeName: typeName, ID: projectID + "/" + endpointID,
	})
	requireNoDiagnostics(t, err, imported.Diagnostics)
	prior := imported.ImportedResources[0]
	empty := makeValue(t, schema.ResourceSchemas[typeName], nil)
	planAndApply(t, server, prior.State, empty, empty, prior.Private)
	trigger(get, http.StatusOK, "paused", "source_deleted")
}
