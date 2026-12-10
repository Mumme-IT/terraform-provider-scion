// Package hub provides an HTTPS and JSON client for the Scion Hub API.
package hub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	requestTimeout   = 30 * time.Second
	maxResponseBytes = 8 << 20
)

var (
	ErrInvalidEndpoint = errors.New("the Hub endpoint must be an absolute HTTPS URL with a valid path and no credentials, query, or fragment")
	ErrInvalidToken    = errors.New("a valid Hub Bearer token is required; supply the token without the Bearer prefix")
	bearerToken        = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)
	requestIDPattern   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	canonicalItemUUID  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// Client sends requests only to the configured Hub. It is safe for concurrent use.
type Client struct {
	base  url.URL
	token string
	http  *http.Client
}

// EndpointFingerprint binds persisted resource identity to the API base, without including credentials.
func (c *Client) EndpointFingerprint() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(c.base.String())))
}

// New creates a Hub client that verifies TLS certificates against system roots.
// It does not contact the Hub.
func New(endpoint, token string) (*Client, error) {
	return NewWithRootCAs(endpoint, token, nil)
}

// NewWithRootCAs creates a Hub client with an explicit trust store, for example
// the certificate authority of an HTTPS test fixture. It still verifies hostnames.
func NewWithRootCAs(endpoint, token string, roots *x509.CertPool) (*Client, error) {
	base, err := apiBase(endpoint)
	if err != nil {
		return nil, err
	}
	if !bearerToken.MatchString(token) {
		return nil, ErrInvalidToken
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
	// Avoid HTTP/2 stream retries, which can replay a bodyless write.
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	client := &http.Client{
		Transport: transport,
		Timeout:   requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &Client{base: base, token: token, http: client}, nil
}

// Endpoint returns the normalized API base URL without credentials.
func (c *Client) Endpoint() string {
	return c.base.String()
}

func apiBase(endpoint string) (url.URL, error) {
	base, err := url.Parse(endpoint)
	if err != nil || base.Scheme != "https" || base.Hostname() == "" || base.User != nil ||
		base.ForceQuery || base.RawQuery != "" || strings.Contains(endpoint, "#") {
		return url.URL{}, ErrInvalidEndpoint
	}

	var segments []string
	prefix := strings.TrimSuffix(strings.TrimPrefix(base.EscapedPath(), "/"), "/")
	if prefix != "" {
		for _, raw := range strings.Split(prefix, "/") {
			segment, err := url.PathUnescape(raw)
			if err != nil || !validSegment(segment) || strings.ContainsRune(segment, '/') {
				return url.URL{}, ErrInvalidEndpoint
			}
			segments = append(segments, segment)
		}
	}
	hasAPISuffix := false
	for i := 0; i+1 < len(segments); i++ {
		if segments[i] == "api" && segments[i+1] == "v1" {
			if i+2 != len(segments) {
				return url.URL{}, ErrInvalidEndpoint
			}
			hasAPISuffix = true
		}
	}
	if !hasAPISuffix {
		segments = append(segments, "api", "v1")
	}
	base.Path, base.RawPath = "", ""
	return appendSegments(*base, segments), nil
}

// Request identifies an API route using decoded, individual path segments.
// Use Query for URL parameters and a typed JSON DTO for Body. Never put secrets
// in Segments or Query. A nil Body sends no request body.
type Request struct {
	Method   string
	Segments []string
	Query    url.Values
	Body     any

	// PricingIfMatch is accepted only on individual pricing alias and override
	// PUT and DELETE requests. It must come from a verified pricing revision.
	PricingIfMatch *time.Time
	// EntitlementIfMatch is accepted only on an entitlement item PUT.
	// It must come from the verified revision in the planned prior state.
	EntitlementIfMatch *time.Time
}

// Response contains metadata that callers can use to interpret an API response.
type Response struct {
	StatusCode  int
	RequestID   string
	ETag        *int64     // Nil unless the Hub sends one quoted, canonical decimal revision.
	PricingETag *time.Time // Nil unless a pricing row response has one strong timestamp ETag.
}

// Do sends one Hub request. A non-nil result must point to a JSON decode target
// for a successful response. Callers must check endpoint-specific success codes.
func (c *Client) Do(ctx context.Context, request Request, result any) (Response, error) {
	switch request.Method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return Response{}, errors.New("unsupported Hub request method")
	}
	for _, segment := range request.Segments {
		if !validSegment(segment) {
			return Response{}, errors.New("invalid Hub API path segment")
		}
	}
	pricingKind, pricingItem := pricingRoute(request.Segments)
	quotaKind := quotaItemRoute(request.Segments)
	revision := request.PricingIfMatch
	if revision != nil {
		if !pricingItem || len(request.Query) != 0 ||
			(request.Method != http.MethodPut && request.Method != http.MethodDelete) ||
			!validTimestampRevision(*revision) {
			return Response{}, errors.New("a valid pricing timestamp precondition is only allowed on a pricing item PUT or DELETE")
		}
	}
	if at := request.EntitlementIfMatch; at != nil {
		if quotaKind != "entitlements" || request.Method != http.MethodPut || len(request.Query) != 0 ||
			!validTimestampRevision(*at) {
			return Response{}, errors.New("a valid entitlement timestamp precondition is only allowed on an entitlement item PUT")
		}
		revision = at
	}
	target := appendSegments(c.base, request.Segments)
	target.RawQuery = request.Query.Encode()

	var body io.Reader
	if request.Body != nil {
		data, err := json.Marshal(request.Body)
		if err != nil {
			return Response{}, errors.New("cannot encode Hub request as JSON")
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, request.Method, target.String(), body)
	if err != nil {
		return Response{}, errors.New("cannot construct Hub request")
	}
	req.GetBody = nil // Do not make a submitted JSON body replayable.
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	// Compression proxies can replace the Hub's strong revision ETag with a weak variant.
	req.Header.Set("Accept-Encoding", "identity")
	if revision != nil {
		req.Header.Set("If-Match", `"`+revision.UTC().Format(time.RFC3339Nano)+`"`)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return Response{}, requestError(request.Method, err)
	}
	defer resp.Body.Close()
	response := Response{
		StatusCode: resp.StatusCode,
		RequestID:  c.safeIdentifier(resp.Header.Get("X-Request-ID"), requestIDPattern),
		ETag:       parseETag(resp.Header.Values("ETag")),
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		apiError := c.apiError(request.Method, pricingKind, pricingItem, quotaKind, response, resp)
		response.RequestID = apiError.RequestID
		return response, apiError
	}
	if pricingItem || (pricingKind != "" && request.Method == http.MethodPost) {
		response.PricingETag = parsePricingETag(resp.Header.Values("ETag"))
	}
	if result == nil {
		return response, nil
	}
	return response, decodeJSONResponse(request.Method, resp.Body, result)
}

func decodeJSONResponse(method string, body io.Reader, result any) error {
	data, err := io.ReadAll(io.LimitReader(body, maxResponseBytes+1))
	if err != nil {
		return requestError(method, err)
	}
	if len(data) > maxResponseBytes {
		return errors.New("Hub JSON response exceeds 8 MiB")
	}
	if err := json.Unmarshal(data, result); err != nil {
		return errors.New("Hub returned an invalid or unexpected JSON response")
	}
	return nil
}

func quotaItemRoute(segments []string) string {
	if len(segments) == 3 && segments[0] == "admin" &&
		(segments[1] == "limits" || segments[1] == "entitlements") && validItemUUID(segments[2]) {
		return segments[1]
	}
	return ""
}

func validItemUUID(id string) bool {
	return canonicalItemUUID.MatchString(id) && id != "00000000-0000-0000-0000-000000000000"
}

func validTimestampRevision(at time.Time) bool {
	return !at.IsZero() && at.UTC().Year() >= 1 && at.UTC().Year() <= 9999 && at.Nanosecond()%1000 == 0
}

func validSegment(segment string) bool {
	if segment == "" || !utf8.ValidString(segment) || strings.ContainsRune(segment, '\\') {
		return false
	}
	for _, r := range segment {
		if r < ' ' || r == 0x7f {
			return false
		}
	}
	// Keep escaped slashes, but reject traversal even if a router decodes them
	// before checking for dot segments.
	for _, part := range strings.Split(segment, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

func appendSegments(base url.URL, segments []string) url.URL {
	escaped := base.EscapedPath()
	for _, segment := range segments {
		base.Path += "/" + segment
		escaped += "/" + url.PathEscape(segment)
	}
	base.RawPath = escaped
	return base
}

func parseETag(values []string) *int64 {
	if len(values) != 1 {
		return nil
	}
	tag := values[0]
	if len(tag) < 3 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		return nil
	}
	value := tag[1 : len(tag)-1]
	revision, err := strconv.ParseInt(value, 10, 64)
	if err != nil || revision < 0 || strconv.FormatInt(revision, 10) != value {
		return nil
	}
	return &revision
}

func (c *Client) safeIdentifier(value string, pattern *regexp.Regexp) string {
	if !pattern.MatchString(value) || strings.Contains(value, c.token) {
		return ""
	}
	return value
}

func requestError(method string, err error) error {
	var certificateError *tls.CertificateVerificationError
	var networkError net.Error
	switch {
	case errors.As(err, &certificateError):
		return fmt.Errorf("Hub %s request failed: TLS certificate verification failed; check the Hub hostname and trusted certificate authorities", method)
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("Hub %s request failed: %w", method, context.Canceled)
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &networkError) && networkError.Timeout():
		return fmt.Errorf("Hub %s request timed out: %w", method, context.DeadlineExceeded)
	default:
		return fmt.Errorf("Hub %s request failed: could not complete the HTTPS exchange", method)
	}
}
