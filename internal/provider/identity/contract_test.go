package identity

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
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

const (
	callerID = "fdfd1978-2909-4576-aead-ad0f59802db8"
	otherID  = "f9aaa573-730d-4978-9597-ccd1ce05976a"
	tokenID  = "c4956da6-e15c-43fd-90a0-70555bfbf651"
)

type fixtureProvider struct{}

func TestMain(m *testing.M) {
	if os.Getenv("SCION_I01_TEST_PROVIDER") == "1" {
		err := providerserver.Serve(context.Background(), func() provider.Provider { return fixtureProvider{} },
			providerserver.ServeOpts{Address: "registry.terraform.io/local/scion"})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

func (fixtureProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
}

func (fixtureProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}

func (fixtureProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(os.Getenv("SCION_I01_CERT"))) {
		resp.Diagnostics.AddError("Fixture configuration failed", "Invalid fixture certificate.")
		return
	}
	token := os.Getenv("SCION_I01_FIXTURE_TOKEN")
	if token == "" {
		token = "fixture-bearer"
	}
	client, err := hub.NewWithRootCAs(os.Getenv("SCION_I01_ENDPOINT"), token, roots)
	if err != nil {
		resp.Diagnostics.AddError("Fixture configuration failed", err.Error())
		return
	}
	resp.DataSourceData, resp.ResourceData, resp.ActionData = client, client, client
}

func (fixtureProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		NewAccessTokensDataSource, NewAuthIdentityDataSource, NewUserSettingsDataSource, NewAuthScopesDataSource,
		NewUsersDataSource, NewUserDataSource, NewGroupsDataSource, NewGroupDataSource, NewGroupMembersDataSource, NewPrincipalDataSource,
	}
}

func (fixtureProvider) Actions(context.Context) []func() action.Action {
	return []func() action.Action{NewAccessTokenRevokeAction, NewUserSettingsSetAction}
}

func TestTerraformAuthScopesSeparateCatalogFromEligibility(t *testing.T) {
	for _, credential := range []string{"dev", "uat"} {
		t.Run(credential, func(t *testing.T) {
			write, run := terraformFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected mutation: %s %s", r.Method, r.URL.Path)
				}
				switch r.URL.Path {
				case "/api/v1/auth/me":
					principal := "user"
					if credential == "dev" {
						principal = "dev"
					}
					fmt.Fprintf(w, `{"id":%q,"principalKind":%q,"credentialKind":%q,"credentialScope":"hub"}`, callerID, principal, credential)
				case "/api/v1/auth/scopes":
					var eligibility string
					if r.URL.RawQuery != "" {
						if credential != "dev" || r.URL.Query().Get("boundary") != "project" || r.URL.Query().Get("projectId") != otherID {
							t.Errorf("unexpected eligibility request: %s", r.URL.RawQuery)
						}
						eligibility = fmt.Sprintf(`,"eligibility":{"eligible":true,"boundary":{"kind":"project","projectId":%q}}`, otherID)
					}
					fmt.Fprintf(w, `{"scopes":[{"id":"agent:read","permissionId":"agent.read","allowedBoundaries":["hub","project"]%s}],"aliases":[{"id":"agent:observe","expands_to":["agent:read"]%s}]}`, eligibility, eligibility)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			write(`
data "scion_auth_identity" "mine" {}
data "scion_auth_scopes" "catalog" {}
output "kind" {
  value = data.scion_auth_identity.mine.credential_kind
}
output "selectors" {
  value = data.scion_auth_scopes.catalog.aliases[0].expands_to
}
`)
			out, err := run("plan", "-no-color")
			if err != nil || !strings.Contains(out, `"`+credential+`"`) || !strings.Contains(out, `"agent:read"`) {
				t.Fatalf("expected credential kind and scope catalog: %v\n%s", err, out)
			}
			write(fmt.Sprintf(`
data "scion_auth_scopes" "eligible" {
  project_id = %q
}
output "boundary" {
  value = data.scion_auth_scopes.eligible.scopes[0].eligibility.boundary.project_id
}
`, otherID))
			out, err = run("plan", "-no-color")
			if credential == "uat" {
				if err == nil || !strings.Contains(out, "session credential") {
					t.Fatalf("expected limited credentials to be catalog-only: %v\n%s", err, out)
				}
			} else if err != nil || !strings.Contains(out, otherID) {
				t.Fatalf("expected eligibility for the requested project: %v\n%s", err, out)
			}
		})
	}
}

