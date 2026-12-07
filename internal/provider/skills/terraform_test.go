package skills

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

func TestMain(m *testing.M) {
	if os.Getenv("SCION_F03_FIXTURE_PROVIDER") == "1" {
		err := providerserver.Serve(context.Background(), func() provider.Provider { return testProvider{} },
			providerserver.ServeOpts{Address: "registry.terraform.io/local/scion"})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

type testProvider struct{}

func (testProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
}

func (testProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}

func (testProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	certPath := os.Getenv("SCION_F03_FIXTURE_CERT")
	cert, err := os.ReadFile(certPath)
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(cert) {
		resp.Diagnostics.AddError("Fixture configuration failed", "Invalid fixture certificate.")
		return
	}
	client, err := hub.NewWithRootCAs(os.Getenv("SCION_F03_FIXTURE_ENDPOINT"), testToken, roots)
	if err != nil {
		resp.Diagnostics.AddError("Fixture configuration failed", err.Error())
		return
	}
	resp.ResourceData = client
	resp.DataSourceData = client
	resp.ActionData = client
}

func (testProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{NewSkillResource, NewSkillRegistryResource}
}

func (testProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		NewSkillDataSource, NewSkillRegistryDataSource, NewSkillVersion, NewSkillVersions,
		NewSkillManifest, NewSkillResolution, NewSkillDirectory,
	}
}

func (testProvider) Actions(context.Context) []func() action.Action {
	return []func() action.Action{NewSkillVersionPublish}
}

type terraformFixture struct {
	t   *testing.T
	bin string
	dir string
	env []string
}

func newTerraformFixture(t *testing.T, server *httptest.Server) terraformFixture {
	t.Helper()
	bin, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("Terraform CLI is not installed")
	}
	dir := t.TempDir()
	plugins := filepath.Join(dir, "bin")
	if err := os.Mkdir(plugins, 0700); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(executable, filepath.Join(plugins, "terraform-provider-scion")); err != nil {
		t.Fatal(err)
	}
	f := terraformFixture{t: t, bin: bin, dir: dir}
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	f.write("fixture.pem", string(cert))
	f.write("terraform.rc", fmt.Sprintf(`provider_installation {
  dev_overrides { "local/scion" = %q }
}`, plugins))
	f.env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "CHECKPOINT_DISABLE=1",
		"TF_IN_AUTOMATION=1", "TF_CLI_CONFIG_FILE=" + filepath.Join(dir, "terraform.rc"),
		"SCION_F03_FIXTURE_PROVIDER=1", "SCION_F03_FIXTURE_ENDPOINT=" + server.URL,
		"SCION_F03_FIXTURE_CERT=" + filepath.Join(dir, "fixture.pem"),
		"SSL_CERT_FILE=" + filepath.Join(dir, "fixture.pem"),
	}
	return f
}

func (f terraformFixture) write(name, text string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(text), 0600); err != nil {
		f.t.Fatal(err)
	}
}

func (f terraformFixture) config(body string) {
	f.t.Helper()
	f.write("main.tf", `terraform {
  required_providers {
    scion = { source = "local/scion" }
  }
}
`+body)
}

func (f terraformFixture) run(wantError string, args ...string) string {
	f.t.Helper()
	cmd := exec.CommandContext(f.t.Context(), f.bin, args...)
	cmd.Dir, cmd.Env = f.dir, f.env
	output, err := cmd.CombinedOutput()
	normalized := strings.Join(strings.Fields(string(output)), " ")
	if (err != nil) != (wantError != "") || wantError != "" && !strings.Contains(normalized, wantError) {
		f.t.Fatalf("Terraform %v: %v; want error %q:\n%s", args, err, wantError, output)
	}
	if strings.Contains(string(output), testSignature) || strings.Contains(string(output), testToken) {
		f.t.Fatal("Terraform output exposes private transfer information")
	}
	return string(output)
}

