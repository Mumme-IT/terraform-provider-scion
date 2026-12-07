package membership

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
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	projectA = "10000000-0000-4000-8000-000000000001"
	projectB = "10000000-0000-4000-8000-000000000002"
	ownerA   = "20000000-0000-4000-8000-000000000001"
	personID = "20000000-0000-4000-8000-000000000002"
	targetID = "20000000-0000-4000-8000-000000000003"
	guestID  = "30000000-0000-4000-8000-000000000001"
	ruleUser = "30000000-0000-4000-8000-000000000002"
	issuer   = "https://issuer.example"
	guest    = "guest@example.net"

	memberAddress  = "scion_project_member.member"
	visitorAddress = "scion_project_visitor.guest"
)

func TestMain(m *testing.M) {
	if os.Getenv("SCION_P02_TEST_PROVIDER") == "1" {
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

type fixtureProvider struct{}

func (fixtureProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "scion"
}

func (fixtureProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{Attributes: map[string]schema.Attribute{"visitor": schema.BoolAttribute{Optional: true}}}
}

func (fixtureProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var config struct {
		Visitor types.Bool `tfsdk:"visitor"`
	}
	// Explicit true selects the visitor identity, otherwise use the owner.
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(os.Getenv("SCION_P02_CERT"))) {
		resp.Diagnostics.AddError("Fixture configuration failed", "Invalid fixture certificate.")
		return
	}
	token := "fixture-owner-token"
	if config.Visitor.ValueBool() {
		token = "fixture-visitor-token"
	}
	client, err := hub.NewWithRootCAs(os.Getenv("SCION_P02_ENDPOINT"), token, roots)
	if err != nil {
		resp.Diagnostics.AddError("Fixture configuration failed", err.Error())
		return
	}
	resp.ResourceData, resp.DataSourceData, resp.ActionData = client, client, client
}

func (fixtureProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{NewProjectMemberResource, NewProjectVisitorResource}
}

func (fixtureProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{NewProjectMembersDataSource, NewProjectVisitorsDataSource, NewVisitorGrantsDataSource}
}

func (fixtureProvider) Actions(context.Context) []func() action.Action {
	return []func() action.Action{NewProjectTransferOwnershipAction}
}

type terraformFixture struct {
	t   *testing.T
	bin string
	dir string
	env []string
}

func startTerraform(t *testing.T, handler http.HandlerFunc) terraformFixture {
	t.Helper()
	bin, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("terraform is not installed")
	}
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	dir := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(executable, filepath.Join(dir, "terraform-provider-scion")); err != nil {
		t.Fatal(err)
	}
	rc := filepath.Join(dir, "terraform.rc")
	writeFile(t, rc, fmt.Sprintf("provider_installation {\n dev_overrides { \"local/scion\" = %q }\n}\n", dir))
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	return terraformFixture{t, bin, dir, append(os.Environ(),
		"TF_CLI_CONFIG_FILE="+rc, "TF_DATA_DIR="+filepath.Join(dir, ".terraform"), "TF_IN_AUTOMATION=1", "CHECKPOINT_DISABLE=1",
		"SCION_P02_TEST_PROVIDER=1", "SCION_P02_ENDPOINT="+server.URL, "SCION_P02_CERT="+string(cert))}
}

func writeFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func (f terraformFixture) config(body string) {
	f.t.Helper()
	writeFile(f.t, filepath.Join(f.dir, "main.tf"), `terraform {
  required_providers {
    scion = { source = "local/scion" }
  }
}
`+body)
}

func (f terraformFixture) run(want string, args ...string) string {
	f.t.Helper()
	if args[0] != "version" && args[0] != "state" {
		args = append([]string{args[0], "-no-color"}, args[1:]...)
	}
	cmd := exec.CommandContext(f.t.Context(), f.bin, args...)
	cmd.Dir, cmd.Env = f.dir, f.env
	out, err := cmd.CombinedOutput()
	contains := strings.Contains(strings.Join(strings.Fields(string(out)), " "), want)
	if want == "" && err != nil || want != "" && (err == nil || !contains) {
		f.t.Fatalf("terraform %v: want %q; got %v\n%s", args, want, err, out)
	}
	return string(out)
}

