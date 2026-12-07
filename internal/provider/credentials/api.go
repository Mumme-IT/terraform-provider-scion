// Package credentials manages scope-addressed Hub environment variables and secret metadata.
package credentials

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

const (
	envCollection    = "env"
	secretCollection = "secrets"
)

var (
	uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	unsafeKey   = regexp.MustCompile(`[^a-zA-Z0-9_-]`)
)

type address struct {
	scope   string
	scopeID string
	key     string
}

func (a address) id() string {
	if a.scope == "hub" {
		return "hub/" + url.PathEscape(a.key)
	}
	return a.scope + "/" + a.scopeID + "/" + url.PathEscape(a.key)
}

func importAddress(id string) (address, error) {
	parts := strings.Split(id, "/")
	var a address
	switch {
	case len(parts) == 2 && parts[0] == "hub":
		a.scope = "hub"
	case len(parts) == 3 && parts[0] != "hub":
		a.scope, a.scopeID = parts[0], parts[1]
	default:
		return a, errors.New("use hub/key or user|project|broker/UUID/key, with the key as one percent-encoded segment")
	}
	key, err := url.PathUnescape(parts[len(parts)-1])
	if err != nil {
		return a, errors.New("the key contains invalid percent encoding")
	}
	a.key = key
	return a, a.validate(true)
}

func (a address) validate(item bool) error {
	switch a.scope {
	case "hub":
		if a.scopeID != "" {
			return errors.New("omit scope_id for the hub scope")
		}
	case "user", "project", "broker":
		if !uuidPattern.MatchString(a.scopeID) {
			return errors.New("specify a canonical UUID in scope_id for the user, project, or broker")
		}
	default:
		return errors.New("scope must be hub, user, project, or broker")
	}
	if !item {
		return nil
	}
	if a.key == "" || !utf8.ValidString(a.key) || strings.ContainsRune(a.key, '\\') {
		return errors.New("specify a non-empty UTF-8 key without backslashes")
	}
	for _, r := range a.key {
		if r < ' ' || r == 0x7f {
			return errors.New("keys cannot contain control characters")
		}
	}
	for _, part := range strings.Split(a.key, "/") {
		if part == "" || part == "." || part == ".." {
			return errors.New("keys cannot contain empty or dot path components")
		}
	}
	if a.flat() && strings.ContainsRune(a.key, '/') {
		return errors.New("the Hub and user item handlers truncate keys containing a slash")
	}
	// Match reserved integration namespaces, including the Hub's sanitized forms.
	key := strings.ToLower(unsafeKey.ReplaceAllString(strings.TrimSpace(a.key), "-"))
	if reservedEnvTarget(a.key) ||
		strings.HasPrefix(strings.ReplaceAll(key, "_", "-"), "systemone-instance-") ||
		strings.HasPrefix(key, "jira-asa-") || strings.HasPrefix(key, "webhook_endpoint-") ||
		key == "scion-telemetry-gcp-credentials" {
		return errors.New("the key is reserved for Scion or an integration")
	}
	return nil
}

func reservedEnvTarget(target string) bool {
	name := strings.ToUpper(target)
	return strings.HasPrefix(name, "SCION_") || strings.HasPrefix(name, "GCE_METADATA_")
}

func (a address) flat() bool { return a.scope == "hub" || a.scope == "user" }

func (a address) remoteScope() string {
	if a.scope == "broker" {
		return "runtime_broker"
	}
	return a.scope
}

func (a address) request(method, collection string, item bool) hub.Request {
	req := hub.Request{Method: method}
	switch a.scope {
	case "project":
		req.Segments = []string{"projects", a.scopeID, collection}
	case "broker":
		req.Segments = []string{"runtime-brokers", a.scopeID, collection}
	default:
		req.Segments = []string{collection}
		if method != http.MethodPut {
			req.Query = url.Values{"scope": {a.scope}}
			if !item && a.key != "" {
				req.Query.Set("key", a.key)
			}
		}
	}
	if item {
		req.Segments = append(req.Segments, a.key)
	}
	return req
}

