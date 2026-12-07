package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

type diagnosticRoute int

const (
	livenessRoute diagnosticRoute = iota
	readinessRoute
	oidcDiscoveryRoute
	publicSettingsRoute
	adminHealthRoute
)

// Liveness returns the composite health status from a successful /healthz
// probe. A successful probe means the process replied, regardless of health.
func (c *Client) Liveness(ctx context.Context) (string, error) {
	var body struct {
		Status string `json:"status"`
	}
	if _, err := c.getDiagnostic(ctx, livenessRoute, &body); err != nil {
		return "", err
	}
	if !healthStatus(body.Status) {
		return "", errors.New("the liveness response does not report a recognized health status")
	}
	return body.Status, nil
}

// Readiness is an instance's readiness result, independent of liveness.
type Readiness struct {
	Status   string
	Reason   string // Empty when ready; otherwise a fixed reason code.
	Degraded bool
}

// Readiness reads /readyz. A pinned Hub's 503 not_ready reply is a result, not a
// failed read. Other 503 responses do not establish readiness.
func (c *Client) Readiness(ctx context.Context) (Readiness, error) {
	var body struct {
		Status   string   `json:"status"`
		Reason   string   `json:"reason"`
		Degraded []string `json:"degraded"`
	}
	status, err := c.getDiagnostic(ctx, readinessRoute, &body)
	if err != nil {
		return Readiness{}, err
	}
	switch {
	case status == http.StatusOK && body.Status == "ready":
		return Readiness{Status: "ready", Degraded: len(body.Degraded) != 0}, nil
	case status == http.StatusServiceUnavailable && body.Status == "not_ready" && body.Reason != "":
		return Readiness{Status: "not_ready", Reason: readinessReason(body.Reason)}, nil
	default:
		return Readiness{}, errors.New("the readiness response does not match the Hub readiness contract")
	}
}

// OIDCDiscovery is a capability summary without issuer or key URLs.
type OIDCDiscovery struct {
	Available      bool
	RS256Supported bool
}

// OIDCDiscovery reads discovery metadata only. It never uses the advertised
// URLs or checks whether the Hub can issue or validate credentials.
func (c *Client) OIDCDiscovery(ctx context.Context) (OIDCDiscovery, error) {
	var body struct {
		SigningAlgorithms []string `json:"id_token_signing_alg_values_supported"`
	}
	status, err := c.getDiagnostic(ctx, oidcDiscoveryRoute, &body)
	if err != nil {
		return OIDCDiscovery{}, err
	}
	if status == http.StatusNotFound {
		return OIDCDiscovery{}, nil
	}
	if len(body.SigningAlgorithms) == 0 {
		return OIDCDiscovery{}, errors.New("the OIDC discovery response does not report signing algorithms")
	}
	return OIDCDiscovery{Available: true, RS256Supported: slices.Contains(body.SigningAlgorithms, "RS256")}, nil
}

// PublicSettings contains the Hub's allowlisted, public settings.
type PublicSettings struct {
	TelemetryEnabled          bool
	AutoExposePortsEnabled    bool
	AgentSecretsUserScopeOnly bool
}

// PublicSettings reads the public settings endpoint without credentials.
func (c *Client) PublicSettings(ctx context.Context) (PublicSettings, error) {
	var body struct {
		TelemetryEnabled          *bool `json:"telemetryEnabled"`
		AutoExposePortsEnabled    *bool `json:"autoExposePortsEnabled"`
		AgentSecretsUserScopeOnly *bool `json:"agentSecretsUserScopeOnly"`
	}
	if _, err := c.getDiagnostic(ctx, publicSettingsRoute, &body); err != nil {
		return PublicSettings{}, err
	}
	if body.TelemetryEnabled == nil || body.AutoExposePortsEnabled == nil || body.AgentSecretsUserScopeOnly == nil {
		return PublicSettings{}, errors.New("the public settings response is missing required settings")
	}
	return PublicSettings{
		TelemetryEnabled:          *body.TelemetryEnabled,
		AutoExposePortsEnabled:    *body.AutoExposePortsEnabled,
		AgentSecretsUserScopeOnly: *body.AgentSecretsUserScopeOnly,
	}, nil
}

// AdminHealth contains the combined summary and Hub fleet health statuses.
type AdminHealth struct {
	Status    string
	HubStatus string
}

// AdminHealth reads the protected summary using the configured Hub token.
func (c *Client) AdminHealth(ctx context.Context) (AdminHealth, error) {
	var body struct {
		Status string `json:"status"`
		Hub    struct {
			Status string `json:"status"`
		} `json:"hub"`
	}
	status, err := c.getDiagnostic(ctx, adminHealthRoute, &body)
	if err != nil {
		if status == http.StatusForbidden {
			return AdminHealth{}, fmt.Errorf("admin health requires hub.health.read: %w", err)
		}
		return AdminHealth{}, err
	}
	if !healthStatus(body.Status) || (!healthStatus(body.Hub.Status) && body.Hub.Status != "unknown") {
		return AdminHealth{}, errors.New("the admin health response does not report recognized health statuses")
	}
	return AdminHealth{Status: body.Status, HubStatus: body.Hub.Status}, nil
}

func healthStatus(status string) bool {
	return status == "healthy" || status == "degraded" || status == "unhealthy"
}

func readinessReason(reason string) string {
	switch reason {
	case "shutting down":
		return "shutting_down"
	case "database not available":
		return "database_unavailable"
	case "workspace storage not available":
		return "workspace_storage_unavailable"
	case "artifact store initializing":
		return "artifact_store_initializing"
	case "artifact store not available":
		return "artifact_store_unavailable"
	case "signing_issuance_closed", "signing_no_active_generation", "backup_unreadable":
		return reason
	default:
		return "unknown"
	}
}

// getDiagnostic only accepts named routes. It cannot send a body, add query
// parameters, or use a location supplied by the caller or Hub.
func (c *Client) getDiagnostic(ctx context.Context, route diagnosticRoute, result any) (int, error) {
	var segments []string
	var underAPI, useBearer bool
	switch route {
	case livenessRoute:
		segments = []string{"healthz"}
	case readinessRoute:
		segments = []string{"readyz"}
	case oidcDiscoveryRoute:
		segments = []string{".well-known", "openid-configuration"}
	case publicSettingsRoute:
		segments = []string{"settings", "public"}
		underAPI = true
	case adminHealthRoute:
		segments = []string{"admin", "health", "summary"}
		underAPI, useBearer = true, true
	default:
		return 0, errors.New("unsupported Hub diagnostic route")
	}
	base := c.base
	if !underAPI {
		const apiSuffix = "/api/v1"
		base.Path = strings.TrimSuffix(base.Path, apiSuffix)
		base.RawPath = strings.TrimSuffix(base.RawPath, apiSuffix)
	}
	target := appendSegments(base, segments)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return 0, errors.New("cannot construct Hub diagnostic request")
	}
	req.Header.Set("Accept", "application/json")
	if useBearer {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, requestError(http.MethodGet, err)
	}
	defer resp.Body.Close()

	status := resp.StatusCode
	if status == http.StatusOK || (route == readinessRoute && status == http.StatusServiceUnavailable) {
		return status, decodeJSONResponse(http.MethodGet, resp.Body, result)
	}
	if route == oidcDiscoveryRoute && status == http.StatusNotFound {
		return status, nil
	}
	return status, &APIError{Method: http.MethodGet, StatusCode: status, RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"))}
}
