// Package signedupload validates and sends the pinned Hub's GCS file uploads.
package signedupload

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	gcsHost = "storage.googleapis.com"
	date    = "20060102T150405Z"
	maxTTL  = 15 * time.Minute
)

var (
	bucketLabel    = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9_-]*[a-z0-9])?$`)
	signature      = regexp.MustCompile(`^[0-9a-f]{512,}$`)
	errInvalid     = errors.New("invalid signed GCS upload target")
	ErrExpired     = errors.New("signed GCS upload target expired")
	errCertificate = errors.New("TLS certificate verification failed")
	errExchange    = errors.New("could not complete the HTTPS exchange")
)

// Target contains a verified destination and never exposes its signed URL.
type Target struct {
	url     *url.URL
	expires time.Time
}

// LocalHeaders matches the headers set by the Hub's local upload URL rewrite.
func LocalHeaders(headers map[string]string) bool {
	for name, value := range headers {
		return len(headers) == 1 && strings.EqualFold(name, "Content-Type") && value == "application/octet-stream"
	}
	return false
}

// Validate checks the V4 URL shape and exact object key. GCS verifies the RSA
// signature. Both pinned Scion file signers use SignedURLExpiry and sign only
// the host (pkg/hub/{template_blobs,storage_helpers}.go at 8333e761).
func Validate(raw, bucket, object string, headers map[string]string, expires time.Time) (*Target, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != gcsHost || u.User != nil ||
		u.Opaque != "" || strings.Contains(raw, "#") || len(headers) != 0 ||
		!validBucket(bucket) || object == "" || object == "." || strings.HasPrefix(object, "/") ||
		path.Clean(object) != object || u.EscapedPath() != escapedPath("/"+bucket+"/"+object) {
		return nil, errInvalid
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(query) != 6 || query.Encode() != u.RawQuery || query.Get("X-Goog-Algorithm") != "GOOG4-RSA-SHA256" ||
		query.Get("X-Goog-SignedHeaders") != "host" {
		return nil, errInvalid
	}
	for _, values := range query {
		if len(values) != 1 || values[0] == "" {
			return nil, errInvalid
		}
	}
	stamp := query.Get("X-Goog-Date")
	signedAt, dateErr := time.Parse(date, stamp)
	ttl := query.Get("X-Goog-Expires")
	seconds, ttlErr := strconv.Atoi(ttl)
	account, scope, ok := strings.Cut(query.Get("X-Goog-Credential"), "/")
	sig := query.Get("X-Goog-Signature")
	now := time.Now()
	if dateErr != nil || signedAt.Format(date) != stamp || signedAt.After(now) ||
		ttlErr != nil || strconv.Itoa(seconds) != ttl || seconds < 1 || seconds > int(maxTTL/time.Second) ||
		!ok || account == "" || strings.ContainsAny(account, " \t\r\n\x00") ||
		scope != signedAt.Format("20060102")+"/auto/storage/goog4_request" ||
		len(sig)%2 != 0 || !signature.MatchString(sig) {
		return nil, errInvalid
	}
	signedExpiry := signedAt.Add(time.Duration(seconds) * time.Second)
	if expires.After(now.Add(maxTTL)) {
		return nil, errInvalid
	}
	if signedExpiry.Before(expires) {
		expires = signedExpiry
	}
	if !now.Before(expires) {
		return nil, ErrExpired
	}
	return &Target{url: u, expires: expires}, nil
}

func validBucket(bucket string) bool {
	if len(bucket) < 3 || len(bucket) > 222 || net.ParseIP(bucket) != nil {
		return false
	}
	for label := range strings.SplitSeq(bucket, ".") {
		if len(label) > 63 || !bucketLabel.MatchString(label) {
			return false
		}
	}
	return true
}

// The GCS V4 signer escapes each path component with QueryEscape and uses
// %20 for spaces (cloud.google.com/go/storage v1.59.1, pathEncodeV4).
func escapedPath(raw string) string {
	parts := strings.Split(raw, "/")
	for i, part := range parts {
		parts[i] = strings.ReplaceAll(url.QueryEscape(part), "+", "%20")
	}
	return strings.Join(parts, "/")
}

type Client struct {
	http *http.Client
}

// NewClient creates an isolated client. Fixtures can supply a loopback
// transport. Production uses a fresh direct TLS connection for each PUT.
func NewClient(transport http.RoundTripper) *Client {
	if transport == nil {
		protocols := new(http.Protocols)
		protocols.SetHTTP1(true)
		transport = &http.Transport{
			TLSClientConfig:    &tls.Config{MinVersion: tls.VersionTLS12},
			DisableCompression: true,
			DisableKeepAlives:  true,
			Protocols:          protocols,
		}
	}
	return &Client{http: &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// TransportCause classifies a failed HTTPS exchange without keeping the raw
// error, which may contain the URL, headers, or bytes of the request.
func TransportCause(err error) error {
	var certificate *tls.CertificateVerificationError
	var network net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		return context.DeadlineExceeded
	case errors.As(err, &certificate):
		return errCertificate
	default:
		return errExchange
	}
}

// Put sends the bytes once and reports only a status or a safe error.
func (c *Client) Put(ctx context.Context, target *Target, data []byte) (int, error) {
	if !time.Now().Before(target.expires) {
		return 0, ErrExpired
	}
	body := io.NopCloser(bytes.NewReader(data))
	if len(data) == 0 {
		body = http.NoBody
	}
	// Reuse the parsed destination. Do not provide GetBody for retries.
	destination := *target.url
	req := (&http.Request{
		Method:        http.MethodPut,
		URL:           &destination,
		Body:          body,
		ContentLength: int64(len(data)),
	}).WithContext(ctx)
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, TransportCause(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, nil
}
