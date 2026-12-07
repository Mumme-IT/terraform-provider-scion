package quota

import (
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type quotaContractItem struct {
	newResource               func() resource.Resource
	id, importID, route, list string
	message                   string
	item                      map[string]any
}

func quotaContractItems() []quotaContractItem {
	return []quotaContractItem{
		{NewLimitResource, limitID, limitID, "/api/v1/admin/limits/" + limitID, "/api/v1/admin/limits",
			"Limit Definition", map[string]any{"id": limitID, "name": "owned", "resourceType": "agent", "defaultValue": 10,
				"system": false, "unit": "", "description": "", "updatedAt": revision}},
		{NewEntitlementResource, bindingID, limitID + "/" + bindingID, "/api/v1/admin/entitlements/" + bindingID,
			"/api/v1/admin/limits/" + limitID + "/entitlements", "Entitlement Binding", map[string]any{
				"id": bindingID, "limitDefinitionId": limitID, "subjectType": "system_default", "subjectId": "",
				"scopeType": "system", "scopeId": "", "value": 4, "updatedAt": revision}},
	}
}

func importQuotaContractItem(t *testing.T, item quotaContractItem, client *hub.Client) (resource.ResourceWithConfigure, tfsdk.State) {
	t.Helper()
	r := item.newResource().(resource.ResourceWithConfigure)
	configureQuotaContractItem(t, r, client)
	var schema resource.SchemaResponse
	r.Schema(t.Context(), resource.SchemaRequest{}, &schema)
	imported := resource.ImportStateResponse{State: tfsdk.State{Schema: schema.Schema}}
	r.(resource.ResourceWithImportState).ImportState(t.Context(), resource.ImportStateRequest{ID: item.importID}, &imported)
	if imported.Diagnostics.HasError() {
		t.Fatal(imported.Diagnostics)
	}
	return r, imported.State
}

func configureQuotaContractItem(t *testing.T, r resource.ResourceWithConfigure, client *hub.Client) {
	t.Helper()
	var configured resource.ConfigureResponse
	r.Configure(t.Context(), resource.ConfigureRequest{ProviderData: client}, &configured)
	if configured.Diagnostics.HasError() {
		t.Fatal(configured.Diagnostics)
	}
}

func TestQuotaAbsenceRequiresExactItemErrorAndAuthorizedCollection(t *testing.T) {
	for _, item := range quotaContractItems() {
		t.Run(item.message, func(t *testing.T) {
			for _, test := range []struct {
				name                       string
				itemStatus, collectionCode int
				message                    string
				contradicted, malformed    bool
				absent                     bool
			}{
				{name: "confirmed item 404", itemStatus: 404, collectionCode: 200, message: item.message, absent: true},
				{name: "route or gate 404", itemStatus: 404, message: "Resource"},
				{name: "wrong item 404", itemStatus: 404, message: "Parent"},
				{name: "item forbidden", itemStatus: 403, message: item.message},
				{name: "collection forbidden", itemStatus: 404, collectionCode: 403, message: item.message},
				{name: "collection masked", itemStatus: 404, collectionCode: 404, message: item.message},
				{name: "collection contradicts item", itemStatus: 404, collectionCode: 200, message: item.message, contradicted: true},
				{name: "collection incomplete", itemStatus: 404, collectionCode: 200, message: item.message, malformed: true},
			} {
				t.Run(test.name, func(t *testing.T) {
					var drift atomic.Bool
					client := quotaFixture(t, func(w http.ResponseWriter, r *http.Request) {
						switch r.Method + " " + r.URL.Path {
						case "GET " + item.route:
							if !drift.Load() {
								writeJSON(w, http.StatusOK, item.item)
							} else if test.itemStatus == http.StatusNotFound {
								quotaNotFound(w, test.message)
							} else {
								w.WriteHeader(test.itemStatus)
							}
						case "GET " + item.list:
							if test.collectionCode == 0 {
								t.Error("unexpected collection access for ambiguous item error")
								w.WriteHeader(http.StatusInternalServerError)
								return
							}
							list := []any{}
							if test.contradicted {
								list = append(list, item.item)
							}
							count := len(list)
							if test.malformed {
								count++
							}
							writeJSON(w, test.collectionCode, map[string]any{"items": list, "totalCount": count})
						default:
							t.Errorf("unexpected request %s %s", r.Method, r.URL)
							w.WriteHeader(http.StatusInternalServerError)
						}
					})
					r, state := importQuotaContractItem(t, item, client)
					drift.Store(true)
					read := resource.ReadResponse{State: state}
					r.Read(t.Context(), resource.ReadRequest{State: state}, &read)
					deleted := deleteResource(t, r, state)
					if test.absent {
						if read.Diagnostics.HasError() || !read.State.Raw.IsNull() || deleted.Diagnostics.HasError() || !deleted.State.Raw.IsNull() {
							t.Fatalf("confirmed absence did not clear state: read %v; delete %v", read.Diagnostics, deleted.Diagnostics)
						}
					} else if !read.Diagnostics.HasError() || !read.State.Raw.Equal(state.Raw) ||
						!deleted.Diagnostics.HasError() || !deleted.State.Raw.Equal(state.Raw) {
						t.Fatalf("ambiguous response did not retain state: read %v; delete %v", read.Diagnostics, deleted.Diagnostics)
					}
				})
			}
		})
	}
}

func TestQuotaDeleteChecksItemReadback(t *testing.T) {
	for _, item := range quotaContractItems() {
		t.Run(item.message, func(t *testing.T) {
			for _, test := range []struct {
				name                         string
				deleteStatus, readbackStatus int
				exact                        bool
			}{
				{"confirmed race to delete", 404, 404, true},
				{"masked readback after 204", 204, 404, false},
				{"forbidden readback after 204", 204, 403, false},
				{"still present after 204", 204, 200, false},
			} {
				t.Run(test.name, func(t *testing.T) {
					var deleted atomic.Bool
					client := quotaFixture(t, func(w http.ResponseWriter, r *http.Request) {
						if r.Header.Get("If-Match") != "" {
							t.Error("DELETE and associated GETs must not send If-Match")
						}
						switch r.Method + " " + r.URL.Path {
						case "GET " + item.route:
							switch {
							case !deleted.Load() || test.readbackStatus == http.StatusOK:
								writeJSON(w, http.StatusOK, item.item)
							case test.exact:
								quotaNotFound(w, item.message)
							case test.readbackStatus == http.StatusNotFound:
								quotaNotFound(w, "Resource")
							default:
								w.WriteHeader(test.readbackStatus)
							}
						case "GET " + item.list, "GET /api/v1/admin/limits/" + limitID + "/entitlements":
							writeJSON(w, http.StatusOK, map[string]any{"items": []any{}, "totalCount": 0})
						case "DELETE " + item.route:
							deleted.Store(true)
							if test.deleteStatus == http.StatusNotFound {
								quotaNotFound(w, item.message)
							} else {
								w.WriteHeader(test.deleteStatus)
							}
						default:
							t.Errorf("unexpected request %s %s", r.Method, r.URL)
							w.WriteHeader(http.StatusInternalServerError)
						}
					})
					r, state := importQuotaContractItem(t, item, client)
					result := deleteResource(t, r, state)
					if !deleted.Load() || result.Diagnostics.HasError() == test.exact ||
						result.State.Raw.IsNull() != test.exact || (!test.exact && !result.State.Raw.Equal(state.Raw)) {
						t.Fatalf("unexpected DELETE outcome: %v", result.Diagnostics)
					}
				})
			}
		})
	}
}

func TestQuotaStateRejectsDifferentHubAndIdentity(t *testing.T) {
	for _, item := range quotaContractItems() {
		t.Run(item.message, func(t *testing.T) {
			var firstCalls, otherCalls atomic.Int32
			fixture := func(calls *atomic.Int32) *httptest.Server {
				server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					identity := quotaUserID
					if r.Header.Get("Authorization") == "Bearer another-identity" {
						identity = otherLimitID
					}
					if serveQuotaIdentity(w, r, identity) {
						return
					}
					calls.Add(1)
					if r.Method == http.MethodGet && r.URL.Path == item.route {
						writeJSON(w, http.StatusOK, item.item)
						return
					}
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusInternalServerError)
				}))
				t.Cleanup(server.Close)
				return server
			}
			client := func(server *httptest.Server, token string) *hub.Client {
				roots := x509.NewCertPool()
				roots.AddCert(server.Certificate())
				value, err := hub.NewWithRootCAs(server.URL, token, roots)
				if err != nil {
					t.Fatal(err)
				}
				return value
			}
			first, second := fixture(&firstCalls), fixture(&otherCalls)
			r, state := importQuotaContractItem(t, item, client(first, fixtureToken))
			configureQuotaContractItem(t, r, client(first, "rotated-token"))
			read := resource.ReadResponse{State: state}
			r.Read(t.Context(), resource.ReadRequest{State: state}, &read)
			if read.Diagnostics.HasError() || !read.State.Raw.Equal(state.Raw) {
				t.Fatalf("same identity with a new token did not retain its binding: %v", read.Diagnostics)
			}
			for _, other := range []*hub.Client{client(second, fixtureToken), client(first, "another-identity")} {
				configureQuotaContractItem(t, r, other)
				read = resource.ReadResponse{State: state}
				r.Read(t.Context(), resource.ReadRequest{State: state}, &read)
				result := deleteResource(t, r, state)
				if !read.Diagnostics.HasError() || !read.State.Raw.Equal(state.Raw) ||
					!result.Diagnostics.HasError() || !result.State.Raw.Equal(state.Raw) {
					t.Fatalf("changed Hub or identity accepted: read %v; delete %v", read.Diagnostics, result.Diagnostics)
				}
				plan := tfsdk.Plan{Schema: state.Schema, Raw: state.Raw}
				created := resource.CreateResponse{State: tfsdk.State{Schema: state.Schema}}
				r.Create(t.Context(), resource.CreateRequest{Plan: plan}, &created)
				updated := resource.UpdateResponse{State: state}
				r.Update(t.Context(), resource.UpdateRequest{State: state, Plan: plan}, &updated)
				if !created.Diagnostics.HasError() || !updated.Diagnostics.HasError() || !updated.State.Raw.Equal(state.Raw) {
					t.Fatalf("changed Hub or identity accepted: create %v; update %v", created.Diagnostics, updated.Diagnostics)
				}
			}
			configureQuotaContractItem(t, r, client(first, fixtureToken))
			unbound := state
			if diags := unbound.SetAttribute(t.Context(), path.Root(quotaScopeAttribute), types.StringNull()); diags.HasError() {
				t.Fatal(diags)
			}
			read = resource.ReadResponse{State: unbound}
			r.Read(t.Context(), resource.ReadRequest{State: unbound}, &read)
			if !read.Diagnostics.HasError() || !read.State.Raw.Equal(unbound.Raw) {
				t.Fatalf("unbound state was adopted automatically: %v", read.Diagnostics)
			}
			if firstCalls.Load() != 2 || otherCalls.Load() != 0 {
				t.Fatalf("expected no item requests before binding confirmation, got first %d / second %d", firstCalls.Load(), otherCalls.Load())
			}
		})
	}
}