func TestTerraformPublishRequiresExplicitInvocation(t *testing.T) {
	api := newPublicationFixture(t, "signed")
	f := newTerraformFixture(t, api.server)
	var cli struct {
		Version string `json:"terraform_version"`
	}
	if err := json.Unmarshal([]byte(f.run("", "version", "-json")), &cli); err != nil {
		t.Fatal(err)
	}
	majorText, rest, _ := strings.Cut(cli.Version, ".")
	minorText, _, _ := strings.Cut(rest, ".")
	major, majorErr := strconv.Atoi(majorText)
	minor, minorErr := strconv.Atoi(minorText)
	if majorErr != nil || minorErr != nil {
		t.Fatalf("unsupported Terraform version format: %q", cli.Version)
	}
	if major < 1 || major == 1 && minor < 14 {
		t.Skipf("Terraform %s does not support actions", cli.Version)
	}
	f.config(fmt.Sprintf(`
variable "confirm" {
  type    = bool
  default = true
}
action "scion_skill_version_publish" "fixture" {
  config {
    skill_id = %q
    version  = "1.2.3"
    confirm  = var.confirm
    files = [{
      path   = "SKILL.md"
      source = %q
      sha256 = %q
    }]
  }
}
`, testSkill, makeSource(t), testFileHash))
	f.run("", "apply", "-auto-approve", "-no-color")
	f.run("", "plan", "-invoke=action.scion_skill_version_publish.fixture", "-out=publish.plan", "-no-color")
	f.run("requires confirmation", "apply", "-invoke=action.scion_skill_version_publish.fixture", "-var=confirm=false", "-auto-approve", "-no-color")
	api.check(t)
	f.run("", "apply", "-no-color", "publish.plan")
	api.check(t, "actor", "skill", "list", "create", "version", "put", "version", "finalize", "version")
	f.run("revision already exists", "apply", "-invoke=action.scion_skill_version_publish.fixture", "-auto-approve", "-no-color")
	api.check(t, "actor", "skill", "list", "create", "version", "put", "version", "finalize", "version", "actor", "skill", "list")
}

func TestTerraformSkillMetadataImportLookupsAndDestroy(t *testing.T) {
	fixture := &metadataFixture{owner: testOwner}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		fixture.handle(t, w, r)
	}))
	defer server.Close()
	f := newTerraformFixture(t, server)
	const resources = `
resource "scion_skill" "fixture" {
  name  = "fixture"
  scope = "global"
}
resource "scion_skill_registry" "fixture" {
  name     = "fixture"
  endpoint = "https://registry.example.invalid"
}
`
	f.config(resources)
	f.run("", "apply", "-auto-approve", "-no-color")
	f.run("", "state", "rm", "scion_skill.fixture", "scion_skill_registry.fixture")
	fixture.mu.Lock()
	fixture.owner = testOther
	fixture.mu.Unlock()
	f.run("owned by the authenticated user", "import", "-no-color", "scion_skill.fixture", testSkill)
	f.run("created by the authenticated user", "import", "-no-color", "scion_skill_registry.fixture", testOther)
	fixture.mu.Lock()
	fixture.owner = testOwner
	fixture.mu.Unlock()
	f.run("", "import", "-no-color", "scion_skill.fixture", testSkill)
	f.run("", "import", "-no-color", "scion_skill_registry.fixture", testOther)
	f.config(strings.NewReplacer(
		`name  = "fixture"`, `name  = "fixture"
  description = "updated"
  tags = ["fixture"]`,
		`endpoint = "https://registry.example.invalid"`, `endpoint = "https://registry.example.invalid"
  description = "updated"
  status = "disabled"`,
	).Replace(resources) + fmt.Sprintf(`
data "scion_skill" "fixture" {
  id = scion_skill.fixture.id
}
data "scion_skill_registry" "fixture" {
  id = scion_skill_registry.fixture.id
}
data "scion_skill_version" "fixture" {
  skill_id   = scion_skill.fixture.id
  version_id = %[1]q
}
data "scion_skill_manifest" "fixture" {
  skill_id   = scion_skill.fixture.id
  version_id = %[1]q
}
data "scion_skill_versions" "fixture" {
  skill_id = scion_skill.fixture.id
}
data "scion_skill_resolution" "by_id" {
  skill_id = scion_skill.fixture.id
  version_constraint = "^1.0"
}
data "scion_skill_resolution" "by_uri" {
  uri = "skill://fixture@1.2.3"
}
data "scion_skill_directory" "fixture" {
  source_url = "https://github.com/fixture/repository/tree/main"
}
output "manifest_path" {
  value = data.scion_skill_manifest.fixture.files[0].path
}
output "resolved_version" {
  value = data.scion_skill_resolution.by_uri.version
}
`, testDraft))
	output := f.run("", "apply", "-auto-approve", "-no-color")
	if !strings.Contains(output, `manifest_path = "SKILL.md"`) || !strings.Contains(output, `resolved_version = "1.2.3"`) {
		t.Fatalf("unexpected lookup outputs:\n%s", output)
	}
	f.run("", "show", "-json")
	f.config(resources)
	fixture.mu.Lock()
	if fixture.skill.Description != "updated" || len(fixture.skill.Tags) != 1 || fixture.registry.Description != "updated" || fixture.registry.Status != "disabled" {
		t.Error("the fixture did not receive the configured metadata updates")
	}
	fixture.pinned = true
	fixture.mu.Unlock()
	f.run("cannot delete a registry with pins", "apply", "-destroy", "-target=scion_skill_registry.fixture", "-auto-approve", "-no-color")
	fixture.mu.Lock()
	fixture.pinned = false
	fixture.owner = testOther
	fixture.mu.Unlock()
	f.run("the credential does not own this skill", "plan", "-target=scion_skill.fixture", "-no-color")
	f.run("the credential does not own this registry", "plan", "-target=scion_skill_registry.fixture", "-no-color")
	fixture.mu.Lock()
	fixture.owner = testOwner
	fixture.mu.Unlock()
	f.run("", "destroy", "-auto-approve", "-no-color")
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.skill.Status != "archived" || fixture.registry.ID != "" {
		t.Fatalf("destroy left skill status %q and registry ID %q", fixture.skill.Status, fixture.registry.ID)
	}
}

