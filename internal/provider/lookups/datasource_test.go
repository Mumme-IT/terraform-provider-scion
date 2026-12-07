package lookups

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const (
	projectID     = "b08e1f02-7a95-45d0-81d0-8347a6696601"
	otherProject  = "b08e1f02-7a95-45d0-81d0-8347a6696602"
	templateID    = "b08e1f02-7a95-45d0-81d0-8347a6696603"
	projectPath   = "/projects/" + projectID
	githubPath    = projectPath + "/github"
	dialectsPath  = projectPath + "/triggers/dialects"
	readinessPath = projectPath + "/trigger-sources/github"
	presetsPath   = "/trigger-presets?source=github"
	fixturePrefix = "/fixture"
	projectToken  = "project-user-token"
)

type fixtureRead struct {
	path, file string
	status     int
	code       string
	retryAfter string
	replace    [][2]string
}

func readFixture(t *testing.T, w http.ResponseWriter, read fixtureRead) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	status := read.status
	if status == 0 {
		status = http.StatusOK
	}
	if read.code != "" {
		w.Header().Set("X-Request-ID", "fixture-read")
		if read.retryAfter != "" {
			w.Header().Set("Retry-After", read.retryAfter)
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]string{"code": read.code, "message": "fixture secret " + projectToken},
		})
		return
	}
	payload, err := os.ReadFile(filepath.Join("testdata", read.file))
	if err != nil {
		t.Error(err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	for _, pair := range read.replace {
		if !bytes.Contains(payload, []byte(pair[0])) {
			t.Errorf("fixture %s does not contain %s", read.file, pair[0])
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		payload = bytes.Replace(payload, []byte(pair[0]), []byte(pair[1]), 1)
	}
	w.WriteHeader(status)
	_, _ = w.Write(payload)
}

func newFixtureClient(t *testing.T, reads []fixtureRead) *hub.Client {
	t.Helper()
	var received atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		index := int(received.Add(1)) - 1
		if index >= len(reads) {
			t.Errorf("unexpected %s %s", req.Method, req.RequestURI)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		read := reads[index]
		if want := fixturePrefix + "/api/v1" + read.path; req.Method != http.MethodGet ||
			req.RequestURI != want || req.Header.Get("Authorization") != "Bearer "+projectToken ||
			req.Body != http.NoBody {
			t.Errorf("unexpected request: %s %s; want bodyless GET %s with project credential", req.Method, req.RequestURI, want)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		readFixture(t, w, read)
	}))
	t.Cleanup(func() {
		server.Close()
		if got := int(received.Load()); got != len(reads) {
			t.Errorf("completed %d of %d expected reads", got, len(reads))
		}
	})
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL+fixturePrefix+"/api/v1", projectToken, roots)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func readDataSource(t *testing.T, dataSource datasource.DataSource, typeName string, config map[string]tftypes.Value, reads ...fixtureRead) datasource.ReadResponse {
	t.Helper()
	ctx := context.Background()
	var metadata datasource.MetadataResponse
	dataSource.Metadata(ctx, datasource.MetadataRequest{ProviderTypeName: "scion"}, &metadata)
	if metadata.TypeName != typeName {
		t.Fatalf("type name %q, want %q", metadata.TypeName, typeName)
	}
	var schemaResponse datasource.SchemaResponse
	dataSource.Schema(ctx, datasource.SchemaRequest{}, &schemaResponse)
	objectType := schemaResponse.Schema.Type().TerraformType(ctx).(tftypes.Object)
	for name, attributeType := range objectType.AttributeTypes {
		if _, ok := config[name]; !ok {
			config[name] = tftypes.NewValue(attributeType, nil)
		}
	}

	client := newFixtureClient(t, reads)
	var configured datasource.ConfigureResponse
	dataSource.(datasource.DataSourceWithConfigure).Configure(ctx, datasource.ConfigureRequest{ProviderData: client}, &configured)
	if configured.Diagnostics.HasError() {
		t.Fatal(configured.Diagnostics)
	}
	req := datasource.ReadRequest{Config: tfsdk.Config{
		Raw:    tftypes.NewValue(objectType, config),
		Schema: schemaResponse.Schema,
	}}
	resp := datasource.ReadResponse{
		State: tfsdk.State{Raw: tftypes.NewValue(objectType, nil), Schema: schemaResponse.Schema},
	}
	dataSource.Read(ctx, req, &resp)
	return resp
}

func stringValue(value string) tftypes.Value {
	return tftypes.NewValue(tftypes.String, value)
}

func stateString(t *testing.T, resp datasource.ReadResponse, key string) string {
	t.Helper()
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	var value types.String
	diags := resp.State.GetAttribute(context.Background(), path.Root(key), &value)
	if diags.HasError() || value.IsNull() || value.IsUnknown() {
		t.Fatalf("no state value for %s: %v", key, diags)
	}
	return value.ValueString()
}

func TestProjectHostedReferenceStoresCanonicalID(t *testing.T) {
	resp := readDataSource(t, NewProject(), "scion_project", map[string]tftypes.Value{
		"project_ref": stringValue(projectID + "__review"),
	}, fixtureRead{path: projectPath, file: "project.json"})
	if got := stateString(t, resp, "id"); got != projectID {
		t.Fatalf("id = %q, want %q", got, projectID)
	}
	if got := stateString(t, resp, "name"); got != "Review" {
		t.Fatalf("name = %q, want Review", got)
	}
}

func TestTemplateLookupRequiresPublishedTemplateInTargetScope(t *testing.T) {
	tests := []struct {
		name        string
		project     string
		file        string
		status      int
		code        string
		errorDetail string
	}{
		{name: "project scope", project: projectID, file: "template-project.json"},
		{name: "global scope", file: "template-global.json"},
		{name: "foreign scope", project: otherProject, file: "template-project.json", errorDetail: "belongs to another project"},
		{name: "missing target", file: "template-project.json", errorDetail: "project_id is required"},
		{name: "pending upload", project: projectID, file: "template-pending.json", errorDetail: "pending"},
		{name: "hidden or absent", project: projectID, status: http.StatusNotFound, code: "not_found", errorDetail: "not visible"},
		{name: "unexpected success status", file: "template-global.json", status: http.StatusCreated, errorDetail: "HTTP 201; expected HTTP 200"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := map[string]tftypes.Value{"id": stringValue(templateID)}
			if tt.project != "" {
				config["project_id"] = stringValue(tt.project)
			}
			resp := readDataSource(t, NewTemplate(), "scion_template", config,
				fixtureRead{path: "/templates/" + templateID, file: tt.file, status: tt.status, code: tt.code})
			if tt.errorDetail != "" {
				assertReadError(t, resp, tt.errorDetail)
				return
			}
			if got := stateString(t, resp, "status"); got != "active" {
				t.Fatalf("status = %q, want active", got)
			}
		})
	}
}