func TestTerraformOwnSettings(t *testing.T) {
	var writes atomic.Int32
	write, run := terraformFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/auth/me":
			fmt.Fprintf(w, `{"id":%q,"principalKind":"user","credentialKind":"interactive","credentialScope":"hub","preferences":{"theme":"dark"}}`, callerID)
		case "PATCH /api/v1/users/" + callerID:
			writes.Add(1)
			var body map[string]map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil ||
				len(body) != 1 || len(body["preferences"]) != 1 || body["preferences"]["preselectRecommendedChoices"] != false {
				t.Errorf("unexpected settings PATCH: %v, %v", body, err)
			}
			fmt.Fprintf(w, `{"id":%q,"preferences":{"theme":"dark"}}`, callerID)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	supportsActions := terraformSupportsActions(t, run)
	for _, owner := range []string{otherID, callerID} {
		config := fmt.Sprintf(`
data "scion_auth_identity" "mine" {}
data "scion_user_settings" "mine" {
  user_id = %q
}
output "theme" {
  value = data.scion_user_settings.mine.preferences.theme
}
`, owner)
		if supportsActions {
			config += fmt.Sprintf(`
action "scion_user_settings_set" "mine" {
  config {
    user_id = %q
    preselect_recommended_choices = false
  }
}
`, owner)
		}
		write(config)
		out, err := run("plan", "-no-color")
		if owner == otherID {
			if err == nil || !strings.Contains(out, "does not match") || writes.Load() != 0 {
				t.Fatalf("expected identity mismatch: %v\n%s", err, out)
			}
		} else if err != nil || !strings.Contains(out, `"dark"`) || writes.Load() != 0 {
			t.Fatalf("expected a read without a write: %v\n%s", err, out)
		}
		if !supportsActions {
			continue
		}
		out, err = run("apply", "-no-color", "-auto-approve", "-invoke=action.scion_user_settings_set.mine")
		if owner == otherID {
			if err == nil || !strings.Contains(out, "Cannot set Scion user settings") ||
				!strings.Contains(out, "does not match") || writes.Load() != 0 {
				t.Fatalf("expected action identity mismatch: %v\n%s", err, out)
			}
		} else if err != nil || writes.Load() != 1 {
			t.Fatalf("expected one explicit settings write: %v\n%s", err, out)
		}
	}
}

func (fixtureProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{NewUserResource, NewGroupResource, NewGroupMemberResource}
}

func TestTerraformPrincipalLookupRequiresAuthorizedTypedID(t *testing.T) {
	for _, credential := range []string{"interactive", "uat"} {
		t.Run(credential, func(t *testing.T) {
			write, run := terraformFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected mutation: %s %s", r.Method, r.URL.Path)
				}
				if credential != "interactive" && r.URL.Path != "/api/v1/auth/me" {
					t.Errorf("limited credential reached %s", r.URL.Path)
				}
				switch r.URL.Path {
				case "/api/v1/auth/me":
					fmt.Fprintf(w, `{"id":%q,"principalKind":"user","credentialKind":%q,"credentialScope":"hub"}`, callerID, credential)
				case "/api/v1/users/" + otherID:
					fmt.Fprintf(w, `{"id":%q,"email":"other@example.org","status":"active","displayName":"Equal","_capabilities":{"actions":["read"]}}`, otherID)
				case "/api/v1/groups/" + tokenID:
					fmt.Fprintf(w, `{"id":%q,"slug":"group","groupType":"explicit","name":"Equal","_capabilities":{"actions":["read"]}}`, tokenID)
				case "/api/v1/principals/user/" + otherID:
					fmt.Fprintf(w, `{"principal":{"id":%q,"type":"user","displayName":"Equal"},"directGroups":[%q],"effectiveGroups":[%q]}`, otherID, tokenID, tokenID)
				case "/api/v1/principals/group/" + tokenID:
					fmt.Fprintf(w, `{"principal":{"id":%q,"type":"group","displayName":"Equal"},"directGroups":[],"effectiveGroups":[]}`, tokenID)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			write(fmt.Sprintf(`
data "scion_principal" "user" {
  principal_type = "user"
  principal_id   = %q
}
data "scion_principal" "group" {
  principal_type = "group"
  principal_id   = %q
}
output "identities" {
  value = [data.scion_principal.user.principal, data.scion_principal.group.principal]
}
output "related_groups" {
  value = data.scion_principal.user.effective_group_ids
}
`, otherID, tokenID))
			out, err := run("plan", "-no-color")
			if credential == "uat" {
				if err == nil || !strings.Contains(out, "session credential") {
					t.Fatalf("expected the lookup to reject a limited credential: %v\n%s", err, out)
				}
				return
			}
			if err != nil || !strings.Contains(out, otherID) || !strings.Contains(out, tokenID) || !strings.Contains(out, `"Equal"`) {
				t.Fatalf("expected distinct typed IDs for principals with equal names: %v\n%s", err, out)
			}
		})
	}
}

