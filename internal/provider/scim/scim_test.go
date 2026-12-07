package scim

import (
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const (
	fixtureSCMRoute    = "/api/v1/scm/providers"
	fixtureConfigRoute = "/api/v1/admin/scim/config"
	fixtureTokensRoute = "/api/v1/admin/scim/tokens"
	fixtureTokenID     = "00000000-0000-4000-8000-000000000001"
	fixtureRevokeRoute = fixtureTokensRoute + "/" + fixtureTokenID + "/revoke"
	fixtureCredential  = "test-hub-credential"
	fixtureSecret      = "fixture-secret-do-not-persist"
	fixtureHash        = "fixture-hash-do-not-persist"
)

// The JSON fixtures follow Scion v0.4.0-preview.6 (8333e761). The unexpected
// secret fields test defensive decoding; the pinned read handlers omit them.
const fixtureConfig = `{
  "enabled": false, "default_role": "viewer", "max_tokens": 10,
  "token_max_expiry_days": 90, "rate_limit_per_minute": 100, "delete_mode": "safe_delete"
}`

const fixtureToken = `{
  "id": "` + fixtureTokenID + `", "name": "directory sync", "prefix": "scion_scim_AbcDE_-9",
  "created": "2026-03-01T10:00:00Z", "revoked": false,
  "token": "` + fixtureSecret + `", "key_hash": "` + fixtureHash + `"
}`

const fixtureRevokedToken = `{
  "id": "00000000-0000-4000-8000-000000000002", "name": "previous sync", "prefix": "scion_scim_01234567",
  "created_by": "admin-1", "created": "2026-02-01T10:00:00Z", "expires_at": "2026-05-01T10:00:00Z",
  "last_used": "2026-02-02T10:00:00Z", "revoked": true, "revoked_at": "2026-02-10T10:00:00Z", "revoked_by": "admin-2"
}`

func TestSCMProvidersRead(t *testing.T) {
	const catalog = `{"providers":[
	  {"provider":"github","display_name":"GitHub","web_host":"github.com","git_hosts":["github.com","ssh.github.com"]},
	  {"provider":"gitlab","display_name":"GitLab","web_host":"gitlab.com","git_hosts":["gitlab.com","altssh.gitlab.com"]},
	  {"provider":"azuredevops","display_name":"Azure DevOps","web_host":"dev.azure.com","web_host_aliases":["*.visualstudio.com"],
	   "git_hosts":["dev.azure.com","ssh.dev.azure.com","*.visualstudio.com","vs-ssh.visualstudio.com"]},
	  {"provider":"bitbucket","display_name":"Bitbucket","web_host":"bitbucket.org","git_hosts":["bitbucket.org","altssh.bitbucket.org"]}
	]}`
	client := newTLSFixture(t, fixtureExchange{http.MethodGet, fixtureSCMRoute, "", http.StatusOK, catalog})
	resp := readDataSource(t, NewSCMProvidersDataSource, "scion_scm_providers", client, `{}`)
	assertNoDiagnostics(t, resp.Diagnostics)
	var state scmProviders
	assertNoDiagnostics(t, resp.State.Get(t.Context(), &state))
	if len(state.Providers) != 4 || state.Providers[0].Provider != "github" || state.Providers[0].WebHostAliases == nil ||
		len(state.Providers[0].WebHostAliases) != 0 {
		t.Fatalf("Unexpected typed SCM catalog: %+v", state)
	}
	azure := state.Providers[2]
	if azure.Provider != "azuredevops" || azure.DisplayName != "Azure DevOps" || azure.WebHost != "dev.azure.com" ||
		len(azure.WebHostAliases) != 1 || azure.WebHostAliases[0] != "*.visualstudio.com" ||
		len(azure.GitHosts) != 4 || azure.GitHosts[1] != "ssh.dev.azure.com" {
		t.Fatalf("Unexpected typed SCM catalog: %+v", state)
	}
}

func TestConfigRead(t *testing.T) {
	client := newTLSFixture(t, fixtureExchange{http.MethodGet, fixtureConfigRoute, "", http.StatusOK, fixtureConfig})
	resp := readDataSource(t, NewConfigDataSource, "scion_scim_config", client, `{}`)
	assertNoDiagnostics(t, resp.Diagnostics)
	var state configValues
	assertNoDiagnostics(t, resp.State.Get(t.Context(), &state))
	if !state.complete() || *state.Enabled || *state.DefaultRole != "viewer" || *state.MaxTokens != 10 ||
		*state.TokenMaxExpiryDays != 90 || *state.RateLimitPerMinute != 100 || *state.DeleteMode != "safe_delete" {
		t.Fatal("Effective settings did not round-trip through Terraform state")
	}
}

func TestTokenMetadataRead(t *testing.T) {
	t.Run("default view is empty", func(t *testing.T) {
		client := newTLSFixture(t, fixtureExchange{http.MethodGet, fixtureTokensRoute, "", http.StatusOK, `{"items":[],"totalCount":0}`})
		resp := readDataSource(t, NewTokensDataSource, "scion_scim_tokens", client, `{}`)
		assertNoDiagnostics(t, resp.Diagnostics)
		var state tokensState
		assertNoDiagnostics(t, resp.State.Get(t.Context(), &state))
		if !state.IncludeRevoked.IsNull() || state.TotalCount != 0 || state.Tokens == nil || len(state.Tokens) != 0 {
			t.Fatalf("Unexpected empty token view: %+v", state)
		}
	})
	t.Run("cursor and redaction", func(t *testing.T) {
		client := newTLSFixture(t,
			fixtureExchange{http.MethodGet, fixtureTokensRoute + "?include_revoked=true", "", http.StatusOK,
				`{"items":[` + fixtureToken + `],"totalCount":2,"nextCursor":"page+/= 2"}`},
			fixtureExchange{http.MethodGet, fixtureTokensRoute + "?cursor=page%2B%2F%3D+2&include_revoked=true", "", http.StatusOK,
				`{"items":[` + fixtureRevokedToken + `],"totalCount":2}`},
		)
		resp := readDataSource(t, NewTokensDataSource, "scion_scim_tokens", client, `{"include_revoked":true}`)
		assertNoDiagnostics(t, resp.Diagnostics)
		var state tokensState
		assertNoDiagnostics(t, resp.State.Get(t.Context(), &state))
		if !state.IncludeRevoked.ValueBool() || state.TotalCount != 2 || len(state.Tokens) != 2 {
			t.Fatalf("Unexpected paged token state: %+v", state)
		}
		newer, older := state.Tokens[0], state.Tokens[1]
		if newer.ID != fixtureTokenID || newer.Name != "directory sync" || newer.Prefix != "scion_scim_AbcDE_-9" ||
			newer.Created != "2026-03-01T10:00:00Z" || newer.Revoked == nil || *newer.Revoked ||
			newer.ExpiresAt != nil || newer.CreatedBy != nil || newer.LastUsed != nil || newer.RevokedAt != nil || newer.RevokedBy != nil ||
			older.ID != "00000000-0000-4000-8000-000000000002" || older.Revoked == nil || !*older.Revoked ||
			older.CreatedBy == nil || *older.CreatedBy != "admin-1" || older.ExpiresAt == nil || *older.ExpiresAt != "2026-05-01T10:00:00Z" ||
			older.LastUsed == nil || *older.LastUsed != "2026-02-02T10:00:00Z" ||
			older.RevokedAt == nil || *older.RevokedAt != "2026-02-10T10:00:00Z" || older.RevokedBy == nil || *older.RevokedBy != "admin-2" {
			t.Fatal("Allowlisted token metadata did not round-trip through Terraform state")
		}
		assertRedacted(t, resp.State.Raw.String())
	})
}

func TestReadFailures(t *testing.T) {
	const denied = `{"error":{"code":"forbidden","message":"` + fixtureSecret + `"}}`
	const missing = `{"error":{"code":"not_found","message":"` + fixtureSecret + `"}}`
	for _, tt := range []struct {
		name        string
		newSource   func() datasource.DataSource
		typeName    string
		exchanges   []fixtureExchange
		wantDetails []string
	}{
		{"SCM gate", NewSCMProvidersDataSource, "scion_scm_providers",
			[]fixtureExchange{{http.MethodGet, fixtureSCMRoute, "", http.StatusNotFound, missing}},
			[]string{"scm.multi_provider", "does not distinguish", "404", "not_found", "fixture-scim"}},
		{"SCM read denied", NewSCMProvidersDataSource, "scion_scm_providers",
			[]fixtureExchange{{http.MethodGet, fixtureSCMRoute, "", http.StatusForbidden, denied}},
			[]string{"authenticated Hub credential", "403", "forbidden", "fixture-scim"}},
		{"SCIM config gate", NewConfigDataSource, "scion_scim_config",
			[]fixtureExchange{{http.MethodGet, fixtureConfigRoute, "", http.StatusNotFound, missing}},
			[]string{"hub.scim_provisioning", "does not distinguish", "404", "not_found", "fixture-scim"}},
		{"SCIM config read denied", NewConfigDataSource, "scion_scim_config",
			[]fixtureExchange{{http.MethodGet, fixtureConfigRoute, "", http.StatusForbidden, denied}},
			[]string{"hub.scim.read", "hub_scim:read", "403", "forbidden", "fixture-scim"}},
		{"SCIM token gate", NewTokensDataSource, "scion_scim_tokens",
			[]fixtureExchange{{http.MethodGet, fixtureTokensRoute, "", http.StatusNotFound, missing}},
			[]string{"hub.scim_provisioning", "does not distinguish", "404", "not_found", "fixture-scim"}},
		{"SCIM token read denied", NewTokensDataSource, "scion_scim_tokens",
			[]fixtureExchange{{http.MethodGet, fixtureTokensRoute, "", http.StatusForbidden, denied}},
			[]string{"hub.scim.read", "hub_scim:read", "403", "forbidden", "fixture-scim"}},
		{"incomplete configuration", NewConfigDataSource, "scion_scim_config",
			[]fixtureExchange{{http.MethodGet, fixtureConfigRoute, "", http.StatusOK, `{"enabled":false}`}},
			[]string{"Incomplete SCIM configuration"}},
		{"unexpected read status", NewConfigDataSource, "scion_scim_config",
			[]fixtureExchange{{http.MethodGet, fixtureConfigRoute, "", http.StatusAccepted, fixtureConfig}},
			[]string{"HTTP 202", "expected HTTP 200", "fixture-scim"}},
		{"truncated token page", NewTokensDataSource, "scion_scim_tokens",
			[]fixtureExchange{{http.MethodGet, fixtureTokensRoute, "", http.StatusOK, `{"items":[` + fixtureToken + `],"totalCount":2}`}},
			[]string{"Inconsistent SCIM token list"}},
		{"repeated cursor", NewTokensDataSource, "scion_scim_tokens",
			[]fixtureExchange{
				{http.MethodGet, fixtureTokensRoute, "", http.StatusOK, `{"items":[` + fixtureToken + `],"totalCount":3,"nextCursor":"second"}`},
				{http.MethodGet, fixtureTokensRoute + "?cursor=second", "", http.StatusOK,
					`{"items":[` + strings.Replace(fixtureToken, fixtureTokenID, "00000000-0000-4000-8000-000000000002", 1) + `],"totalCount":3,"nextCursor":"second"}`},
			}, []string{"repeated cursor"}},
		{"full token in prefix field", NewTokensDataSource, "scion_scim_tokens",
			[]fixtureExchange{{http.MethodGet, fixtureTokensRoute, "", http.StatusOK,
				`{"items":[` + strings.Replace(fixtureToken, "scion_scim_AbcDE_-9", fixtureSecret, 1) + `],"totalCount":1}`}},
			[]string{"Invalid SCIM token metadata"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := newTLSFixture(t, tt.exchanges...)
			resp := readDataSource(t, tt.newSource, tt.typeName, client, `{}`)
			assertDiagnostic(t, resp.Diagnostics, tt.wantDetails...)
			if !resp.State.Raw.IsNull() {
				t.Fatal("The data source published partial state")
			}
		})
	}
}

func TestExplicitSCIMActions(t *testing.T) {
	t.Run("partial update keeps false", func(t *testing.T) {
		client := newTLSFixture(t, fixtureExchange{
			http.MethodPut, fixtureConfigRoute, `{"enabled":false,"default_role":"viewer"}`, http.StatusOK, fixtureConfig,
		})
		diags := invokeAction(t, NewConfigSetAction, "scion_scim_config_set", client, `{"enabled":false,"default_role":"viewer"}`)
		assertNoDiagnostics(t, diags)
	})
	t.Run("revoke has no body", func(t *testing.T) {
		client := newTLSFixture(t, fixtureExchange{http.MethodPost, fixtureRevokeRoute, "", http.StatusNoContent, ""})
		diags := invokeAction(t, NewTokenRevokeAction, "scion_scim_token_revoke", client, `{"token_id":"`+fixtureTokenID+`"}`)
		assertNoDiagnostics(t, diags)
	})
}

func TestSCIMActionInputValidation(t *testing.T) {
	for _, tt := range []struct {
		name, config, want string
	}{
		{"empty update", `{}`, "Empty SCIM configuration update"},
		{"role", `{"default_role":"admin"}`, "Invalid default role"},
		{"delete mode", `{"delete_mode":"delete"}`, "Invalid delete mode"},
		{"token limit", `{"max_tokens":51}`, "Invalid maximum token count"},
		{"expiry days", `{"token_max_expiry_days":0}`, "Invalid maximum token lifetime"},
		{"rate limit", `{"rate_limit_per_minute":10001}`, "Invalid rate limit"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := newTLSFixture(t)
			diags := invokeAction(t, NewConfigSetAction, "scion_scim_config_set", client, tt.config)
			assertDiagnostic(t, diags, tt.want)
		})
	}
	t.Run("invalid token ID", func(t *testing.T) {
		client := newTLSFixture(t)
		diags := invokeAction(t, NewTokenRevokeAction, "scion_scim_token_revoke", client, `{"token_id":"../`+fixtureSecret+`"}`)
		assertDiagnostic(t, diags, "Invalid SCIM token ID")
	})
}