type metadataFixture struct {
	mu       sync.Mutex
	owner    string
	skill    skill
	registry registry
	pinned   bool
}

func (f *metadataFixture) handle(t *testing.T, w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		t.Error("metadata request did not use fixture authentication")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	decode := func(value any) {
		if err := json.NewDecoder(r.Body).Decode(value); err != nil {
			t.Error(err)
		}
	}
	const skillsPath = "/api/v1/skills"
	const registryPath = "/api/v1/skill-registries"
	const skillPath = skillsPath + "/" + testSkill
	const registryItemPath = registryPath + "/" + testOther
	published := version{
		ID: testDraft, SkillID: testSkill, Number: "1.2.3", Status: "published", PublisherID: testOwner,
		Hash: testHashV1, Files: []manifestFile{{Path: "SKILL.md", Hash: testFileHash, Size: 6}},
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v1/auth/me":
		writeJSON(t, w, 200, map[string]string{"id": f.owner, "principalKind": "user"})
	case "POST " + skillsPath:
		decode(&f.skill)
		f.skill.ID, f.skill.Owner, f.skill.Slug, f.skill.Status = testSkill, f.owner, f.skill.Name, "active"
		writeJSON(t, w, 201, map[string]skill{"skill": f.skill})
	case "GET " + skillPath:
		writeJSON(t, w, 200, f.skill)
	case "PATCH " + skillPath:
		decode(&f.skill)
		writeJSON(t, w, 200, f.skill)
	case "DELETE " + skillPath:
		f.skill.Status = "archived"
		w.WriteHeader(204)
	case "POST " + registryPath:
		decode(&f.registry)
		f.registry.ID, f.registry.Owner, f.registry.Status = testOther, f.owner, "active"
		writeJSON(t, w, 201, f.registry)
	case "GET " + registryPath:
		items := []registry{}
		if f.registry.ID != "" {
			items = append(items, f.registry)
		}
		writeJSON(t, w, 200, struct {
			Items []registry `json:"items"`
			Total int        `json:"totalCount,omitempty"`
		}{items, len(items)})
	case "GET " + registryItemPath:
		if f.registry.ID == "" {
			writeJSON(t, w, 404, map[string]string{"error": "not_found"})
			return
		}
		writeJSON(t, w, 200, struct {
			registry
			UnexpectedAuth string `json:"authToken"`
		}{f.registry, testToken})
	case "PATCH " + registryItemPath:
		decode(&f.registry)
		writeJSON(t, w, 200, f.registry)
	case "GET " + registryItemPath + "/pins":
		if f.pinned {
			writeJSON(t, w, 200, map[string]any{"pins": []any{map[string]string{"uri": "fixture", "hash": testHashV1}}})
			return
		}
		writeJSON(t, w, 200, map[string][]string{"pins": {}})
	case "DELETE " + registryItemPath:
		f.registry = registry{}
		writeJSON(t, w, 200, map[string]string{"status": "deleted"})
	case "GET " + skillPath + "/versions/" + testDraft:
		writeJSON(t, w, 200, published)
	case "GET " + skillPath + "/versions":
		writeJSON(t, w, 200, map[string]any{"items": []version{published}, "totalCount": 1})
	case "GET " + skillPath + "/resolve":
		if r.URL.Query().Get("version") != "^1.0" {
			t.Error("missing resolution constraint")
		}
		writeJSON(t, w, 200, published)
	case "POST " + skillsPath + "/resolve":
		var request struct {
			Skills []skillRef `json:"skills"`
		}
		decode(&request)
		if len(request.Skills) != 1 || request.Skills[0].URI != "skill://fixture@1.2.3" {
			t.Error("invalid skill resolution body")
		}
		file := map[string]any{"path": "SKILL.md", "size": 6, "hash": testFileHash, "url": "https://storage.example.invalid/?sig=" + testSignature}
		writeJSON(t, w, 200, map[string]any{"resolved": []any{map[string]any{
			"uri": "skill://fixture@1.2.3", "name": "fixture",
			"resolvedVersion": "1.2.3", "contentHash": testHashV1, "downloadToken": testToken, "files": []any{file},
		}}})
	case "POST " + skillsPath + "/discover-directory":
		writeJSON(t, w, 200, map[string]any{"skills": []directoryEntry{{URI: "https://github.com/fixture/repository/tree/main/directory/example", Name: "example"}}, "count": 1})
	default:
		t.Errorf("unexpected metadata operation %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}