func TestTerraformMembershipImportAndAmbiguous404(t *testing.T) {
	var missing atomic.Bool
	write, run := terraformFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/auth/me":
			fmt.Fprintf(w, `{"id":%q,"principalKind":"user","credentialKind":"interactive","credentialScope":"hub"}`, callerID)
		case "GET /api/v1/groups/" + tokenID:
			fmt.Fprintf(w, `{"id":%q,"slug":"member-group","groupType":"explicit","name":"Group","_capabilities":{"actions":["read"]}}`, tokenID)
		case "GET /api/v1/users/" + otherID:
			fmt.Fprintf(w, `{"id":%q,"email":"other@example.org","status":"active","_capabilities":{"actions":["read"]}}`, otherID)
		case "GET /api/v1/groups/" + tokenID + "/members/user/" + otherID:
			if missing.Load() {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"error":{"code":"not_found","message":"Resource not found"}}`)
				return
			}
			fmt.Fprintf(w, `{"groupId":%q,"memberId":%q,"memberType":"user","role":"member","addedAt":"2026-01-02T03:04:05Z","addedBy":%q}`, tokenID, otherID, callerID)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	write(fmt.Sprintf(`
resource "scion_group_member" "one" {
  group_id    = %q
  member_type = "user"
  member_id   = %q
  role        = "member"
}
`, tokenID, otherID))
	out, err := run("import", "-no-color", "scion_group_member.one", tokenID+"/user/"+otherID)
	if err != nil {
		t.Fatalf("read-only membership import failed: %v\n%s", err, out)
	}
	out, err = run("plan", "-no-color", "-detailed-exitcode")
	if err != nil {
		t.Fatalf("import should produce an empty plan: %v\n%s", err, out)
	}
	missing.Store(true)
	out, err = run("plan", "-no-color", "-detailed-exitcode")
	if err == nil || !strings.Contains(out, "state is retained") {
		t.Fatalf("an ambiguous 404 must not be a planned re-create: %v\n%s", err, out)
	}
	out, err = run("state", "list")
	if err != nil || !strings.Contains(out, "scion_group_member.one") {
		t.Fatalf("expected membership to remain in state: %v\n%s", err, out)
	}
}

func TestTerraformResourcesRejectChangedEndpoint(t *testing.T) {
	var repointedCalls, rotatedCalls atomic.Int32
	write, run := terraformFixture(t, func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if strings.HasPrefix(path, "/repointed/") {
			repointedCalls.Add(1)
			path = strings.TrimPrefix(path, "/repointed")
		} else if r.Header.Get("Authorization") == "Bearer fixture-rotated" {
			rotatedCalls.Add(1)
		}
		switch r.Method + " " + path {
		case "GET /api/v1/auth/me":
			fmt.Fprintf(w, `{"id":%q,"principalKind":"user","credentialKind":"interactive","credentialScope":"hub"}`, callerID)
		case "GET /api/v1/users/" + otherID:
			fmt.Fprintf(w, `{"id":%q,"email":"other@example.org","status":"active","displayName":"Previous","_capabilities":{"actions":["read"]}}`, otherID)
		case "GET /api/v1/groups/" + tokenID:
			fmt.Fprintf(w, `{"id":%q,"name":"Previous","slug":"member-group","groupType":"explicit","_capabilities":{"actions":["read"]}}`, tokenID)
		case "GET /api/v1/groups/" + tokenID + "/members/user/" + otherID:
			fmt.Fprintf(w, `{"groupId":%q,"memberId":%q,"memberType":"user","role":"member","addedAt":"2026-01-02T03:04:05Z","addedBy":%q}`, tokenID, otherID, callerID)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	config := func(alias, name string) {
		write(fmt.Sprintf(`
provider "scion" {
  alias = %[1]q
}
resource "scion_user" "one" {
  provider     = scion.%[1]s
  email        = "other@example.org"
  display_name = %[2]q
}
resource "scion_group" "one" {
  provider = scion.%[1]s
  name     = %[2]q
  lifecycle {
    create_before_destroy = true
  }
}
resource "scion_group_member" "one" {
  provider    = scion.%[1]s
  group_id    = %[3]q
  member_type = "user"
  member_id   = %[4]q
}
`, alias, name, tokenID, otherID))
	}
	mustRun := func(args ...string) {
		t.Helper()
		if out, err := run(args...); err != nil {
			t.Fatalf("terraform %s failed: %v\n%s", args[0], err, out)
		}
	}
	config("original", "Previous")
	mustRun("import", "-no-color", "scion_user.one", otherID)
	mustRun("import", "-no-color", "scion_group.one", tokenID)
	mustRun("import", "-no-color", "scion_group_member.one", tokenID+"/user/"+otherID)

	t.Setenv("SCION_I01_FIXTURE_TOKEN", "fixture-rotated")
	t.Setenv("SCION_I01_FIXTURE_BASE", "/api/v1/")
	config("renamed", "Previous")
	mustRun("plan", "-no-color", "-detailed-exitcode")
	if rotatedCalls.Load() == 0 {
		t.Fatal("expected the refreshed state to accept the rotated token")
	}

	config("renamed", "Updated")
	mustRun("plan", "-no-color", "-out=update.tfplan")
	t.Setenv("SCION_I01_FIXTURE_BASE", "/repointed")
	mustReject := func(args ...string) {
		t.Helper()
		out, err := run(args...)
		if err == nil || !strings.Contains(out, "different Hub API base") || repointedCalls.Load() != 0 {
			t.Fatalf("terraform %v did not reject the changed base before HTTP: %v (%d requests)\n%s",
				args, err, repointedCalls.Load(), out)
		}
	}
	mustReject("plan", "-no-color")
	mustReject("plan", "-no-color", "-refresh=false", "-replace=scion_group.one")
	mustReject("apply", "-no-color", "update.tfplan")

	t.Setenv("SCION_I01_FIXTURE_BASE", "")
	mustRun("plan", "-no-color", "-destroy", "-out=destroy.tfplan")
	t.Setenv("SCION_I01_FIXTURE_BASE", "/repointed")
	mustReject("apply", "-no-color", "destroy.tfplan")

	t.Setenv("SCION_I01_FIXTURE_BASE", "")
	mustRun("plan", "-no-color", "-refresh=false", "-replace=scion_group.one", "-out=replace.tfplan")
	t.Setenv("SCION_I01_FIXTURE_BASE", "/repointed")
	mustReject("apply", "-no-color", "replace.tfplan")

	state, err := run("state", "list")
	if err != nil || !strings.Contains(state, "scion_group.one") ||
		!strings.Contains(state, "scion_group_member.one") || !strings.Contains(state, "scion_user.one") {
		t.Fatalf("expected all resources to remain in state: %v\n%s", err, state)
	}
}

func TestTerraformGroupsKeepNamesSeparateAndRefuseSlugFallback(t *testing.T) {
	write, run := terraformFixture(t, func(w http.ResponseWriter, r *http.Request) {
		group := func(id, slug string) string {
			return fmt.Sprintf(`{"id":%q,"slug":%q,"groupType":"explicit","name":"Identical","_capabilities":{"actions":["read"]}}`, id, slug)
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/groups":
			if r.URL.Query().Get("search") != "Identical" {
				t.Error("search filter was lost")
			}
			switch r.URL.Query().Get("cursor") {
			case "":
				fmt.Fprintf(w, `{"groups":[%s],"nextCursor":"opaque+/="}`, group(callerID, "first"))
			case "opaque+/=":
				fmt.Fprintf(w, `{"groups":[%s]}`, group(otherID, "second"))
			default:
				t.Error("cursor altered")
			}
		case "GET /api/v1/groups/" + callerID:
			fmt.Fprintln(w, group(otherID, callerID))
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	write(`
data "scion_groups" "all" {
  search = "Identical"
}
output "group_ids" {
  value = [for group in data.scion_groups.all.items : group.id]
}
`)
	out, err := run("plan", "-no-color")
	if err != nil || !strings.Contains(out, callerID) || !strings.Contains(out, otherID) {
		t.Fatalf("expected both group IDs: %v\n%s", err, out)
	}
	write(fmt.Sprintf(`data "scion_group" "one" {
  id = %q
}
`, callerID))
	out, err = run("plan", "-no-color")
	if err == nil || !strings.Contains(out, "requested group ID") {
		t.Fatalf("expected refusal to resolve a different ID as a slug: %v\n%s", err, out)
	}
}

func TestTerraformUserDoesNotAdoptProvisioningReplay(t *testing.T) {
	write, run := terraformFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/auth/me":
			fmt.Fprintf(w, `{"id":%q,"principalKind":"user","credentialKind":"interactive","credentialScope":"hub"}`, callerID)
		case "POST /api/v1/users":
			fmt.Fprintf(w, `{"user":{"id":%q,"email":"other@example.org","status":"invited"},"created":false}`, otherID)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	write(`
resource "scion_user" "other" {
  email = "other@example.org"
}
`)
	out, err := run("apply", "-no-color", "-auto-approve")
	if err == nil || !strings.Contains(out, "expected HTTP 201") {
		t.Fatalf("expected a refusal to adopt the existing user: %v\n%s", err, out)
	}
}

func TestTerraformGroupsRejectServerManagedHubMembers(t *testing.T) {
	write, run := terraformFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/auth/me":
			fmt.Fprintf(w, `{"id":%q,"principalKind":"user","credentialKind":"interactive","credentialScope":"hub"}`, callerID)
		case "GET /api/v1/groups/" + tokenID:
			fmt.Fprintf(w, `{"id":%q,"slug":"hub-members","groupType":"explicit","name":"Hub Members","_capabilities":{"actions":["read"]}}`, tokenID)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	write(`resource "scion_group" "members" {
  name = "Hüb Members"
}
`)
	out, err := run("apply", "-no-color", "-auto-approve")
	if err == nil || !strings.Contains(out, "server-managed slug") {
		t.Fatalf("expected refusal before creating a seeded group: %v\n%s", err, out)
	}
	out, err = run("import", "-no-color", "scion_group.members", tokenID)
	if err == nil || !strings.Contains(out, "non-system Hub groups") {
		t.Fatalf("expected refusal to take ownership of the seeded group: %v\n%s", err, out)
	}
}

func TestTerraformUserUpdateRequiresConfirmedIdentity(t *testing.T) {
	var writes atomic.Int32
	write, run := terraformFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/auth/me":
			fmt.Fprintf(w, `{"id":%q,"principalKind":"user","credentialKind":"interactive","credentialScope":"hub"}`, callerID)
		case "GET /api/v1/users/" + otherID:
			fmt.Fprintf(w, `{"id":%q,"email":"other@example.org","status":"active","displayName":"Previous","_capabilities":{"actions":["read"]}}`, otherID)
		case "PATCH /api/v1/users/" + otherID:
			writes.Add(1)
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 || body["displayName"] != "Updated" {
				t.Errorf("unexpected user PATCH: %v, %v", body, err)
			}
			fmt.Fprintln(w, `{"displayName":"Updated"}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	write(`resource "scion_user" "other" {
  email        = "other@example.org"
  display_name = "Updated"
}
`)
	if out, err := run("import", "-no-color", "scion_user.other", otherID); err != nil {
		t.Fatalf("expected read-only user import: %v\n%s", err, out)
	}
	if out, err := run("apply", "-no-color", "-auto-approve"); err == nil ||
		!strings.Contains(out, "did not confirm the requested update") || writes.Load() != 1 {
		t.Fatalf("expected refusal to treat a partial update response as confirmed: %v\n%s", err, out)
	}
}

