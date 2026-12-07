package hub

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

var (
	fileUploadUUID    = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	fileUploadVersion = regexp.MustCompile(`^v?(0|[1-9][0-9]*)(\.(0|[1-9][0-9]*)){0,2}(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)
)

// PutFile stages bytes on a pinned file route on the configured Hub.
// Segments are decoded path components. The caller must verify the draft or
// staging receipt. The response exposes only the HTTP status.
func (c *Client) PutFile(ctx context.Context, segments []string, query url.Values, data []byte) (Response, error) {
	if len(segments) < 4 || !fileUploadUUID.MatchString(segments[1]) || segments[2] != "files" {
		return Response{}, errors.New("invalid Hub file upload route")
	}
	for _, segment := range segments[3:] {
		if !validSegment(segment) || strings.ContainsRune(segment, '/') {
			return Response{}, errors.New("invalid Hub file upload path")
		}
	}

	var key string
	var validValue *regexp.Regexp
	switch segments[0] {
	case "skills":
		key, validValue = "version", fileUploadVersion
	case "templates", "harness-configs":
		key, validValue = "uploadId", fileUploadUUID
	default:
		return Response{}, errors.New("invalid Hub file upload collection")
	}
	values := query[key]
	if len(query) != 1 || len(values) != 1 || !validValue.MatchString(values[0]) {
		return Response{}, errors.New("invalid Hub file upload query")
	}

	target := appendSegments(c.base, segments)
	target.RawQuery = query.Encode()
	// A non-rewindable reader prevents a transport replay, including for
	// an empty file. Do not supply an idempotency key.
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target.String(), io.NopCloser(bytes.NewReader(data)))
	if err != nil {
		return Response{}, errors.New("cannot construct Hub file upload request")
	}
	req.ContentLength = int64(len(data))
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.http.Do(req)
	if err != nil {
		return Response{}, requestError(http.MethodPut, err)
	}
	defer resp.Body.Close()
	result := Response{StatusCode: resp.StatusCode}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Do not decode upload errors: the Hub may echo data or the query.
		return result, &APIError{Method: http.MethodPut, StatusCode: resp.StatusCode}
	}
	return result, nil
}
