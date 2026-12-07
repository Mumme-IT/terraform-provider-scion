package systemone

import (
	"context"
	"errors"
	"math"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	ownedKey    = "owned_api_key"
	namedSecret = "secret_ref"
	googleADC   = "google_access_token"
	apiKeyKind  = "api_key"
	scopePrefix = "https://www.googleapis.com/auth/"
)

var (
	secretNamePattern   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	quotaProjectPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
)

type instanceModel struct {
	ID             types.String  `tfsdk:"id"`
	Caller         types.String  `tfsdk:"caller"`
	Name           types.String  `tfsdk:"name"`
	Adapter        types.String  `tfsdk:"adapter"`
	Model          types.String  `tfsdk:"model"`
	Endpoint       types.String  `tfsdk:"endpoint"`
	Location       types.String  `tfsdk:"location"`
	Enabled        types.Bool    `tfsdk:"enabled"`
	AuthMode       types.String  `tfsdk:"auth_mode"`
	APIKey         types.String  `tfsdk:"api_key_wo"`
	APIKeyVersion  types.Int64   `tfsdk:"api_key_wo_version"`
	SecretName     types.String  `tfsdk:"secret_name"`
	SecretScope    types.String  `tfsdk:"secret_scope"`
	Scopes         types.List    `tfsdk:"scopes"`
	QuotaProject   types.String  `tfsdk:"quota_project"`
	MaxInFlight    types.Int64   `tfsdk:"max_in_flight"`
	RatePerSec     types.Float64 `tfsdk:"rate_per_sec"`
	MaxInputTokens types.Int64   `tfsdk:"max_input_tokens"`
	CallTimeout    types.String  `tfsdk:"call_timeout"`
}

type instanceConfig struct {
	Adapter  string            `json:"adapter"`
	Model    string            `json:"model,omitempty"`
	Endpoint string            `json:"endpoint,omitempty"`
	Location string            `json:"location,omitempty"`
	Enabled  *bool             `json:"enabled"`
	Options  map[string]string `json:"options,omitempty"`
	Limits   instanceLimits    `json:"limits,omitempty"`
}

type createInstance struct {
	instanceConfig
	Name   string     `json:"name"`
	Auth   authConfig `json:"auth"`
	APIKey string     `json:"apiKey,omitempty"`
}

type instanceDTO struct {
	instanceIdentity
	instanceConfig
	Auth struct {
		authConfig
		SecretName string `json:"secretName"`
		HeaderName string `json:"headerName"`
		Audience   string `json:"audience"`
	} `json:"auth"`
	AllowPrivateNetwork bool      `json:"allowPrivateNetwork"`
	Error               *struct{} `json:"error"`
}

type authConfig struct {
	Kind      string     `json:"kind"`
	SecretRef *secretRef `json:"secretRef,omitempty"`
	Scopes    []string   `json:"scopes,omitempty"`
}

type secretRef struct {
	Name  string `json:"name"`
	Scope string `json:"scope,omitempty"`
}

type instanceLimits struct {
	MaxInFlight    int64   `json:"maxInFlight,omitempty"`
	RatePerSec     float64 `json:"ratePerSec,omitempty"`
	MaxInputTokens int64   `json:"maxInputTokens,omitempty"`
	CallTimeout    string  `json:"callTimeout,omitempty"`
}

func validEndpoint(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil &&
		!u.ForceQuery && u.RawQuery == "" && !strings.Contains(s, "#")
}

// normalizedEndpoint preserves custom owned-key paths. Named and ADC endpoints
// also normalize the host and default port before comparison to the catalogue.
func normalizedEndpoint(raw string, pinned bool) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if pinned {
		u.Host = strings.TrimSuffix(strings.ToLower(u.Host), ":443")
	}
	if u.EscapedPath() == "/" || !pinned && u.Path == "/" {
		u.Path, u.RawPath = "", ""
	}
	return u.String()
}

func validLabel(s string) bool {
	return len(s) <= 128 && strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) == -1
}

func validSecretScope(s string) bool {
	return s == "hub" || s == "project" || s == "project_or_hub"
}

func validScopes(scopes []string) bool {
	if len(scopes) == 0 || len(scopes) > 16 {
		return false
	}
	seen := map[string]bool{}
	for _, scope := range scopes {
		if !strings.HasPrefix(scope, scopePrefix) || len(scope) <= len(scopePrefix) ||
			len(scope) > 256 || seen[scope] ||
			strings.IndexFunc(scope, func(r rune) bool { return r < '!' || r > '~' || r == '?' || r == '#' }) != -1 {
			return false
		}
		seen[scope] = true
	}
	return true
}

