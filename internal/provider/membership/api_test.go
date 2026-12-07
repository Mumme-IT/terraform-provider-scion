package membership

import (
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

func contractClient(t *testing.T, handler http.HandlerFunc) *hub.Client {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL, "contract-token", roots)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestMemberListContract(t *testing.T) {
	const memberRow = `{"id":%q,"roleDefinitionId":"40000000-0000-4000-8000-000000000002",
		"principalType":"group","principalId":%q,"scopeType":"project","scopeId":%q,
		"roleName":"project-member","roleKind":"builtin","source":"direct"}`
	group := fmt.Sprintf(memberRow, guestID, ownerA, projectA)
	foreign := fmt.Sprintf(memberRow, guestID, ownerA, projectB)
	many := make([]string, 120)
	for i := range many {
		id := fmt.Sprintf("90000000-0000-4000-8000-%012d", len(many)-i)
		principalID := fmt.Sprintf("20000000-0000-4000-8000-%012d", i+1)
		many[i] = fmt.Sprintf(memberRow, id, principalID, projectA)
	}
	for _, tt := range []struct {
		name, body, failure string
		count               int
	}{
		{"empty snapshot", `{"items":[],"totalCount":0}`, "", 0},
		{"more than the default page", `{"items":[` + strings.Join(many, ",") + `],"totalCount":120}`, "", 120},
		{"count mismatch", `{"items":[` + group + `],"totalCount":2}`, "complete project member snapshot", 0},
		{"no count", `{"items":[]}`, "complete project member snapshot", 0},
		{"null rows", `{"items":null,"totalCount":0}`, "complete project member snapshot", 0},
		{"truncated", `{"items":[],"totalCount":0,"truncated":true}`, "complete project member snapshot", 0},
		{"unexplained warning", `{"items":[],"totalCount":0,"warnings":["filtered"]}`, "complete project member snapshot", 0},
		{"unexpected cursor", `{"items":[],"totalCount":0,"nextCursor":"opaque"}`, "complete project member snapshot", 0},
		{"successful error", `{"items":[],"totalCount":0,"error":{"code":"failure"}}`, "complete project member snapshot", 0},
		{"foreign project", `{"items":[` + foreign + `],"totalCount":1}`, "out-of-scope", 0},
		{"duplicate binding", `{"items":[` + group + `,` + group + `],"totalCount":2}`, "duplicate", 0},
		{"malformed body", `{"items":[`, "invalid or unexpected JSON", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := contractClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/projects/"+projectA+"/members" ||
					r.URL.RawQuery != "limit=2147483647" || r.Header.Get("Authorization") != "Bearer contract-token" {
					t.Errorf("unexpected list request: %s %s", r.Method, r.URL)
				}
				w.Header().Set("X-Request-ID", "contract-list")
				_, _ = io.WriteString(w, tt.body)
			})
			rows, err := listMembers(t.Context(), client, projectA)
			if tt.failure != "" {
				if err == nil || !strings.Contains(err.Error(), tt.failure) ||
					!strings.Contains(err.Error(), "HTTP 200 (request ID contract-list)") || rows != nil {
					t.Fatalf("want unpublished result and scoped diagnostic; got %d rows, %v", len(rows), err)
				}
				return
			}
			if err != nil || len(rows) != tt.count {
				t.Fatalf("unexpected member snapshot: %d rows, %v", len(rows), err)
			}
			if tt.count > 1 && (rows[0].ID != "90000000-0000-4000-8000-000000000001" ||
				rows[len(rows)-1].ID != "90000000-0000-4000-8000-000000000120") {
				t.Fatal("snapshot not sorted by binding ID")
			}
		})
	}
}

func TestVisitorListContract(t *testing.T) {
	row := fmt.Sprintf(`{"id":%q,"bindingId":%q,"principal":"workload","subject":"registered/workload",
		"issuer":%q,"status":"suspended","issuerAccepted":false,"source":"subject",
		"expiresAt":"2020-01-02T03:04:05Z"}`, guestID, ruleUser, issuer)
	for _, tt := range []struct {
		name, body, failure string
	}{
		{"registered workload and expired grant", `{"visitors":[` + row + `]}`, ""},
		{"missing list", `{}`, "complete project visitor list"},
		{"partial list", `{"visitors":[],"partial":true}`, "complete project visitor list"},
		{"missing issuer affirmation", `{"visitors":[` + strings.Replace(row, `"issuerAccepted":false,`, "", 1) + `]}`, "invalid or duplicate grant"},
		{"duplicate account", `{"visitors":[` + row + `,` + row + `]}`, "invalid or duplicate grant"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := contractClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/projects/"+projectA+"/visitors" || r.URL.RawQuery != "" {
					t.Errorf("unexpected visitor list request: %s %s", r.Method, r.URL)
				}
				_, _ = io.WriteString(w, tt.body)
			})
			rows, err := listVisitors(t.Context(), client, projectA)
			if tt.failure != "" {
				if err == nil || !strings.Contains(err.Error(), tt.failure) || rows != nil {
					t.Fatalf("expected no visitor list and %q, got %v, %v", tt.failure, rows, err)
				}
				return
			}
			if err != nil || len(rows) != 1 || !rows[0].managed() || rows[0].Email != "" || *rows[0].IssuerAccepted ||
				timeValue(rows[0].ExpiresAt).ValueString() != "2020-01-02T03:04:05Z" {
				t.Fatalf("incorrect workload grant observation: %v, %v", rows, err)
			}
		})
	}

	t.Run("gate refusal is not an empty list", func(t *testing.T) {
		client := contractClient(t, func(w http.ResponseWriter, r *http.Request) { denied(w, 404, "not_found") })
		rows, err := listVisitors(t.Context(), client, projectA)
		var apiErr *hub.APIError
		if rows != nil || !errors.As(err, &apiErr) || apiErr.StatusCode != 404 {
			t.Fatalf("did not preserve the Hub refusal: %v, %v", rows, err)
		}
		checkContains(t, err.Error(), "not_found", "fixture-p02-request", "federation.project_visitors")
		if strings.Contains(err.Error(), "fixture-private-detail") {
			t.Fatal("Hub error detail leaked")
		}
	})
}