var fixtureRoles = map[string]string{
	ownerRole:  "40000000-0000-4000-8000-000000000001",
	memberRole: "40000000-0000-4000-8000-000000000002",
	adminRole:  "40000000-0000-4000-8000-000000000003",
	viewerRole: "40000000-0000-4000-8000-000000000004",
	"custom":   "40000000-0000-4000-8000-000000000005",
}

type fixtureHub struct {
	mu            sync.Mutex
	members       map[string][]member
	visitors      map[string][]visitor
	writes        []string
	status        map[string]int
	callerID      string
	serial        int
	failMember    string
	lostVisitor   bool
	lostDelete    bool
	newVisitorWin visitorWindow
}

func (f *fixtureHub) newID() string {
	f.serial++
	return fmt.Sprintf("90000000-0000-4000-8000-%012d", f.serial)
}

func (f *fixtureHub) newMember(project, principal, role string) member {
	row := member{
		roleBinding: roleBinding{
			ID: f.newID(), RoleDefinitionID: fixtureRoles[role], PrincipalType: "user", PrincipalID: principal,
			ScopeType: "project", ScopeID: project,
		},
		RoleName: role, RoleKind: "builtin", Source: "direct",
	}
	if role == "custom" {
		// A custom role may share a built-in role's name.
		row.RoleName, row.RoleKind = ownerRole, "custom"
	}
	return row
}

func makeFixtureHub() *fixtureHub {
	f := &fixtureHub{members: map[string][]member{}, visitors: map[string][]visitor{}, status: map[string]int{}, callerID: ownerA}
	accepted, refused := true, false
	f.members[projectA] = []member{f.newMember(projectA, ownerA, ownerRole), f.newMember(projectA, personID, "custom")}
	f.members[projectB] = []member{f.newMember(projectB, personID, memberRole)}
	f.visitors[projectA] = []visitor{{
		ID: ruleUser, BindingID: f.newID(), Principal: "person", Issuer: issuer, Email: "rule@example.net",
		Status: "active", IssuerAccepted: &accepted, Source: "rule", SourceRuleID: f.newID(),
	}}
	f.visitors[projectB] = []visitor{{
		ID: guestID, BindingID: f.newID(), Principal: "person", Issuer: issuer, Email: guest,
		Status: "pending", IssuerAccepted: &refused, Source: "email",
	}}
	return f
}

func sendJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func denied(w http.ResponseWriter, status int, code string) {
	w.Header().Set("X-Request-ID", "fixture-p02-request")
	sendJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": "fixture-private-detail"}})
}

func (f *fixtureHub) edit(edit func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	edit()
}

