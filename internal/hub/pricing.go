package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"regexp"
	"strings"
	"time"
)

var pricingItemUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func pricingRoute(segments []string) (kind string, item bool) {
	if (len(segments) != 3 && len(segments) != 4) || segments[0] != "admin" || segments[1] != "pricing" {
		return "", false
	}
	if kind = segments[2]; kind != "aliases" && kind != "overrides" {
		return "", false
	}
	if len(segments) == 3 {
		return kind, false
	}
	if !pricingItemUUID.MatchString(segments[3]) || segments[3] == "00000000-0000-0000-0000-000000000000" {
		return "", false
	}
	return kind, true
}

func validPricingRevision(at time.Time) bool {
	return !at.IsZero() && at.UTC().Year() >= 1 && at.UTC().Year() <= 9999 && at.Nanosecond()%1000 == 0
}

func parsePricingETag(values []string) *time.Time {
	if len(values) != 1 {
		return nil
	}
	tag := values[0]
	if len(tag) < 3 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		return nil
	}
	value := tag[1 : len(tag)-1]
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || !validPricingRevision(at) || value != at.UTC().Format(time.RFC3339Nano) {
		return nil
	}
	return &at
}

// ScopeFingerprint binds the configured API namespace to the Hub ID from
// public liveness. It returns neither the Hub URL nor the raw ID.
func (c *Client) ScopeFingerprint(ctx context.Context) (string, error) {
	var body struct {
		HubID string `json:"hub_id"`
	}
	if _, err := c.getDiagnostic(ctx, livenessRoute, &body); err != nil {
		return "", err
	}
	if body.HubID == "" || len(body.HubID) > 256 || strings.TrimSpace(body.HubID) != body.HubID {
		return "", errors.New("Hub liveness did not report a valid Hub ID")
	}
	port := c.base.Port()
	if port == "" {
		port = "443"
	}
	authority := net.JoinHostPort(strings.ToLower(c.base.Hostname()), port)
	sum := sha256.Sum256([]byte("https://" + authority + c.base.EscapedPath() + "\x00" + body.HubID))
	return hex.EncodeToString(sum[:]), nil
}