func TestProjectGitHubReportsAssociationAndPermissionsIndependently(t *testing.T) {
	resp := readDataSource(t, NewProjectGitHub(), "scion_project_github", map[string]tftypes.Value{
		"project_id": stringValue(projectID),
	}, fixtureRead{path: githubPath, file: "project-github.json"})
	if got := stateString(t, resp, "repository"); got != "acme/review" {
		t.Fatalf("repository = %q, want acme/review", got)
	}
	if got := stateString(t, resp, "app_metadata_checked_at"); got != "2026-12-07T04:30:00Z" {
		t.Fatalf("metadata checked at = %q", got)
	}
	for key, want := range map[string]bool{"authorized": true, "verified": true, "write_allowed": false} {
		var got types.Bool
		diags := resp.State.GetAttribute(context.Background(), path.Root(key), &got)
		if diags.HasError() || got.IsNull() || got.ValueBool() != want {
			t.Fatalf("%s = %v, want %v", key, got, want)
		}
	}
	for key, want := range map[string]string{
		"app_granted_permissions": "write", "effective_token_permissions": "read",
	} {
		var got types.Map
		diags := resp.State.GetAttribute(context.Background(), path.Root(key), &got)
		if diags.HasError() || got.Elements()["contents"] != types.StringValue(want) {
			t.Fatalf("%s contents = %v, want %q", key, got, want)
		}
	}
}