type remoteItem struct {
	ID            string    `json:"id"`
	Key           string    `json:"key"`
	Scope         string    `json:"scope"`
	ScopeID       string    `json:"scopeId"`
	Description   string    `json:"description"`
	InjectionMode string    `json:"injectionMode"`
	AllowProgeny  bool      `json:"allowProgeny"`
	Updated       time.Time `json:"updated"`

	Value     *string `json:"value"`
	Sensitive bool    `json:"sensitive"`
	Secret    bool    `json:"secret"`

	Type      string          `json:"type"`
	Target    string          `json:"target"`
	Version   *int64          `json:"version"`
	SecretRef string          `json:"secretRef"`
	Error     json.RawMessage `json:"error"`
}

func (item remoteItem) validIdentity(a address, scopeID string) bool {
	return item.Key == a.key && item.Scope == a.remoteScope() && item.ScopeID == scopeID &&
		uuidPattern.MatchString(item.ID) && !reportsError(item.Error)
}

func reportsError(raw json.RawMessage) bool { return len(raw) != 0 && string(raw) != "null" }

type listResponse struct {
	EnvVars    json.RawMessage `json:"envVars"`
	Secrets    json.RawMessage `json:"secrets"`
	Scope      string          `json:"scope"`
	ScopeID    string          `json:"scopeId"`
	NextCursor string          `json:"nextCursor"`
	Truncated  bool            `json:"truncated"`
	Error      json.RawMessage `json:"error"`
	Items      []remoteItem    `json:"-"`
}

func list(ctx context.Context, client *hub.Client, a address, collection string) (listResponse, error) {
	var result listResponse
	response, err := client.Do(ctx, a.request(http.MethodGet, collection, false), &result)
	if err != nil || response.StatusCode != http.StatusOK {
		return result, errors.New(RequestFailure(response.StatusCode, err))
	}
	raw := result.EnvVars
	if collection == secretCollection {
		raw = result.Secrets
	}
	if result.Scope != a.remoteScope() || result.ScopeID == "" || (a.scopeID != "" && result.ScopeID != a.scopeID) ||
		result.NextCursor != "" || result.Truncated || reportsError(result.Error) ||
		json.Unmarshal(raw, &result.Items) != nil || (collection == secretCollection && result.Items == nil) {
		return result, errors.New("the Hub did not return a complete list for the specified scope")
	}
	return result, nil
}

func readItem(ctx context.Context, client *hub.Client, a address, collection string) (*remoteItem, error) {
	var result remoteItem
	response, err := client.Do(ctx, a.request(http.MethodGet, collection, true), &result)
	var apiError *hub.APIError
	if errors.As(err, &apiError) && apiError.ResourceNotFound {
		return nil, nil
	}
	if err != nil || response.StatusCode != http.StatusOK {
		return nil, errors.New(RequestFailure(response.StatusCode, err))
	}
	return &result, nil
}

func principal(ctx context.Context, client *hub.Client, a address, write bool) (string, error) {
	var result struct {
		ID   string `json:"id"`
		Kind string `json:"principalKind"`
		Cred string `json:"credentialKind"`
	}
	response, err := client.Do(ctx, hub.Request{Method: http.MethodGet, Segments: []string{"auth", "me"}}, &result)
	if err != nil || response.StatusCode != http.StatusOK {
		return "", errors.New(RequestFailure(response.StatusCode, err))
	}
	if !uuidPattern.MatchString(result.ID) || (result.Kind != "user" && result.Kind != "dev") {
		return "", errors.New("a local Hub user identity is required")
	}
	if result.Cred != "dev" && result.Cred != "interactive" &&
		(result.Cred != "uat" || a.flat() || (write && a.scope == "broker")) {
		return "", errors.New("this operation requires an interactive Hub credential")
	}
	if a.scope == "user" && a.scopeID != result.ID {
		return "", errors.New("the authenticated user does not match scope_id")
	}
	return result.ID, nil
}
