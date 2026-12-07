package projectdirectory_test

import (
	"context"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/projectdirectory"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const (
	dataSourceType = "scion_project_shared_directories"
	projectID      = "a0000000-0000-4000-8000-000000000001"
	otherProjectID = "a0000000-0000-4000-8000-000000000002"
	fixtureToken   = "fixture-only"
	// Scion v0.4.0-preview.6 (8333e761): the directory list wraps declarations
	// with their container targets and omits false Boolean fields.
	projectDirectories = `{"sharedDirs":[
		{"name":"build-cache","read_only":true,"in_workspace":true,"target":"/workspace/.scion-volumes/build-cache","files":[{"content":"fixture-file-content"}]},
		{"name":"build-cache-old","target":"/scion-volumes/build-cache-old"}
	]}`
	otherProjectDirectories = `{"sharedDirs":[{"name":"build-cache","target":"/scion-volumes/build-cache"}]}`
)

func TestProjectSharedDirectoriesRead(t *testing.T) {
	var calls atomic.Int32
	server, schema := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		checkReadRequest(t, r)
		switch r.URL.Path {
		case "/api/v1/projects/" + projectID + "/shared-dirs":
			fmt.Fprint(w, projectDirectories)
		case "/api/v1/projects/" + otherProjectID + "/shared-dirs":
			fmt.Fprint(w, otherProjectDirectories)
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	for _, tt := range []struct {
		projectID string
		name      string
		want      []directoryMetadata
	}{
		{projectID, "", []directoryMetadata{
			{"build-cache", true, true, "/workspace/.scion-volumes/build-cache"},
			{"build-cache-old", false, false, "/scion-volumes/build-cache-old"},
		}},
		{projectID, "build-cache", []directoryMetadata{{"build-cache", true, true, "/workspace/.scion-volumes/build-cache"}}},
		{otherProjectID, "build-cache", []directoryMetadata{{"build-cache", false, false, "/scion-volumes/build-cache"}}},
		{projectID, "build-cache", []directoryMetadata{{"build-cache", true, true, "/workspace/.scion-volumes/build-cache"}}},
	} {
		response := read(t, server, tt.projectID, tt.name)
		if len(response.Diagnostics) != 0 {
			t.Fatalf("read returned diagnostics: %+v", *response.Diagnostics[0])
		}
		value, err := response.State.Unmarshal(schema.ValueType())
		if err != nil {
			t.Fatal(err)
		}
		state := stateAttributes(t, value)
		var gotProject string
		if err := state["project_id"].As(&gotProject); err != nil || gotProject != tt.projectID {
			t.Fatalf("project_id = %q, err = %v; want %q", gotProject, err, tt.projectID)
		}
		var directories []tftypes.Value
		if err := state["shared_directories"].As(&directories); err != nil || state["shared_directories"].IsNull() {
			t.Fatalf("shared_directories = %v, err = %v", state["shared_directories"], err)
		}
		got := make([]directoryMetadata, 0, len(directories))
		for _, directory := range directories {
			attributes := stateAttributes(t, directory)
			if len(attributes) != 4 {
				t.Fatalf("unexpected directory state: %v", attributes)
			}
			var metadata directoryMetadata
			for key, dest := range map[string]any{
				"name": &metadata.name, "read_only": &metadata.readOnly, "in_workspace": &metadata.inWorkspace, "target": &metadata.target,
			} {
				if err := attributes[key].As(dest); err != nil {
					t.Fatal(err)
				}
			}
			got = append(got, metadata)
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Fatalf("shared_directories = %+v; want %+v", got, tt.want)
		}
	}
	if calls.Load() != 4 {
		t.Fatalf("got %d requests, want one per read", calls.Load())
	}
}

func TestProjectSharedDirectoriesEmptyAndExactNameAbsent(t *testing.T) {
	server, schema := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		checkReadRequest(t, r)
		switch r.URL.Path {
		case "/api/v1/projects/" + projectID + "/shared-dirs":
			fmt.Fprint(w, `{"sharedDirs":[]}`)
		case "/api/v1/projects/" + otherProjectID + "/shared-dirs":
			fmt.Fprint(w, otherProjectDirectories)
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
	})
	response := read(t, server, projectID, "")
	if len(response.Diagnostics) != 0 {
		t.Fatalf("read returned diagnostics: %+v", *response.Diagnostics[0])
	}
	value, err := response.State.Unmarshal(schema.ValueType())
	if err != nil {
		t.Fatal(err)
	}
	directories := stateAttributes(t, value)["shared_directories"]
	var got []tftypes.Value
	if err := directories.As(&got); err != nil || directories.IsNull() || len(got) != 0 {
		t.Fatalf("shared_directories = %v, err = %v; want an empty list", directories, err)
	}
	checkReadError(t, schema, read(t, server, projectID, "build-cache"), "Shared directory not found", "build-cache")
	checkReadError(t, schema, read(t, server, otherProjectID, "build"), "Shared directory not found", `"build"`)
}

