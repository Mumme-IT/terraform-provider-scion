package serviceaccount

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const endpointMismatch = "configured Hub API endpoint does not match"

func TestTerraformRegistrationEndpointBinding(t *testing.T) {
	// Both fixtures serve the same user and user-scoped registration UUIDs.
	original, foreign := setupFixtureHub(t), setupFixtureHub(t)
	tf := terraformCLI(t, original)
	const address = "scion_gcp_service_account.user"
	const importID = "user/" + fixtureUser + "/" + fixtureUserSA
	tf.config(fmt.Sprintf(`
resource "scion_gcp_service_account" "user" {
  scope = "user"
  scope_id = %q
  email = %q
}
`, fixtureUser, fixtureEmail))
	tf.run(0, "import", "-no-color", address, importID)
	fingerprint := original.client().EndpointFingerprint()
	stateFingerprint := `"endpoint_fingerprint":"` + fingerprint + `"`
	contains(t, tf.run(0, "show", "-json"), stateFingerprint)

	rotated := tf
	rotated.env = append(slices.Clone(tf.env), "SCION_K03_FIXTURE_TOKEN="+fixtureRotatedToken)
	rotated.run(0, "plan", "-no-color", "-refresh-only", "-detailed-exitcode")

	tf.run(0, "plan", "-no-color", "-refresh=false", "-destroy", "-out=destroy.plan")
	rebound := tf.withHub(foreign)
	for _, args := range [][]string{
		{"plan", "-no-color", "-refresh-only"},
		{"plan", "-no-color", "-refresh=false"},
		{"plan", "-no-color", "-refresh=false", "-destroy"},
		{"apply", "-no-color", "destroy.plan"},
	} {
		contains(t, rebound.run(1, args...), endpointMismatch)
	}
	if calls := foreign.calls(); len(calls) != 0 {
		t.Fatalf("the other Hub received requests for the bound registration: %v", calls)
	}
	contains(t, tf.run(0, "state", "list"), address)

	removeFixtureEndpoint(t, tf)
	before := len(original.calls())
	contains(t, tf.run(1, "plan", "-no-color", "-refresh-only"), "no verified Hub API endpoint")
	out := tf.run(1, "plan", "-no-color", "-refresh=false", "-destroy")
	contains(t, out, "verify the original Hub")
	contains(t, out, "re-import")
	if calls := original.calls(); len(calls) != before {
		t.Fatalf("the unbound state triggered Hub requests: %v", calls[before:])
	}
	tf.run(0, "state", "rm", address)
	tf.run(0, "import", "-no-color", address, importID)
	contains(t, tf.run(0, "show", "-json"), stateFingerprint)
	rotated.run(0, "plan", "-no-color", "-refresh=false", "-destroy", "-out=verified-destroy.plan")
	rotated.run(0, "apply", "-no-color", "verified-destroy.plan")
	if writes := original.writes(); !slices.Equal(writes, []string{"DELETE " + fixtureFlat + "/" + fixtureUserSA}) {
		t.Fatalf("the original Hub received unexpected writes: %v", writes)
	}
}

func TestTerraformRegistrationReplacementEndpointBinding(t *testing.T) {
	original, foreign := setupFixtureHub(t), setupFixtureHub(t)
	tf := terraformCLI(t, original)
	rebound := tf.withHub(foreign)
	config := `
resource "scion_gcp_service_account" "hub" {
  scope = "hub"
  email = %q

  lifecycle {
    create_before_destroy = true
	}
}
`
	tf.config(fmt.Sprintf(config, fixtureEmail))
	tf.run(0, "apply", "-no-color", "-auto-approve")
	contains(t, tf.run(0, "show", "-json"), `"endpoint_fingerprint":"`+original.client().EndpointFingerprint()+`"`)

	tf.config(fmt.Sprintf(config, "replacement@gcp-project.iam.gserviceaccount.com"))
	tf.run(0, "plan", "-no-color", "-refresh=false", "-out=replace.plan")
	// Terraform replans the create before it checks the old instance for deletion.
	contains(t, rebound.run(1, "apply", "-no-color", "replace.plan"), ".endpoint_fingerprint")
	if calls := foreign.calls(); len(calls) != 0 {
		t.Fatalf("the other Hub received requests from a saved plan: %v", calls)
	}
	tf.run(0, "apply", "-no-color", "-auto-approve")
}

func removeFixtureEndpoint(t *testing.T, tf terraformFixture) {
	t.Helper()
	statePath := filepath.Join(tf.dir, "terraform.tfstate")
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	var resources []map[string]json.RawMessage
	if err := json.Unmarshal(document["resources"], &resources); err != nil || len(resources) != 1 {
		t.Fatalf("expected one fixture resource, got %d: %v", len(resources), err)
	}
	var instances []map[string]json.RawMessage
	if err := json.Unmarshal(resources[0]["instances"], &instances); err != nil || len(instances) != 1 {
		t.Fatalf("expected one fixture instance, got %d: %v", len(instances), err)
	}
	var attributes map[string]json.RawMessage
	if err := json.Unmarshal(instances[0]["attributes"], &attributes); err != nil {
		t.Fatal(err)
	}
	delete(attributes, "endpoint_fingerprint")
	encode := func(value any) json.RawMessage {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	instances[0]["attributes"] = encode(attributes)
	resources[0]["instances"] = encode(instances)
	document["resources"] = encode(resources)
	writeTestFile(t, statePath, string(encode(document)), 0600)
}
