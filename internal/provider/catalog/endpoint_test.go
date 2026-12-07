package catalog

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

func TestTerraformCatalogEndpointBinding(t *testing.T) {
	const rotatedToken = "fixture-rotated-token"
	for _, kind := range []catalogKind{templateKind, harnessConfigKind} {
		t.Run(kind.typeName(), func(t *testing.T) {
			collection := "/api/v1/" + kind.collection()
			id, scope, scopeID := templateID, "global", ""
			extra := ""
			if kind == harnessConfigKind {
				id, scope, scopeID = harnessID, "project", projectID
				extra = fmt.Sprintf("  scope_id = %q\n  initial_harness = \"claude\"\n", projectID)
			}
			address := "scion_" + kind.typeName() + ".example"
			importID := catalogID{catalogScope{scope, scopeID}, id}.String()
			item := fixtureItem(scope, scopeID, id, "example", "example", "active")
			if kind == harnessConfigKind {
				item["harness"] = "claude"
			}
			var originalReads, rotatedReads, foreignCalls atomic.Int64
			handler := func(w http.ResponseWriter, r *http.Request) {
				if token := r.Header.Get("Authorization"); token != "Bearer "+fixtureToken && token != "Bearer "+rotatedToken {
					t.Error("catalog request did not use fixture authentication")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == collection+"/"+id:
					if r.Header.Get("Authorization") == "Bearer "+rotatedToken {
						rotatedReads.Add(1)
					} else {
						originalReads.Add(1)
					}
					fixtureJSON(t, w, http.StatusOK, item)
				case kind == templateKind && r.Method == http.MethodPost && r.URL.Path == collection:
					fixtureJSON(t, w, http.StatusCreated, map[string]any{"template": item})
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}
			original := httptest.NewTLSServer(http.HandlerFunc(handler))
			defer original.Close()
			foreign := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				foreignCalls.Add(1)
				handler(w, r)
			}))
			defer foreign.Close()
			f := newTerraformFixture(t, original)
			rebound := f
			cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: foreign.Certificate().Raw})
			rebound.environment = append(append([]string(nil), f.environment...),
				"SCION_F01_FIXTURE_ENDPOINT="+foreign.URL+"/api/v1", "SCION_F01_FIXTURE_CERT="+string(cert))
			config := fmt.Sprintf("resource %q \"example\" {\n  scope = %q\n  name = \"example\"\n%s", "scion_"+kind.typeName(), scope, extra)
			f.config(config + "}\n")
			if kind == templateKind {
				f.mustRun("apply", "-no-color", "-auto-approve")
			} else {
				f.mustRun("import", "-no-color", address, importID)
			}
			rebound.mustFail("Catalog Hub Endpoint Mismatch", "plan", "-no-color", "-refresh-only")
			f.mustRun("plan", "-no-color", "-refresh=false", "-destroy", "-out=delete.plan")
			f.config(config + "  description = \"changed\"\n}\n")
			f.mustRun("plan", "-no-color", "-refresh=false", "-out=update.plan")
			rebound.mustFail("Catalog Hub Endpoint Mismatch", "apply", "-no-color", "update.plan")
			rebound.mustFail("Catalog Hub Endpoint Mismatch", "apply", "-no-color", "delete.plan")
			if got := foreignCalls.Load(); got != 0 {
				t.Fatalf("mismatched endpoint received %d API requests", got)
			}

			rotated := f
			rotated.environment = append(append([]string(nil), f.environment...), "SCION_F01_FIXTURE_TOKEN="+rotatedToken)
			f.config(config + "}\n")
			rotated.mustRun("plan", "-no-color", "-refresh-only", "-detailed-exitcode")
			if originalReads.Load() == 0 || rotatedReads.Load() == 0 {
				t.Fatal("expected scoped reads using both original and rotated credentials")
			}

			client, err := hub.NewWithRootCAs(original.URL, fixtureToken, nil)
			if err != nil {
				t.Fatal(err)
			}
			fingerprint := client.EndpointFingerprint()
			assertCatalogState(t, f.mustRun("show", "-json"), `"endpoint_fingerprint":"`+fingerprint+`"`)
			removeEndpointFromFixtureState(t, f)
			before := originalReads.Load()
			f.mustFail("Catalog Hub Endpoint Missing", "plan", "-no-color", "-refresh-only")
			if originalReads.Load() != before {
				t.Fatal("unbound state triggered a catalog read")
			}
			f.mustRun("state", "rm", address)
			f.mustRun("import", "-no-color", address, importID)
			assertCatalogState(t, f.mustRun("show", "-json"), `"endpoint_fingerprint":"`+fingerprint+`"`)
		})
	}
}

func removeEndpointFromFixtureState(t *testing.T, f terraformFixture) {
	t.Helper()
	statePath := filepath.Join(f.dir, "terraform.tfstate")
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	// Rewrite only the attribute, preserving Terraform's state metadata.
	var resources []map[string]json.RawMessage
	if err := json.Unmarshal(document["resources"], &resources); err != nil || len(resources) != 1 {
		t.Fatalf("expected one fixture resource: %v", err)
	}
	var instances []map[string]json.RawMessage
	if err := json.Unmarshal(resources[0]["instances"], &instances); err != nil || len(instances) != 1 {
		t.Fatalf("expected one fixture resource instance: %v", err)
	}
	var attrs map[string]json.RawMessage
	if err := json.Unmarshal(instances[0]["attributes"], &attrs); err != nil {
		t.Fatal(err)
	}
	delete(attrs, "endpoint_fingerprint")
	encode := func(value any) json.RawMessage {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	instances[0]["attributes"] = encode(attrs)
	resources[0]["instances"] = encode(instances)
	document["resources"] = encode(resources)
	writeFixture(t, statePath, string(encode(document)))
}