func TestGitHubPreflightWithProjectCredential(t *testing.T) {
	tests := []struct {
		name        string
		reads       []fixtureRead
		errorDetail string
		status      string
	}{
		{
			name: "single recipient with read-only binding",
			reads: githubPreflightReads(
				fixtureRead{path: githubPath, file: "project-github.json"},
				fixtureRead{path: readinessPath, file: "github-trigger-settings.json"},
			),
			status: "none",
		},
		{
			name: "explicit primary with another candidate",
			reads: githubPreflightReads(
				fixtureRead{path: githubPath, file: "project-github.json"},
				fixtureRead{path: readinessPath, file: "github-trigger-primary.json"},
			),
			status: "ok",
		},
		{
			name: "general gate open but GitHub route unavailable",
			reads: []fixtureRead{
				{path: dialectsPath, file: "trigger-dialects.json"},
				{path: presetsPath, status: http.StatusNotFound, code: "not_found"},
			},
			errorDetail: "read GitHub preset catalog: Hub GET request failed: HTTP 404 (not_found); request ID fixture-read",
		},
		{
			name: "credential lacks trigger read access",
			reads: []fixtureRead{
				{path: dialectsPath, status: http.StatusForbidden, code: "forbidden"},
			},
			errorDetail: "read project trigger dialects: Hub GET request failed: HTTP 403 (forbidden)",
		},
		{
			name: "rate limited without a retry",
			reads: []fixtureRead{
				{path: dialectsPath, status: http.StatusTooManyRequests, code: "rate_limited", retryAfter: "23"},
			},
			errorDetail: "HTTP 429 (rate_limited); retry after 23s; request ID fixture-read",
		},
		{
			name: "incompatible preset version",
			reads: []fixtureRead{
				{path: dialectsPath, file: "trigger-dialects.json"},
				{path: presetsPath, file: "trigger-presets.json", replace: [][2]string{{`"version": 1`, `"version": 2`}}},
			},
			errorDetail: "version 1",
		},
		{
			name: "wrong project response",
			reads: githubPreflightReads(fixtureRead{path: githubPath, file: "project-github.json",
				replace: [][2]string{{projectID, otherProject}}}),
			errorDetail: "did not identify the requested project",
		},
		{
			name: "wrong repository",
			reads: githubPreflightReads(fixtureRead{path: githubPath, file: "project-github.json",
				replace: [][2]string{{`"repo": "review"`, `"repo": "different"`}}}),
			errorDetail: "repository",
		},
		{
			name: "correct repository on wrong installation",
			reads: githubPreflightReads(fixtureRead{path: githubPath, file: "project-github.json",
				replace: [][2]string{{`"installation_id": 7654321`, `"installation_id": 7654322`}}}),
			errorDetail: "expected installation 7654321",
		},
		{
			name: "cached positive association with another installation owner",
			reads: githubPreflightReads(fixtureRead{path: githubPath, file: "project-github.json",
				replace: [][2]string{{`"account_login": "acme"`, `"account_login": "different"`}}}),
			errorDetail: "installation account",
		},
		{
			name: "verified but unauthorized association",
			reads: githubPreflightReads(fixtureRead{path: githubPath, file: "project-github.json",
				replace: [][2]string{{`"authorized": true`, `"authorized": false`}}}),
			errorDetail: "not authorized",
		},
		{
			name: "positive authorization without verification",
			reads: githubPreflightReads(fixtureRead{path: githubPath, file: "project-github.json",
				replace: [][2]string{{`"verified": true`, `"verified": false`}}}),
			errorDetail: "not verified",
		},
		{
			name: "App grant cannot substitute for token read scope",
			reads: githubPreflightReads(fixtureRead{path: githubPath, file: "project-github.json",
				replace: [][2]string{{`"effective": {"contents": "read", `, `"effective": {`}}}),
			errorDetail: "effective installation token lacks contents:read",
		},
		{
			name: "effective token permission exceeds the App grant",
			reads: githubPreflightReads(fixtureRead{path: githubPath, file: "project-github.json",
				replace: [][2]string{{`"effective": {"contents": "read"`, `"effective": {"checks": "read", "contents": "read"`}}}),
			errorDetail: "checks:read exceeds or conflicts",
		},
		{
			name: "project source readiness independently reports missing App events",
			reads: githubPreflightReads(
				fixtureRead{path: githubPath, file: "project-github.json"},
				fixtureRead{path: readinessPath, file: "github-trigger-settings.json",
					replace: [][2]string{{`"missing_events": []`, `"missing_events": ["pull_request"]`}}},
			),
			errorDetail: `missing events: ["pull_request"]`,
		},
		{
			name: "App ready but repository inaccessible",
			reads: githubPreflightReads(fixtureRead{path: githubPath, file: "project-github.json",
				replace: [][2]string{{`"status": null`, `"status": {"state": "error", "error_code": "repo_not_accessible", "last_checked": "2026-12-07T04:30:00Z"}`}}}),
			errorDetail: "repo_not_accessible",
		},
		{
			name: "primary points elsewhere",
			reads: githubPreflightReads(
				fixtureRead{path: githubPath, file: "project-github.json"},
				fixtureRead{path: readinessPath, file: "github-trigger-primary.json",
					replace: [][2]string{{projectID, otherProject}, {`"is_primary": true`, `"is_primary": false`}}},
			),
			errorDetail: "another primary project",
		},
		{
			name: "stale primary",
			reads: githubPreflightReads(
				fixtureRead{path: githubPath, file: "project-github.json"},
				fixtureRead{path: readinessPath, file: "github-trigger-settings.json",
					replace: [][2]string{{`"status": "none"`, `"status": "stale_primary"`}}},
			),
			errorDetail: "stale_primary",
		},
		{
			name: "fan-out without primary",
			reads: githubPreflightReads(
				fixtureRead{path: githubPath, file: "project-github.json"},
				fixtureRead{path: readinessPath, file: "github-trigger-settings.json",
					replace: [][2]string{{`"other_projects": []`, `"other_projects": ["Other"]`}, {`"_capabilities"`, `"warnings": ["multi_project_repo"], "_capabilities"`}}},
			),
			errorDetail: "multi_project_repo",
		},
		{
			name: "missing routing status is not a single target",
			reads: githubPreflightReads(
				fixtureRead{path: githubPath, file: "project-github.json"},
				fixtureRead{path: readinessPath, file: "github-trigger-settings.json",
					replace: [][2]string{{`"status": "none"`, `"status": ""`}}},
			),
			errorDetail: "did not establish a GitHub route",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := readDataSource(t, NewProjectGitHubTriggerSettings(), "scion_project_github_trigger_settings", map[string]tftypes.Value{
				"project_id":      stringValue(projectID + "__review"),
				"repository":      stringValue("Acme/Review"),
				"installation_id": tftypes.NewValue(tftypes.Number, int64(7654321)),
			}, tt.reads...)
			if tt.errorDetail != "" {
				assertReadError(t, resp, tt.errorDetail)
				return
			}
			if got := stateString(t, resp, "routing_status"); got != tt.status {
				t.Fatalf("routing status = %q, want %q", got, tt.status)
			}
			if got := stateString(t, resp, "id"); got != projectID {
				t.Fatalf("id = %q, want %q", got, projectID)
			}
		})
	}
}

func githubPreflightReads(projectReads ...fixtureRead) []fixtureRead {
	return append([]fixtureRead{
		{path: dialectsPath, file: "trigger-dialects.json"},
		{path: presetsPath, file: "trigger-presets.json"},
	}, projectReads...)
}

func assertReadError(t *testing.T, resp datasource.ReadResponse, detail string) {
	t.Helper()
	found := false
	for _, item := range resp.Diagnostics.Errors() {
		if strings.Contains(item.Detail(), projectToken) {
			t.Fatal("read error exposed fixture token")
		}
		if strings.Contains(item.Detail(), detail) {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected error containing %q, got %v", detail, resp.Diagnostics)
	}
	if !resp.State.Raw.IsNull() {
		t.Fatal("failed read returned state")
	}
}
