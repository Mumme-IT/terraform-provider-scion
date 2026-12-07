package broker_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

func TestTerraformProjectProviderScope(t *testing.T) {
	tf := newTerraformFixture(t)
	a := &linkFixture{links: map[string]string{}}
	b := &linkFixture{links: map[string]string{projectID: ""}}
	hubA := startLinkHub(t, a)
	hubB := startLinkHub(t, b)
	original := tf.withHub(hubA, fixtureToken)
	rotated := tf.withHub(hubA, fixtureRotatedToken)
	foreignHub := tf.withHub(hubB, fixtureToken)
	foreignUser := tf.withHub(hubA, fixtureOtherToken)
	noProfile := tf.withHub(hubA, fixtureNoProfile)
	tf.config(fmt.Sprintf(`
resource "scion_project_provider" "link" {
  project_id = %q
  broker_id  = %q
}
`, projectID, brokerID))

	const hubMismatch = "configured Hub API base differs"
	const principalMismatch = "authenticated Hub principal differs"
	const unconfirmed = "cannot verify the authenticated Hub principal"
	noProfile.mustFail(unconfirmed, "apply", "-refresh=false", "-auto-approve")
	if _, got := linkCalls(a); got != 0 {
		t.Fatalf("unverified create sent %d addressed requests", got)
	}
	original.mustRun("plan", "-refresh=false", "-out=create.tfplan")
	foreignHub.mustFail("invalid new value for .hub_fingerprint", "apply", "create.tfplan")
	original.mustRun("plan", "-refresh=false", "-out=create.tfplan")
	rotated.mustRun("apply", "create.tfplan")
	state := original.mustRun("show", "-json")
	client, err := hub.New(hubA.URL, fixtureToken)
	if err != nil {
		t.Fatal(err)
	}
	principal := sha256.Sum256([]byte("user\x00" + fixtureUser))
	if !strings.Contains(state, `"hub_fingerprint":"`+client.EndpointFingerprint()+`"`) ||
		!strings.Contains(state, fmt.Sprintf(`"principal_fingerprint":"%x"`, principal)) {
		t.Fatalf("state has no verified scope: %s", state)
	}

	foreignHub.mustFail(hubMismatch, "plan", "-refresh-only")
	foreignHub.mustFail(hubMismatch, "plan", "-refresh=false")
	foreignHub.mustFail(hubMismatch, "plan", "-refresh=false", "-destroy")
	original.mustRun("plan", "-refresh=false", "-destroy", "-out=delete.tfplan")
	foreignHub.mustFail(hubMismatch, "apply", "delete.tfplan")
	_, beforeAddressed := linkCalls(a)
	foreignUser.mustFail(principalMismatch, "plan", "-refresh-only")
	foreignUser.mustFail(principalMismatch, "plan", "-refresh=false", "-destroy")
	original.mustRun("plan", "-refresh=false", "-destroy", "-out=delete.tfplan")
	foreignUser.mustFail(principalMismatch, "apply", "delete.tfplan")
	noProfile.mustFail(unconfirmed, "plan", "-refresh-only")
	if _, got := linkCalls(a); got != beforeAddressed {
		t.Fatalf("unverified credentials sent %d addressed requests", got-beforeAddressed)
	}
	rotated.mustRun("plan", "-detailed-exitcode")

	removeProjectProviderScope(t, tf)
	beforeCalls, _ := linkCalls(a)
	const reimport = "verify the link on its original Hub and re-import it"
	original.mustFail(reimport, "plan", "-refresh-only")
	original.mustFail(reimport, "destroy", "-refresh=false", "-auto-approve")
	if got, _ := linkCalls(a); got != beforeCalls {
		t.Fatalf("unbound state sent %d requests", got-beforeCalls)
	}
	original.mustRun("state", "show", resourceAddress)
	original.mustRun("state", "rm", resourceAddress)
	_, beforeAddressed = linkCalls(a)
	noProfile.mustFail(unconfirmed, "import", resourceAddress, projectID+"/"+brokerID)
	if _, got := linkCalls(a); got != beforeAddressed {
		t.Fatalf("unverified import sent %d addressed requests", got-beforeAddressed)
	}
	original.mustRun("import", resourceAddress, projectID+"/"+brokerID)
	foreignHub.mustFail(hubMismatch, "plan", "-refresh-only")
	foreignUser.mustFail(principalMismatch, "plan", "-refresh-only")
	rotated.mustRun("destroy", "-refresh=false", "-auto-approve")

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.calls != 0 || !reflect.DeepEqual(b.links, map[string]string{projectID: ""}) {
		t.Fatalf("wrong Hub received %d requests, writes %v; links %v", b.calls, b.writes, b.links)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	collection := "/api/v1/projects/" + projectID + "/providers"
	if !reflect.DeepEqual(a.writes, []string{"POST " + collection, "DELETE " + collection + "/" + brokerID}) || len(a.links) != 0 {
		t.Fatalf("unexpected writes to original Hub: %v; links %v", a.writes, a.links)
	}
}

func startLinkHub(t *testing.T, f *linkFixture) *httptest.Server {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		f.serve(t, w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

func linkCalls(f *linkFixture) (total, addressed int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, f.addressed
}

func removeProjectProviderScope(t *testing.T, tf terraformFixture) {
	t.Helper()
	name := filepath.Join(tf.dir, "terraform.tfstate")
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]json.RawMessage
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	// Keep every other field in the real state document unchanged.
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(state["resources"], &rows); err != nil || len(rows) != 1 {
		t.Fatalf("expected one resource in fixture state: %v", err)
	}
	var instances []map[string]json.RawMessage
	if err := json.Unmarshal(rows[0]["instances"], &instances); err != nil || len(instances) != 1 {
		t.Fatalf("expected one instance in fixture state: %v", err)
	}
	var attrs map[string]json.RawMessage
	if err := json.Unmarshal(instances[0]["attributes"], &attrs); err != nil {
		t.Fatal(err)
	}
	delete(attrs, "hub_fingerprint")
	delete(attrs, "principal_fingerprint")
	encode := func(value any) json.RawMessage {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	instances[0]["attributes"] = encode(attrs)
	rows[0]["instances"] = encode(instances)
	state["resources"] = encode(rows)
	writeFile(t, name, string(encode(state)))
}