func (f *fixtureHub) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	auth := r.Header.Get("Authorization")
	switch r.URL.Path {
	case "/api/v1/auth/me":
		if r.Method == http.MethodGet && auth == "Bearer fixture-owner-token" {
			sendJSON(w, 200, map[string]string{"id": f.callerID, "principalKind": "user"})
			return
		}
		if r.Method == http.MethodGet && auth == "Bearer fixture-visitor-token" {
			sendJSON(w, 200, map[string]string{"id": guestID, "principalKind": "visitor"})
			return
		}
	case "/api/v1/users/me/visitor-grants":
		if r.Method == http.MethodGet && auth == "Bearer fixture-visitor-token" {
			fmt.Fprintf(w, `{"grants":[{"projectId":%q,"projectSlug":"b","projectName":"Project B","status":"expired","expiresAt":"2020-01-02T03:04:05Z"},{"projectId":%q,"projectSlug":"a","projectName":"Project A","status":"active"}]}`, projectB, projectA)
			return
		}
	}
	const prefix = "/api/v1/projects/"
	project, endpoint, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, prefix), "/")
	if !strings.HasPrefix(r.URL.Path, prefix) || !ok || project != projectA && project != projectB || auth != "Bearer fixture-owner-token" {
		t.Errorf("unexpected request %s %s", r.Method, r.URL)
		denied(w, 400, "unexpected")
		return
	}
	if r.Method != http.MethodGet {
		f.writes = append(f.writes, r.Method+" "+r.URL.Path)
	}
	if status := f.status[endpoint]; status != 0 && r.Method == http.MethodGet {
		denied(w, status, "not_found_or_denied")
		return
	}
	switch {
	case r.Method == http.MethodGet && endpoint == "members":
		if r.URL.Query().Get("limit") != "2147483647" || len(r.URL.Query()) != 1 {
			t.Errorf("list did not request one complete snapshot: %s", r.URL)
		}
		items := append([]member{}, f.members[project]...)
		sendJSON(w, 200, map[string]any{"items": items, "totalCount": len(items)})
	case r.Method == http.MethodGet && endpoint == "members/assignable-roles":
		catalogue := []map[string]string{{"id": fixtureRoles["custom"], "name": memberRole, "roleKind": "custom"}}
		for _, role := range []string{ownerRole, adminRole, memberRole, viewerRole} {
			catalogue = append(catalogue, map[string]string{"id": fixtureRoles[role], "name": role, "roleKind": "builtin"})
		}
		sendJSON(w, 200, map[string]any{"items": catalogue})
	case r.Method == http.MethodPut && endpoint == "members/principals/user/"+personID:
		f.createMember(t, w, r, project)
	case strings.HasPrefix(endpoint, "members/") && (r.Method == http.MethodPatch || r.Method == http.MethodDelete):
		f.mutateMember(t, w, r, project, strings.TrimPrefix(endpoint, "members/"))
	case r.Method == http.MethodGet && endpoint == "visitors":
		sendJSON(w, 200, map[string]any{"visitors": append([]visitor{}, f.visitors[project]...)})
	case endpoint == "visitors" && r.Method == http.MethodPost:
		f.createVisitor(t, w, r, project)
	case endpoint == "visitors/"+guestID && (r.Method == http.MethodPatch || r.Method == http.MethodDelete):
		f.mutateVisitor(t, w, r, project)
	case endpoint == "transfer-ownership" && r.Method == http.MethodPost:
		f.transfer(t, w, r, project)
	default:
		t.Errorf("unexpected request %s %s", r.Method, r.URL)
		denied(w, 400, "unexpected")
	}
}

func (f *fixtureHub) createMember(t *testing.T, w http.ResponseWriter, r *http.Request, project string) {
	var body struct{ RoleDefinitionIDs, ExpectedRoleDefinitionIDs []string }
	err := json.NewDecoder(r.Body).Decode(&body)
	var existing []member
	expected := []string{}
	for _, row := range f.members[project] {
		if row.PrincipalID == personID {
			existing = append(existing, row)
			expected = append(expected, row.RoleDefinitionID)
		}
	}
	if err != nil || body.ExpectedRoleDefinitionIDs == nil || !slices.Equal(expected, body.ExpectedRoleDefinitionIDs) ||
		!slices.Equal(append(expected, fixtureRoles[memberRole]), body.RoleDefinitionIDs) || builtinFor(existing, "user", personID) != nil {
		t.Errorf("unsafe member create: %+v, %v", body, err)
		denied(w, 409, "membership_changed")
		return
	}
	row := f.newMember(project, personID, memberRole)
	f.members[project] = append(f.members[project], row)
	status := http.StatusCreated
	if len(existing) != 0 {
		status = http.StatusOK
	}
	sendJSON(w, status, map[string]any{"principalType": "user", "principalId": personID, "bindings": append(existing, row), "changed": true})
}