func terraformFixture(t *testing.T, handler http.HandlerFunc) (writeConfig func(string), run func(...string) (string, error)) {
	t.Helper()
	tf, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("terraform is not installed")
	}
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.Mkdir(binDir, 0700); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(executable, filepath.Join(binDir, "terraform-provider-scion")); err != nil {
		t.Fatal(err)
	}
	write := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("terraform.rc", fmt.Sprintf(`provider_installation {
  dev_overrides { "local/scion" = %q }
}`, binDir))
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if authorization := r.Header.Get("Authorization"); authorization != "Bearer fixture-bearer" && authorization != "Bearer fixture-rotated" {
			t.Error("missing fixture Bearer credential")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	return func(config string) {
			write("main.tf", `terraform {
  required_providers {
    scion = { source = "local/scion" }
  }
}
`+config)
		}, func(args ...string) (string, error) {
			t.Helper()
			cmd := exec.CommandContext(t.Context(), tf, args...)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(),
				"TF_CLI_CONFIG_FILE="+filepath.Join(dir, "terraform.rc"),
				"TF_DATA_DIR="+filepath.Join(dir, ".terraform"),
				"TF_IN_AUTOMATION=1", "SCION_I01_TEST_PROVIDER=1",
				"SCION_I01_ENDPOINT="+server.URL+os.Getenv("SCION_I01_FIXTURE_BASE"), "SCION_I01_CERT="+string(cert),
			)
			out, err := cmd.CombinedOutput()
			return string(out), err
		}
}