func TestProjectSharedDirectoriesRejectsIncompleteOrDeniedReads(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		body   string
		detail string
	}{
		{"missing list", http.StatusOK, `{}`, "incomplete shared directory list"},
		{"null list", http.StatusOK, `{"sharedDirs":null}`, "incomplete shared directory list"},
		{"partial list", http.StatusOK, `{"sharedDirs":[],"partial":true}`, "incomplete shared directory list"},
		{"truncated list", http.StatusOK, `{"sharedDirs":[],"truncated":true}`, "incomplete shared directory list"},
		{"unexpected cursor", http.StatusOK, `{"sharedDirs":[],"nextCursor":"fixture-only"}`, "incomplete shared directory list"},
		{"warning", http.StatusOK, `{"sharedDirs":[],"warnings":["fixture-only"]}`, "incomplete shared directory list"},
		{"embedded error", http.StatusOK, `{"sharedDirs":[],"error":{"message":"fixture-only"}}`, "incomplete shared directory list"},
		{"malformed JSON", http.StatusOK, `{"sharedDirs":[`, "invalid or unexpected JSON response"},
		{"missing target", http.StatusOK, `{"sharedDirs":[{"name":"build-cache"}]}`, "invalid or duplicate shared directory declaration"},
		{"unexpected target", http.StatusOK, `{"sharedDirs":[{"name":"build-cache","target":"/host/folder"}]}`, "invalid or duplicate shared directory declaration"},
		{"duplicate name", http.StatusOK, `{"sharedDirs":[{"name":"cache","target":"/scion-volumes/cache"},{"name":"cache","target":"/scion-volumes/cache"}]}`, "invalid or duplicate shared directory declaration"},
		{"partial status", http.StatusPartialContent, `{"sharedDirs":[]}`, "HTTP 206, expected 200"},
		{"unauthenticated", http.StatusUnauthorized, `{"error":{"code":"unauthorized","message":"fixture-only"}}`, "HTTP 401"},
		{"forbidden", http.StatusForbidden, `{"error":{"code":"forbidden","message":"fixture-only"}}`, "HTTP 403"},
		{"missing or hidden project", http.StatusNotFound, `{"error":{"code":"not_found","message":"fixture-only"}}`, "HTTP 404"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			server, schema := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				checkReadRequest(t, r)
				if r.URL.Path != "/api/v1/projects/"+projectID+"/shared-dirs" {
					t.Errorf("unexpected path: %s", r.URL.Path)
				}
				w.Header().Set("X-Request-ID", "http-fixture")
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			})
			checkReadError(t, schema, read(t, server, projectID, ""), "Cannot read project shared directories", tt.detail)
			if calls.Load() != 1 {
				t.Fatalf("got %d requests, want one", calls.Load())
			}
		})
	}
}

func TestProjectSharedDirectoriesRejectsNoncanonicalSelectorsWithoutRequest(t *testing.T) {
	server, schema := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid selector contacted the Hub: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	checkReadError(t, schema, read(t, server, "example-project", ""), "Invalid project UUID", "canonical lowercase project UUID")
	checkReadError(t, schema, read(t, server, projectID[:8], ""), "Invalid project UUID", "canonical lowercase project UUID")
	checkReadError(t, schema, read(t, server, strings.ToUpper(projectID), ""), "Invalid project UUID", "canonical lowercase project UUID")
	checkReadError(t, schema, read(t, server, projectID, "Build-Cache"), "Invalid shared directory name", "lowercase letters")
}

