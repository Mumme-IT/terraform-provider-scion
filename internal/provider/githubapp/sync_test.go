package githubapp_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/githubapp"
	"github.com/hashicorp/terraform-plugin-framework/action"
)

func TestSyncPermissionsIsExplicitAndReportsAffectedProjects(t *testing.T) {
	const route = "/api/v1/github-app/sync-permissions"
	var calls atomic.Int32
	server := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		assertActionRequest(t, r, route)
		fmt.Fprint(w, `{"app_permissions":{"contents":"read"},"affected_projects":[{"project_id":"p1","project_name":"acme","missing_permissions":["contents:write"]}],"affected_count":1}`)
	})
	operation := configureAction(t, fixtureClient(t, server, fixtureToken), githubapp.NewSyncPermissionsAction(), "scion_github_app_sync_permissions")
	if got := calls.Load(); got != 0 {
		t.Fatalf("configuration triggered %d requests", got)
	}
	response, progress := invokeAction(t, operation)
	if response.Diagnostics.HasError() || len(response.Diagnostics.Warnings()) != 1 {
		t.Fatalf("expected warning for affected project: %v", response.Diagnostics)
	}
	if !strings.Contains(response.Diagnostics.Warnings()[0].Detail(), "1 project") {
		t.Fatalf("missing affected project count: %v", response.Diagnostics)
	}
	if len(progress) != 1 || !strings.Contains(progress[0], "1 app permission") || !strings.Contains(progress[0], "1 project") {
		t.Fatalf("unexpected progress: %v", progress)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("invocation sent %d requests; want 1", got)
	}
}

func configureAction(t *testing.T, client *hub.Client, operation action.Action, name string) action.Action {
	t.Helper()
	ctx := t.Context()
	var metadata action.MetadataResponse
	operation.Metadata(ctx, action.MetadataRequest{ProviderTypeName: "scion"}, &metadata)
	if metadata.TypeName != name {
		t.Fatalf("action name = %q; want %q", metadata.TypeName, name)
	}
	var schema action.SchemaResponse
	operation.Schema(ctx, action.SchemaRequest{}, &schema)
	if schema.Diagnostics.HasError() || len(schema.Schema.Attributes) != 0 || len(schema.Schema.Blocks) != 0 {
		t.Fatalf("expected an action with no inputs: %v", schema)
	}
	var configured action.ConfigureResponse
	operation.(action.ActionWithConfigure).Configure(ctx, action.ConfigureRequest{ProviderData: client}, &configured)
	if configured.Diagnostics.HasError() {
		t.Fatalf("configure action: %v", configured.Diagnostics)
	}
	return operation
}

func invokeAction(t *testing.T, operation action.Action) (action.InvokeResponse, []string) {
	t.Helper()
	var progress []string
	response := action.InvokeResponse{SendProgress: func(event action.InvokeProgressEvent) {
		progress = append(progress, event.Message)
	}}
	operation.Invoke(t.Context(), action.InvokeRequest{}, &response)
	return response, progress
}

func assertActionRequest(t *testing.T, r *http.Request, route string) {
	t.Helper()
	if r.Method != http.MethodPost || r.URL.RequestURI() != route || r.ContentLength != 0 ||
		r.Header.Get("Authorization") != "Bearer "+fixtureToken {
		t.Errorf("unexpected action request: %s %s (body length %d)", r.Method, r.URL, r.ContentLength)
	}
}