func validAPIKey(key string) bool {
	return len(key) <= 8192 && strings.TrimSpace(key) != "" &&
		strings.IndexFunc(key, func(r rune) bool { return r < ' ' || r == 0x7f }) == -1
}

func (l instanceLimits) valid() bool {
	if l.MaxInFlight < 0 || l.MaxInputTokens < 0 || math.IsNaN(l.RatePerSec) || math.IsInf(l.RatePerSec, 0) ||
		l.RatePerSec != 0 && l.RatePerSec < 1e-6 {
		return false
	}
	if l.CallTimeout == "" {
		return true
	}
	duration, err := time.ParseDuration(l.CallTimeout)
	return err == nil && duration > 0 && duration <= 30*time.Second
}

func (m instanceModel) request(ctx context.Context, key types.String, requireKey bool, diags *diag.Diagnostics) (createInstance, error) {
	enabled := m.Enabled.ValueBool()
	req := createInstance{
		Name: m.Name.ValueString(), APIKey: key.ValueString(),
		instanceConfig: instanceConfig{
			Adapter: m.Adapter.ValueString(), Model: m.Model.ValueString(),
			Endpoint: m.Endpoint.ValueString(), Location: m.Location.ValueString(), Enabled: &enabled,
			Limits: instanceLimits{
				MaxInFlight: m.MaxInFlight.ValueInt64(), RatePerSec: m.RatePerSec.ValueFloat64(),
				MaxInputTokens: m.MaxInputTokens.ValueInt64(), CallTimeout: m.CallTimeout.ValueString(),
			},
		},
	}
	if !validName(req.Name) || req.Adapter == "" || !validLabel(req.Adapter) || !validLabel(req.Model) ||
		!validLabel(req.Location) || m.Enabled.IsUnknown() || !req.Limits.valid() ||
		(!m.Endpoint.IsNull() && !m.Endpoint.IsUnknown() && !validEndpoint(req.Endpoint)) {
		return createInstance{}, errors.New("specify valid instance fields, an HTTPS endpoint without credentials, query, or fragment, and valid limits")
	}
	req.Endpoint = normalizedEndpoint(req.Endpoint, m.AuthMode.ValueString() != ownedKey)
	if m.AuthMode.ValueString() != ownedKey && (!key.IsNull() || !m.APIKeyVersion.IsNull()) {
		return createInstance{}, errors.New("api_key_wo and api_key_wo_version are only supported with owned_api_key")
	}
	if m.AuthMode.ValueString() != namedSecret && (!m.SecretName.IsNull() || !m.SecretScope.IsNull()) {
		return createInstance{}, errors.New("secret_name and secret_scope are only supported with secret_ref")
	}
	if m.AuthMode.ValueString() != googleADC && (!m.Scopes.IsNull() || !m.QuotaProject.IsNull()) {
		return createInstance{}, errors.New("scopes and quota_project are only supported with google_access_token")
	}
	switch m.AuthMode.ValueString() {
	case ownedKey:
		req.Auth.Kind = apiKeyKind
		if (requireKey || !key.IsNull()) && (!validAPIKey(req.APIKey) || m.APIKeyVersion.ValueInt64() <= 0) {
			return createInstance{}, errors.New("creating an owned_api_key instance requires api_key_wo and a positive api_key_wo_version")
		}
	case namedSecret:
		req.Auth.Kind = apiKeyKind
		req.Auth.SecretRef = &secretRef{Name: m.SecretName.ValueString(), Scope: m.SecretScope.ValueString()}
		if req.Auth.SecretRef.Name != "" && !secretNamePattern.MatchString(req.Auth.SecretRef.Name) ||
			req.Auth.SecretRef.Scope != "" && !validSecretScope(req.Auth.SecretRef.Scope) {
			return createInstance{}, errors.New("specify a permitted named secret and scope, or use the adapter defaults")
		}
	case googleADC:
		req.Auth.Kind = googleADC
		diags.Append(m.Scopes.ElementsAs(ctx, &req.Auth.Scopes, false)...)
		if !validScopes(req.Auth.Scopes) {
			return createInstance{}, errors.New("specify 1–16 distinct Google OAuth scope URLs without query strings or fragments")
		}
		if !m.QuotaProject.IsNull() {
			if !quotaProjectPattern.MatchString(m.QuotaProject.ValueString()) {
				return createInstance{}, errors.New("quota_project must be a GCP project ID")
			}
			req.Options = map[string]string{"quota_project": m.QuotaProject.ValueString()}
		}
	default:
		return createInstance{}, errors.New("auth_mode must be owned_api_key, secret_ref, or google_access_token")
	}
	return req, nil
}