func (f *fixtureHub) mutateMember(t *testing.T, w http.ResponseWriter, r *http.Request, project, id string) {
	index := slices.IndexFunc(f.members[project], func(row member) bool { return row.ID == id })
	if index < 0 {
		denied(w, 404, "not_found")
		return
	}
	row := f.members[project][index]
	if !row.managed() || project != projectA || row.PrincipalID != personID {
		t.Errorf("attempted to mutate protected or out-of-scope member %s", id)
		denied(w, 409, "last_owner")
		return
	}
	if f.failMember != "" {
		denied(w, 409, f.failMember)
		return
	}
	if r.Method == http.MethodDelete {
		f.members[project] = slices.Delete(f.members[project], index, index+1)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var body map[string]string
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 || body["roleDefinitionId"] != fixtureRoles[viewerRole] {
		t.Errorf("unexpected role patch: %v, %v", body, err)
		denied(w, 400, "unexpected")
		return
	}
	row.ID, row.RoleDefinitionID, row.RoleName = f.newID(), fixtureRoles[viewerRole], viewerRole
	f.members[project][index] = row
	sendJSON(w, 200, row)
}

func (f *fixtureHub) createVisitor(t *testing.T, w http.ResponseWriter, r *http.Request, project string) {
	var body struct {
		Issuer, Email, Subject string
		visitorWindow
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Issuer != issuer || body.Email != guest ||
		body.Subject != "" || visitorByID(f.visitors[project], guestID) != nil || project != projectA {
		t.Errorf("unexpected visitor create: %+v, %v", body, err)
		denied(w, 409, "conflict")
		return
	}
	accepted := true
	row := visitor{
		ID: guestID, BindingID: f.newID(), Principal: "person", Issuer: issuer, Email: guest,
		Status: "pending", IssuerAccepted: &accepted, Source: "email", NotBefore: body.NotBefore, ExpiresAt: body.ExpiresAt,
	}
	f.visitors[project] = append(f.visitors[project], row)
	if f.lostVisitor {
		denied(w, 502, "upstream")
		return
	}
	sendJSON(w, 201, row)
}

func (f *fixtureHub) mutateVisitor(t *testing.T, w http.ResponseWriter, r *http.Request, project string) {
	index := slices.IndexFunc(f.visitors[project], func(row visitor) bool { return row.ID == guestID })
	if index < 0 || project != projectA || !f.visitors[project][index].managed() {
		t.Errorf("attempted to mutate protected, absent, or out-of-scope visitor")
		denied(w, 404, "not_found")
		return
	}
	if r.Method == http.MethodDelete {
		f.visitors[project] = slices.Delete(f.visitors[project], index, index+1)
		if f.lostDelete {
			denied(w, 502, "upstream")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := json.NewDecoder(r.Body).Decode(&f.newVisitorWin); err != nil {
		t.Errorf("unexpected visitor window patch: %v", err)
		denied(w, 400, "unexpected")
		return
	}
	row := &f.visitors[project][index]
	row.NotBefore, row.ExpiresAt = f.newVisitorWin.NotBefore, f.newVisitorWin.ExpiresAt
	sendJSON(w, 200, row)
}

func (f *fixtureHub) transfer(t *testing.T, w http.ResponseWriter, r *http.Request, project string) {
	var body map[string]string
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 || body["newOwnerId"] != targetID || project != projectA {
		t.Errorf("unexpected ownership transfer: %v, %v", body, err)
		denied(w, 400, "unexpected")
		return
	}
	if f.failMember != "" {
		denied(w, 409, f.failMember)
		return
	}
	newOwner, oldOwner := f.newMember(project, targetID, ownerRole), f.newMember(project, ownerA, memberRole)
	f.members[project] = slices.DeleteFunc(f.members[project], func(row member) bool {
		return row.RoleKind == "builtin" && (row.PrincipalID == targetID || row.PrincipalID == ownerA)
	})
	f.members[project] = append(f.members[project], newOwner, oldOwner)
	sendJSON(w, 200, map[string]roleBinding{"newOwnerBinding": newOwner.roleBinding, "oldOwnerBinding": oldOwner.roleBinding})
}

func memberConfig(role, principal string) string {
	return fmt.Sprintf(`
resource "scion_project_member" "member" {
  project_id = %q
  principal_type = "user"
  principal_id = %q
  role = %q
}
`, projectA, principal, role)
}

func visitorConfig(email, window string) string {
	return fmt.Sprintf(`
resource "scion_project_visitor" "guest" {
  project_id = %q
  issuer = %q
  email = %q
  %s
}
`, projectA, issuer, email, window)
}

func checkContains(t *testing.T, got string, values ...string) {
	t.Helper()
	for _, value := range values {
		if !strings.Contains(got, value) {
			t.Errorf("output does not contain %q:\n%s", value, got)
		}
	}
}

func TestTerraformMembershipLifecycle(t *testing.T) {
	h := makeFixtureHub()
	protected, custom, otherMember := h.members[projectA][0], h.members[projectA][1], h.members[projectB][0]
	rule, otherVisitor := h.visitors[projectA][0], h.visitors[projectB][0]
	tf := startTerraform(t, func(w http.ResponseWriter, r *http.Request) { h.serve(t, w, r) })
	const expiry = `expires_at = "2099-01-02T03:04:05Z"`
	tf.config(memberConfig(memberRole, personID) + visitorConfig(guest, expiry))
	tf.run("", "apply", "-auto-approve")
	var original, final string
	h.edit(func() { original = builtinFor(h.members[projectA], "user", personID).ID })
	checkContains(t, tf.run("", "state", "show", memberAddress), projectA+"/"+original, memberRole)
	checkContains(t, tf.run("", "state", "show", visitorAddress), projectA+"/"+guestID, "pending", "2099-01-02T03:04:05Z")
	tf.run("", "plan", "-detailed-exitcode")

	for _, status := range []int{401, 403, 404} {
		h.edit(func() {
			h.status["members"], h.status["visitors"] = status, status
		})
		output := tf.run("fixture-p02-request", "apply", "-refresh-only", "-auto-approve")
		checkContains(t, output, fmt.Sprintf("HTTP %d", status), "not_found_or_denied")
		if strings.Contains(output, "fixture-private-detail") {
			t.Fatal("Hub error detail leaked")
		}
		checkContains(t, tf.run("", "state", "list"), memberAddress, visitorAddress)
	}
	h.edit(func() {
		clear(h.status)
		h.callerID = targetID
	})
	tf.run("Membership Hub or caller changed", "apply", "-refresh-only", "-auto-approve")
	checkContains(t, tf.run("", "state", "list"), memberAddress, visitorAddress)
	h.edit(func() { h.callerID = ownerA })

	tf.run("", "state", "rm", memberAddress, visitorAddress)
	tf.run("Project membership already exists", "apply", "-auto-approve", "-target="+memberAddress)
	tf.run("Project visitor grant already exists", "apply", "-auto-approve", "-target="+visitorAddress)
	tf.run("Invalid project member import ID", "import", memberAddress, original)
	tf.run("Project member not found", "import", memberAddress, projectB+"/"+original)
	tf.run("Project membership role is protected or unmanaged", "import", memberAddress, projectA+"/"+protected.ID)
	tf.run("Project membership role is protected or unmanaged", "import", memberAddress, projectA+"/"+custom.ID)
	tf.run("Project visitor grant is protected or unmanaged", "import", visitorAddress, projectA+"/"+rule.ID)
	tf.run("Project visitor not found", "import", visitorAddress, projectA+"/"+otherVisitor.BindingID)
	tf.run("", "import", memberAddress, projectA+"/"+original)
	tf.run("", "import", visitorAddress, projectA+"/"+guestID)
	tf.run("", "plan", "-detailed-exitcode")

	tf.config(memberConfig(viewerRole, personID) + visitorConfig(guest, ""))
	tf.run("", "plan", "-out=update.tfplan")
	plan := tf.run("", "show", "-json", "update.tfplan")
	if strings.Count(plan, `"actions":["update"]`) != 2 || strings.Contains(plan, `"delete","create"`) {
		t.Fatal("expected exactly two in-place updates")
	}
	tf.run("", "apply", "update.tfplan")
	h.edit(func() { final = builtinFor(h.members[projectA], "user", personID).ID })
	if original == final {
		t.Fatal("role update did not rotate the binding ID")
	}
	checkContains(t, tf.run("", "state", "show", memberAddress), projectA+"/"+final, viewerRole)
	tf.run("", "plan", "-detailed-exitcode")

	h.edit(func() { h.failMember = "last_owner" })
	tf.run("last_owner", "destroy", "-target="+memberAddress, "-auto-approve")
	checkContains(t, tf.run("", "state", "show", memberAddress), projectA+"/"+final)
	h.edit(func() {
		h.failMember = ""
		h.lostDelete = true
	})
	tf.run("", "destroy", "-auto-approve")
	if state := tf.run("", "state", "list"); strings.Contains(state, "scion_project_") {
		t.Fatalf("confirmed removals remained in state: %s", state)
	}
	h.edit(func() {
		base := "/api/v1/projects/" + projectA
		check := []string{
			"PUT " + base + "/members/principals/user/" + personID, "POST " + base + "/visitors",
			"PATCH " + base + "/members/" + original, "PATCH " + base + "/visitors/" + guestID,
		}
		// Terraform can schedule the two independent resources in either order.
		for i := 0; i < len(check); i += 2 {
			if len(h.writes) < i+2 || !slices.Contains(h.writes[i:i+2], check[i]) || !slices.Contains(h.writes[i:i+2], check[i+1]) {
				t.Fatalf("unexpected writes: %v", h.writes)
			}
		}
		if len(h.writes) != 7 || h.writes[4] != "DELETE "+base+"/members/"+final ||
			!slices.Contains(h.writes[5:], "DELETE "+base+"/members/"+final) ||
			!slices.Contains(h.writes[5:], "DELETE "+base+"/visitors/"+guestID) {
			t.Fatalf("unexpected delete sequence: %v", h.writes)
		}
		if !slices.Equal(h.members[projectA], []member{protected, custom}) || !slices.Equal(h.members[projectB], []member{otherMember}) ||
			!slices.Equal(h.visitors[projectA], []visitor{rule}) || !slices.Equal(h.visitors[projectB], []visitor{otherVisitor}) ||
			h.newVisitorWin.NotBefore != nil || h.newVisitorWin.ExpiresAt != nil {
			t.Fatal("owned-row isolation or window clearing failed")
		}
	})
}

func TestTerraformMembershipDriftAndProtections(t *testing.T) {
	h := makeFixtureHub()
	h.members[projectA] = h.members[projectA][:1]
	tf := startTerraform(t, func(w http.ResponseWriter, r *http.Request) { h.serve(t, w, r) })
	tf.config(memberConfig(memberRole, ownerA))
	tf.run("Project owner is protected", "apply", "-auto-approve")
	tf.config(memberConfig(ownerRole, ownerA))
	tf.run("Use project-admin, project-member, or project-viewer", "plan")
	tf.config(visitorConfig("rule@example.net", ""))
	tf.run("Project visitor grant is rule-managed", "apply", "-auto-approve")

	tf.config(memberConfig(memberRole, personID) + visitorConfig(guest, ""))
	h.edit(func() { h.lostVisitor = true })
	out := tf.run("Cannot confirm project visitor write", "apply", "-auto-approve", "-target="+visitorAddress)
	checkContains(t, out, "fixture-p02-request", projectA+"/"+guestID)
	if state := tf.run("", "state", "list"); strings.Contains(state, visitorAddress) {
		t.Fatal("ambiguous create was adopted into state")
	}
	tf.run("Project visitor grant already exists", "apply", "-auto-approve", "-target="+visitorAddress)
	tf.run("", "import", visitorAddress, projectA+"/"+guestID)
	tf.run("", "apply", "-auto-approve")
	var saved member
	h.edit(func() {
		saved = *builtinFor(h.members[projectA], "user", personID)
		h.members[projectA][1] = h.newMember(projectA, personID, ownerRole)
		h.visitors[projectA][1].BindingID = h.newID()
	})
	tf.run("the principal now holds a protected owner binding", "apply", "-refresh-only", "-auto-approve")
	tf.run("the grant was replaced", "apply", "-refresh-only", "-auto-approve", "-target="+visitorAddress)
	checkContains(t, tf.run("", "state", "list"), memberAddress, visitorAddress)

	h.edit(func() {
		h.members[projectA] = h.members[projectA][:1]
		h.visitors[projectA] = h.visitors[projectA][:1]
	})
	tf.run("", "apply", "-refresh-only", "-auto-approve")
	if state := tf.run("", "state", "list"); strings.Contains(state, "scion_project_") {
		t.Fatalf("confirmed scoped absence did not remove prior state: %s", state)
	}
	h.edit(func() {
		if len(h.writes) != 2 || !strings.HasPrefix(h.writes[0], "POST ") || !strings.HasPrefix(h.writes[1], "PUT ") ||
			memberByID(h.members[projectA], saved.ID) != nil || visitorByID(h.visitors[projectB], guestID) == nil {
			t.Fatalf("protected or missing bindings caused unexpected writes: %v", h.writes)
		}
	})
}

func TestTerraformMembershipDataAndTransfer(t *testing.T) {
	h := makeFixtureHub()
	var beforeOwner, beforeTarget string
	h.edit(func() {
		beforeOwner = h.members[projectA][0].ID
		target := h.newMember(projectA, targetID, viewerRole)
		beforeTarget = target.ID
		h.members[projectA] = append(h.members[projectA], target)
	})
	tf := startTerraform(t, func(w http.ResponseWriter, r *http.Request) { h.serve(t, w, r) })
	cfg := fmt.Sprintf(`
provider "scion" {
  alias = "visitor"
  visitor = true
}
data "scion_project_members" "a" {
  project_id = %q
}
data "scion_project_members" "b" {
  project_id = %q
}
data "scion_project_visitors" "a" {
  project_id = %q
}
data "scion_project_visitors" "b" {
  project_id = %q
}
data "scion_visitor_grants" "mine" {
  provider = scion.visitor
}
`, projectA, projectB, projectA, projectB)
	tf.config(cfg)
	tf.run("", "apply", "-auto-approve")
	checkContains(t, tf.run("", "state", "show", "data.scion_project_members.a"), ownerRole, "custom", beforeTarget)
	checkContains(t, tf.run("", "state", "show", "data.scion_project_members.b"), memberRole)
	checkContains(t, tf.run("", "state", "show", "data.scion_project_visitors.a"), ruleUser, `"rule"`)
	checkContains(t, tf.run("", "state", "show", "data.scion_project_visitors.b"), guestID, "false")
	checkContains(t, tf.run("", "state", "show", "data.scion_visitor_grants.mine"), guestID, projectA, projectB, `"expired"`, `"active"`)
	tf.config(strings.Replace(cfg, "provider = scion.visitor", "provider = scion", 1))
	tf.run("must identify a federated visitor", "plan")

	var version struct {
		Number string `json:"terraform_version"`
	}
	var major, minor int
	if err := json.Unmarshal([]byte(tf.run("", "version", "-json")), &version); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Sscanf(version.Number, "%d.%d", &major, &minor); err != nil {
		t.Fatal(err)
	}
	if major == 1 && minor < 14 {
		t.Log("Ownership action requires Terraform 1.14; verified core features above")
		return
	}
	actionConfig := fmt.Sprintf(`
action "scion_project_transfer_ownership" "transfer" {
  config {
    project_id = %q
    expected_owner_id = %q
    new_owner_id = %q
  }
}
`, projectA, ownerA, targetID)
	const invoke = "-invoke=action.scion_project_transfer_ownership.transfer"
	tf.config(cfg + actionConfig)
	tf.run("", "plan", invoke)
	tf.run("", "apply", "-auto-approve")
	tf.config(cfg + strings.Replace(actionConfig, ownerA, personID, 1))
	tf.run("Ownership transfer caller does not match", "apply", "-auto-approve", invoke)
	h.edit(func() {
		if len(h.writes) != 0 {
			t.Fatalf("plan, ordinary apply, or mismatched owner wrote: %v", h.writes)
		}
		h.failMember = "last_owner"
	})
	tf.config(cfg + actionConfig)
	tf.run("last_owner", "apply", "-auto-approve", invoke)
	h.edit(func() { h.failMember = "" })
	tf.run("", "apply", "-auto-approve", invoke)
	tf.run("Expected direct owner is not active", "apply", "-auto-approve", invoke)
	tf.run("", "apply", "-refresh-only", "-auto-approve")
	h.edit(func() {
		var want = "POST /api/v1/projects/" + projectA + "/transfer-ownership"
		owners := h.members[projectA]
		promoted, demoted := builtinFor(owners, "user", targetID), builtinFor(owners, "user", ownerA)
		if !slices.Equal(h.writes, []string{want, want}) || promoted == nil || promoted.RoleName != ownerRole ||
			demoted == nil || demoted.RoleName != memberRole || promoted.ID == beforeTarget || demoted.ID == beforeOwner ||
			memberByID(owners, beforeOwner) != nil || memberByID(owners, beforeTarget) != nil ||
			len(owners) != 3 || len(h.members[projectB]) != 1 {
			t.Fatalf("unexpected transfer history or post-state: %v, %v", h.writes, owners)
		}
		checkContains(t, tf.run("", "state", "show", "data.scion_project_members.a"), promoted.ID, demoted.ID)
	})
}