func TestSCIMActionFailures(t *testing.T) {
	const denied = `{"error":{"code":"forbidden","message":"` + fixtureSecret + `","details":{"reason":"CREDENTIAL_MANAGEMENT","credential":"session_required"}}}`
	for _, tt := range []struct {
		name        string
		exchange    fixtureExchange
		wantDetails []string
	}{
		{"set with User Access Token", fixtureExchange{http.MethodPut, fixtureConfigRoute, `{"enabled":false}`, http.StatusForbidden, denied},
			[]string{"HTTP 403", "fixture-scim", "session JWT", "hub.scim.update", "User Access Tokens cannot"}},
		{"set with DB-backed settings unavailable", fixtureExchange{http.MethodPut, fixtureConfigRoute, `{"enabled":false}`, http.StatusNotImplemented,
			`{"error":{"code":"not_implemented","message":"` + fixtureSecret + `"}}`},
			[]string{"HTTP 501", "not_implemented", "DB-backed operational settings"}},
		{"set with revision conflict", fixtureExchange{http.MethodPut, fixtureConfigRoute, `{"enabled":false}`, http.StatusConflict,
			`{"error":{"code":"revision_conflict","message":"` + fixtureSecret + `"}}`},
			[]string{"HTTP 409", "revision_conflict", "Read scim_config"}},
		{"set with lost response", fixtureExchange{http.MethodPut, fixtureConfigRoute, `{"enabled":false}`, 0, ""},
			[]string{"The result is unknown", "Read scim_config"}},
		{"set with unconfirmed readback", fixtureExchange{http.MethodPut, fixtureConfigRoute, `{"enabled":false}`, http.StatusOK,
			strings.Replace(fixtureConfig, `"enabled": false`, `"enabled": true`, 1)},
			[]string{"SCIM configuration update not confirmed", "Read scim_config"}},
		{"set with invalid JSON readback", fixtureExchange{http.MethodPut, fixtureConfigRoute, `{"enabled":false}`, http.StatusOK, fixtureSecret},
			[]string{"HTTP 200", "fixture-scim", "The result is unknown", "Read scim_config"}},
		{"revoke with User Access Token", fixtureExchange{http.MethodPost, fixtureRevokeRoute, "", http.StatusForbidden, denied},
			[]string{"HTTP 403", "fixture-scim", "session JWT", "hub.scim.update", "User Access Tokens cannot"}},
		{"revoke returns not found", fixtureExchange{http.MethodPost, fixtureRevokeRoute, "", http.StatusNotFound,
			`{"error":{"code":"not_found","message":"` + fixtureSecret + `"}}`},
			[]string{"HTTP 404", "not_found", "hub.scim_provisioning", "does not confirm"}},
		{"revoke with lost response", fixtureExchange{http.MethodPost, fixtureRevokeRoute, "", 0, ""},
			[]string{"The result is unknown", "Read scim_tokens with include_revoked = true"}},
		{"revoke with unexpected status", fixtureExchange{http.MethodPost, fixtureRevokeRoute, "", http.StatusAccepted, ""},
			[]string{"HTTP 202", "expected HTTP 204", "fixture-scim", "The result is unknown"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := newTLSFixture(t, tt.exchange)
			var diags diag.Diagnostics
			if tt.exchange.method == http.MethodPut {
				diags = invokeAction(t, NewConfigSetAction, "scion_scim_config_set", client, `{"enabled":false}`)
			} else {
				diags = invokeAction(t, NewTokenRevokeAction, "scion_scim_token_revoke", client, `{"token_id":"`+fixtureTokenID+`"}`)
			}
			assertDiagnostic(t, diags, tt.wantDetails...)
		})
	}
}