func terraformSupportsActions(t *testing.T, run func(...string) (string, error)) bool {
	t.Helper()
	out, err := run("version", "-json")
	if err != nil {
		t.Fatalf("terraform version failed: %v\n%s", err, out)
	}
	var version struct {
		Terraform string `json:"terraform_version"`
	}
	if err := json.Unmarshal([]byte(out), &version); err != nil {
		t.Fatalf("cannot read Terraform version: %v", err)
	}
	majorText, rest, _ := strings.Cut(version.Terraform, ".")
	minorText, _, _ := strings.Cut(rest, ".")
	major, majorErr := strconv.Atoi(majorText)
	minor, minorErr := strconv.Atoi(minorText)
	if majorErr != nil || minorErr != nil {
		t.Fatalf("unrecognized Terraform version %q", version.Terraform)
	}
	return major > 1 || (major == 1 && minor >= 14)
}

func TestTerraformAccessTokenMetadataAndExplicitRevoke(t *testing.T) {
	for _, credential := range []string{"interactive", "uat"} {
		t.Run(credential, func(t *testing.T) {
			var revokeRequests atomic.Int32
			write, run := terraformFixture(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/auth/me":
					fmt.Fprintf(w, `{"id":%q,"principalKind":"user","credentialKind":%q,"credentialScope":"hub"}`, callerID, credential)
				case "GET /api/v1/auth/tokens":
					if credential != "interactive" {
						t.Error("a limited credential reached token metadata")
					}
					fmt.Fprintf(w, `{"items":[{"id":%q,"name":"fixture","boundary":{"kind":"hub"},"scopes":["user:read"],"revoked":false,"created":"2026-01-02T03:04:05Z","token":"secret-canary","keyHash":"hash-canary"}]}`, tokenID)
				case "POST /api/v1/auth/tokens/" + tokenID + "/revoke":
					revokeRequests.Add(1)
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			supportsActions := terraformSupportsActions(t, run)
			config := fmt.Sprintf(`
data "scion_access_tokens" "mine" {
  user_id = %q
}
output "tokens" {
  value = data.scion_access_tokens.mine.items
}
`, callerID)
			if supportsActions {
				config += fmt.Sprintf(`
action "scion_access_token_revoke" "one" {
  config {
    user_id = %q
    token_id = %q
  }
}
`, callerID, tokenID)
			}
			write(config)
			out, err := run("plan", "-no-color")
			if credential == "uat" {
				if err == nil || !strings.Contains(out, "session credential") || revokeRequests.Load() != 0 {
					t.Fatalf("expected a refusal for the limited credential: %v\n%s", err, out)
				}
			} else if err != nil || !strings.Contains(out, tokenID) || strings.Contains(out, "canary") || revokeRequests.Load() != 0 {
				t.Fatalf("expected metadata only and no mutations: %v\n%s", err, out)
			}
			if !supportsActions {
				return
			}
			out, err = run("apply", "-no-color", "-auto-approve", "-invoke=action.scion_access_token_revoke.one")
			if credential == "uat" {
				if err == nil || !strings.Contains(out, "Cannot revoke Scion access token") ||
					!strings.Contains(out, "session credential") || revokeRequests.Load() != 0 {
					t.Fatalf("expected revocation refusal for the limited credential: %v\n%s", err, out)
				}
			} else if err != nil || revokeRequests.Load() != 1 {
				t.Fatalf("expected one explicit revocation: %v\n%s", err, out)
			}
		})
	}
}