func (i instanceDTO) toState(prior instanceModel, caller string) (instanceModel, error) {
	unsupported := errors.New("the instance has an incomplete or unsupported configuration; its state was not changed")
	if i.Error != nil || i.Enabled == nil || i.Adapter == "" || !validLabel(i.Adapter) ||
		!validEndpoint(i.Endpoint) || !validLabel(i.Model) || !validLabel(i.Location) ||
		i.AllowPrivateNetwork || i.Auth.HeaderName != "" || i.Auth.Audience != "" || !i.Limits.valid() {
		return instanceModel{}, unsupported
	}
	state := instanceModel{
		ID: types.StringValue(i.ID), Caller: types.StringValue(caller), Name: types.StringValue(i.Name),
		Adapter: types.StringValue(i.Adapter), Model: readString(i.Model, prior.Model), Endpoint: types.StringValue(i.Endpoint),
		Location: readString(i.Location, prior.Location), Enabled: types.BoolValue(*i.Enabled),
		Scopes: types.ListNull(types.StringType), MaxInFlight: readInt(i.Limits.MaxInFlight, prior.MaxInFlight),
		MaxInputTokens: readInt(i.Limits.MaxInputTokens, prior.MaxInputTokens),
		RatePerSec:     readFloat(i.Limits.RatePerSec, prior.RatePerSec),
		CallTimeout:    readString(i.Limits.CallTimeout, prior.CallTimeout),
	}
	// Preserve the configured spelling for equivalent values normalized by Hub.
	if normalizedEndpoint(prior.Endpoint.ValueString(), i.Auth.SecretName == "") == i.Endpoint && validEndpoint(prior.Endpoint.ValueString()) {
		state.Endpoint = prior.Endpoint
	}
	before, beforeErr := time.ParseDuration(prior.CallTimeout.ValueString())
	after, afterErr := time.ParseDuration(i.Limits.CallTimeout)
	if beforeErr == nil && afterErr == nil && before == after {
		state.CallTimeout = prior.CallTimeout
	}
	switch {
	case i.Auth.Kind == apiKeyKind && i.Auth.SecretName == "systemone.instance."+i.ID &&
		i.Auth.SecretRef == nil && len(i.Auth.Scopes) == 0:
		state.AuthMode = types.StringValue(ownedKey)
		state.APIKeyVersion = prior.APIKeyVersion
	case i.Auth.Kind == apiKeyKind && i.Auth.SecretName == "" && i.Auth.SecretRef != nil && len(i.Auth.Scopes) == 0:
		if !secretNamePattern.MatchString(i.Auth.SecretRef.Name) || !validSecretScope(i.Auth.SecretRef.Scope) {
			return instanceModel{}, unsupported
		}
		state.AuthMode = types.StringValue(namedSecret)
		state.SecretName = types.StringValue(i.Auth.SecretRef.Name)
		state.SecretScope = types.StringValue(i.Auth.SecretRef.Scope)
	case i.Auth.Kind == googleADC && i.Auth.SecretName == "" && i.Auth.SecretRef == nil && validScopes(i.Auth.Scopes):
		state.AuthMode = types.StringValue(googleADC)
		values := make([]attr.Value, len(i.Auth.Scopes))
		for n, scope := range i.Auth.Scopes {
			values[n] = types.StringValue(scope)
		}
		state.Scopes = types.ListValueMust(types.StringType, values)
	default:
		return instanceModel{}, unsupported
	}
	for key, value := range i.Options {
		if key != "quota_project" || i.Auth.Kind != googleADC || !quotaProjectPattern.MatchString(value) {
			return instanceModel{}, unsupported
		}
		state.QuotaProject = types.StringValue(value)
	}
	return state, nil
}

func readString(value string, prior types.String) types.String {
	if value == "" && (prior.IsNull() || prior.IsUnknown()) {
		return types.StringNull()
	}
	return types.StringValue(value)
}

func readInt(value int64, prior types.Int64) types.Int64 {
	if value == 0 && prior.IsNull() {
		return types.Int64Null()
	}
	return types.Int64Value(value)
}

func readFloat(value float64, prior types.Float64) types.Float64 {
	if value == 0 && prior.IsNull() {
		return types.Float64Null()
	}
	return types.Float64Value(value)
}

func (m instanceModel) immutableValues() map[string]attr.Value {
	return map[string]attr.Value{
		"name": m.Name, "adapter": m.Adapter, "model": m.Model, "location": m.Location,
		"endpoint": m.Endpoint, "enabled": m.Enabled, "auth_mode": m.AuthMode,
		"api_key_wo_version": m.APIKeyVersion, "secret_name": m.SecretName, "secret_scope": m.SecretScope,
		"scopes": m.Scopes, "quota_project": m.QuotaProject, "max_in_flight": m.MaxInFlight,
		"rate_per_sec": m.RatePerSec, "max_input_tokens": m.MaxInputTokens, "call_timeout": m.CallTimeout,
	}
}