type fixtureExchange struct {
	method, uri, body string
	status            int
	response          string
}

func newTLSFixture(t *testing.T, exchanges ...fixtureExchange) *hub.Client {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(calls.Add(1)) - 1
		if i >= len(exchanges) {
			t.Errorf("Unexpected Hub call: %s %s", r.Method, r.URL.RequestURI())
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		expected := exchanges[i]
		if r.Method != expected.method || r.URL.RequestURI() != expected.uri {
			t.Errorf("Hub call %d: got %s %s; want %s %s", i+1, r.Method, r.URL.RequestURI(), expected.method, expected.uri)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || strings.TrimSpace(string(body)) != expected.body ||
			r.Header.Get("Authorization") != "Bearer "+fixtureCredential ||
			(expected.body != "" && r.Header.Get("Content-Type") != "application/json") {
			t.Error("The Hub request had an unexpected body or headers")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if expected.status == 0 {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-ID", "fixture-scim")
		w.WriteHeader(expected.status)
		_, _ = io.WriteString(w, expected.response)
	}))
	t.Cleanup(func() {
		server.Close()
		if got := int(calls.Load()); got != len(exchanges) {
			t.Errorf("Hub call count: got %d; want %d", got, len(exchanges))
		}
	})
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := hub.NewWithRootCAs(server.URL, fixtureCredential, roots)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func readDataSource(t *testing.T, ctor func() datasource.DataSource, typeName string, client *hub.Client, raw string) datasource.ReadResponse {
	t.Helper()
	ctx := t.Context()
	ds := ctor().(datasource.DataSourceWithConfigure)
	var metadata datasource.MetadataResponse
	ds.Metadata(ctx, datasource.MetadataRequest{ProviderTypeName: "scion"}, &metadata)
	if metadata.TypeName != typeName {
		t.Fatalf("Data source type: got %q; want %q", metadata.TypeName, typeName)
	}
	var schema datasource.SchemaResponse
	ds.Schema(ctx, datasource.SchemaRequest{}, &schema)
	assertNoDiagnostics(t, schema.Diagnostics)
	assertNoDiagnostics(t, schema.Schema.ValidateImplementation(ctx))
	var configured datasource.ConfigureResponse
	ds.Configure(ctx, datasource.ConfigureRequest{ProviderData: client}, &configured)
	assertNoDiagnostics(t, configured.Diagnostics)
	typ := schema.Schema.Type().TerraformType(ctx)
	resp := datasource.ReadResponse{State: tfsdk.State{Schema: schema.Schema, Raw: tftypes.NewValue(typ, nil)}}
	ds.Read(ctx, datasource.ReadRequest{Config: tfsdk.Config{Schema: schema.Schema, Raw: terraformConfig(t, typ, raw)}}, &resp)
	return resp
}

func invokeAction(t *testing.T, ctor func() action.Action, typeName string, client *hub.Client, raw string) diag.Diagnostics {
	t.Helper()
	ctx := t.Context()
	a := ctor().(action.ActionWithConfigure)
	var metadata action.MetadataResponse
	a.Metadata(ctx, action.MetadataRequest{ProviderTypeName: "scion"}, &metadata)
	if metadata.TypeName != typeName {
		t.Fatalf("Action type: got %q; want %q", metadata.TypeName, typeName)
	}
	var schema action.SchemaResponse
	a.Schema(ctx, action.SchemaRequest{}, &schema)
	assertNoDiagnostics(t, schema.Diagnostics)
	assertNoDiagnostics(t, schema.Schema.ValidateImplementation(ctx))
	var configured action.ConfigureResponse
	a.Configure(ctx, action.ConfigureRequest{ProviderData: client}, &configured)
	assertNoDiagnostics(t, configured.Diagnostics)
	var resp action.InvokeResponse
	typ := schema.Schema.Type().TerraformType(ctx)
	a.Invoke(ctx, action.InvokeRequest{Config: tfsdk.Config{Schema: schema.Schema, Raw: terraformConfig(t, typ, raw)}}, &resp)
	return resp.Diagnostics
}

func terraformConfig(t *testing.T, typ tftypes.Type, raw string) tftypes.Value {
	t.Helper()
	value, err := (tfprotov6.DynamicValue{JSON: []byte(raw)}).Unmarshal(typ)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func assertNoDiagnostics(t *testing.T, diags diag.Diagnostics) {
	t.Helper()
	if diags.HasError() {
		t.Fatalf("Unexpected diagnostics: %v", diags)
	}
}

func assertDiagnostic(t *testing.T, diags diag.Diagnostics, expected ...string) {
	t.Helper()
	if !diags.HasError() {
		t.Fatal("Expected an error diagnostic")
	}
	var text strings.Builder
	for _, diagnostic := range diags {
		fmt.Fprintln(&text, diagnostic.Summary(), diagnostic.Detail())
	}
	assertRedacted(t, text.String())
	for _, fragment := range expected {
		if !strings.Contains(text.String(), fragment) {
			t.Errorf("Missing %q in diagnostic: %s", fragment, text.String())
		}
	}
}

func assertRedacted(t *testing.T, text string) {
	t.Helper()
	for _, forbidden := range []string{fixtureCredential, fixtureSecret, fixtureHash, "key_hash"} {
		if strings.Contains(text, forbidden) {
			t.Fatal("Secret data appeared in state or diagnostics")
		}
	}
}