func TestEntitlementUpdateUsesVerifiedPriorRevisionAndDoesNotRetry(t *testing.T) {
	item := quotaContractItems()[1]
	const preciseRevision = "2026-04-04T10:00:00.123456789Z"
	const wireRevision = `"2026-04-04T10:00:00.123456Z"`
	item.item["updatedAt"] = preciseRevision
	var reads, writes atomic.Int32
	client := quotaFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET " + item.route:
			reads.Add(1)
			writeJSON(w, http.StatusOK, item.item)
		case "PUT " + item.route:
			// A concurrent write occurred after the consistency GET. The
			// Hub rejects the old revision rather than replacing that write.
			writes.Add(1)
			if got := r.Header.Get("If-Match"); got != wireRevision {
				t.Errorf("If-Match = %q; want %q", got, wireRevision)
				w.WriteHeader(http.StatusOK)
				return
			}
			writeJSON(w, http.StatusPreconditionFailed, map[string]any{"error": map[string]string{
				"code": "revision_conflict", "message": "entitlement binding revision mismatch; refresh and retry",
			}})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	r, state := importQuotaContractItem(t, item, client)
	var desired entitlementResourceModel
	if diags := state.Get(t.Context(), &desired); diags.HasError() {
		t.Fatal(diags)
	}
	desired.Value = types.Int64Value(12)
	plan := tfsdk.Plan{Schema: state.Schema}
	if diags := plan.Set(t.Context(), desired); diags.HasError() {
		t.Fatal(diags)
	}
	result := resource.UpdateResponse{State: state}
	r.Update(t.Context(), resource.UpdateRequest{State: state, Plan: plan}, &result)
	if !result.Diagnostics.HasError() || !result.State.Raw.Equal(state.Raw) ||
		!strings.Contains(result.Diagnostics.Errors()[0].Detail(), "HTTP 412 (revision_conflict)") ||
		reads.Load() != 2 || writes.Load() != 1 {
		t.Fatalf("concurrent update was not rejected cleanly: reads %d, writes %d, %v", reads.Load(), writes.Load(), result.Diagnostics)
	}
}
