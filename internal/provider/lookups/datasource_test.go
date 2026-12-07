package lookups

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
)

// This double only serves the explicitly allowed project-credential reads.
// Any mutation or additional lookup, including an App-admin lookup, fails.
type fixtureReader struct {
	t     *testing.T
	reads []fixtureRead
	next  int
}

type fixtureRead struct {
	path, file string
	err        error
	replace    [][2]string
}

func (r *fixtureReader) Get(_ context.Context, path string, out any) error {
	r.t.Helper()
	if r.next == len(r.reads) {
		r.t.Fatalf("unexpected GET %s", path)
	}
	read := r.reads[r.next]
	r.next++
	if path != read.path {
		r.t.Fatalf("GET %s, want %s", path, read.path)
	}
	if read.err != nil {
		return read.err
	}
	payload, err := os.ReadFile(filepath.Join("testdata", read.file))
	if err != nil {
		return err
	}
	for _, pair := range read.replace {
		if !bytes.Contains(payload, []byte(pair[0])) {
			r.t.Fatalf("fixture %s does not contain %s", read.file, pair[0])
		}
		payload = bytes.Replace(payload, []byte(pair[0]), []byte(pair[1]), 1)
	}
	return json.Unmarshal(payload, out)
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

	reader := &fixtureReader{t: t, reads: reads}
	var configured datasource.ConfigureResponse
	dataSource.(datasource.DataSourceWithConfigure).Configure(ctx, datasource.ConfigureRequest{ProviderData: reader}, &configured)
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
	if reader.next != len(reads) {
		t.Fatalf("completed %d of %d expected reads: %v", reader.next, len(reads), resp.Diagnostics)
	}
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
		getError    error
		errorDetail string
	}{
		{name: "project scope", project: projectID, file: "template-project.json"},
		{name: "global scope", file: "template-global.json"},
		{name: "foreign scope", project: otherProject, file: "template-project.json", errorDetail: "belongs to another project"},
		{name: "missing target", file: "template-project.json", errorDetail: "project_id is required"},
		{name: "pending upload", project: projectID, file: "template-pending.json", errorDetail: "pending"},
		{name: "hidden or absent", project: projectID, getError: errors.New("HTTP 404 not_found"), errorDetail: "not visible"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := map[string]tftypes.Value{"id": stringValue(templateID)}
			if tt.project != "" {
				config["project_id"] = stringValue(tt.project)
			}
			resp := readDataSource(t, NewTemplate(), "scion_template", config,
				fixtureRead{path: "/templates/" + templateID, file: tt.file, err: tt.getError})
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

func TestGitHubPreflightWithProjectReader(t *testing.T) {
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
				{path: presetsPath, err: errors.New("HTTP 404 not_found: route not found")},
			},
			errorDetail: "GitHub preset catalog",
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
	for _, item := range resp.Diagnostics.Errors() {
		if strings.Contains(item.Detail(), detail) {
			if !resp.State.Raw.IsNull() {
				t.Fatal("failed read returned state")
			}
			return
		}
	}
	t.Fatalf("expected error containing %q, got %v", detail, resp.Diagnostics)
}