type directoryMetadata struct {
	name        string
	readOnly    bool
	inWorkspace bool
	target      string
}

type fixtureProvider struct{ client *hub.Client }

func (fixtureProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
}

func (fixtureProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}

func (p fixtureProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	resp.DataSourceData = p.client
}

func (fixtureProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{projectdirectory.NewProjectSharedDirectoriesDataSource}
}

func (fixtureProvider) Resources(context.Context) []func() resource.Resource { return nil }

func fixture(t *testing.T, handler http.HandlerFunc) (tfprotov6.ProviderServer, *tfprotov6.Schema) {
	t.Helper()
	hubServer := httptest.NewTLSServer(handler)
	t.Cleanup(hubServer.Close)
	pool := x509.NewCertPool()
	pool.AddCert(hubServer.Certificate())
	client, err := hub.NewWithRootCAs(hubServer.URL, fixtureToken, pool)
	if err != nil {
		t.Fatal(err)
	}
	server := providerserver.NewProtocol6(fixtureProvider{client: client})()
	schemas, err := server.GetProviderSchema(t.Context(), &tfprotov6.GetProviderSchemaRequest{})
	if err != nil || len(schemas.Diagnostics) != 0 {
		t.Fatalf("get provider schema: %v, %+v", err, schemas)
	}
	configured, err := server.ConfigureProvider(t.Context(), &tfprotov6.ConfigureProviderRequest{
		Config: &tfprotov6.DynamicValue{JSON: []byte(`{}`)},
	})
	if err != nil || len(configured.Diagnostics) != 0 {
		t.Fatalf("configure provider: %v, %+v", err, configured)
	}
	return server, schemas.DataSourceSchemas[dataSourceType]
}

func checkReadRequest(t *testing.T, r *http.Request) {
	t.Helper()
	if r.Method != http.MethodGet || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer "+fixtureToken {
		t.Errorf("unexpected request: %s %s", r.Method, r.URL)
	}
	if body, err := io.ReadAll(r.Body); err != nil || len(body) != 0 {
		t.Errorf("read must send no body; got %d bytes, err = %v", len(body), err)
	}
}

func read(t *testing.T, server tfprotov6.ProviderServer, projectID, name string) *tfprotov6.ReadDataSourceResponse {
	t.Helper()
	config := fmt.Sprintf(`{"project_id":%q}`, projectID)
	if name != "" {
		config = fmt.Sprintf(`{"project_id":%q,"name":%q}`, projectID, name)
	}
	resp, err := server.ReadDataSource(t.Context(), &tfprotov6.ReadDataSourceRequest{
		TypeName: dataSourceType,
		Config:   &tfprotov6.DynamicValue{JSON: []byte(config)},
	})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func checkReadError(t *testing.T, schema *tfprotov6.Schema, response *tfprotov6.ReadDataSourceResponse, summary, detail string) {
	t.Helper()
	if len(response.Diagnostics) != 1 {
		t.Fatalf("read must return one diagnostic: %+v", response)
	}
	diagnostic := response.Diagnostics[0]
	if diagnostic.Severity != tfprotov6.DiagnosticSeverityError || diagnostic.Summary != summary ||
		!strings.Contains(diagnostic.Detail, detail) || strings.Contains(diagnostic.Detail, fixtureToken) {
		t.Fatalf("unexpected diagnostic: %+v; want error %q containing %q", *diagnostic, summary, detail)
	}
	// The framework echoes the inputs in the error response. No directory
	// inventory should be published, including an empty one.
	if response.State != nil {
		value, err := response.State.Unmarshal(schema.ValueType())
		if err != nil {
			t.Fatal(err)
		}
		if !stateAttributes(t, value)["shared_directories"].IsNull() {
			t.Fatalf("failed read published directory metadata: %v", value)
		}
	}
}

func stateAttributes(t *testing.T, value tftypes.Value) map[string]tftypes.Value {
	t.Helper()
	var attributes map[string]tftypes.Value
	if err := value.As(&attributes); err != nil {
		t.Fatal(err)
	}
	return attributes
}
