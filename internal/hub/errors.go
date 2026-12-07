package hub

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"time"
)

var errorCodePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// APIError reports a non-2xx Hub response without exposing response bodies,
// request URLs, or headers other than validated identifiers and Retry-After.
type APIError struct {
	Method     string
	StatusCode int
	Code       string
	RequestID  string
	RetryAfter *time.Duration // Nil when the header is absent or invalid.
}

func (e *APIError) Error() string {
	message := fmt.Sprintf("Hub %s request failed: HTTP %d", e.Method, e.StatusCode)
	if e.Code != "" {
		message += " (" + e.Code + ")"
	}
	switch {
	case e.StatusCode >= 300 && e.StatusCode < 400:
		message += ": redirect refused"
	case e.StatusCode == http.StatusUnauthorized:
		message += ": check the Hub Bearer token"
	case e.StatusCode == http.StatusForbidden:
		message += ": check permissions for this operation in the target scope"
	}
	if e.RetryAfter != nil {
		message += "; retry after " + e.RetryAfter.String()
	}
	if e.RequestID != "" {
		message += "; request ID " + e.RequestID
	}
	return message
}

func (c *Client) apiError(method string, response Response, resp *http.Response) *APIError {
	apiError := &APIError{
		Method:     method,
		StatusCode: response.StatusCode,
		RequestID:  response.RequestID,
		RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
	}
	if resp.StatusCode < 400 {
		return apiError
	}
	const maxErrorBytes = 64 << 10
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes+1))
	if err != nil || len(data) > maxErrorBytes {
		return apiError
	}

	// Hub messages and details can contain request values or upstream text.
	// Decode only machine-readable fields, and never keep the raw response.
	var envelope struct {
		Error struct {
			Code      string `json:"code"`
			RequestID string `json:"requestId"`
		} `json:"error"`
	}
	if json.Unmarshal(data, &envelope) == nil {
		apiError.Code = c.safeIdentifier(envelope.Error.Code, errorCodePattern)
		if apiError.RequestID == "" {
			apiError.RequestID = c.safeIdentifier(envelope.Error.RequestID, requestIDPattern)
		}
	}
	return apiError
}

func parseRetryAfter(value string) *time.Duration {
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil && seconds <= uint64(math.MaxInt64/int64(time.Second)) {
		delay := time.Duration(seconds) * time.Second
		return &delay
	}
	if then, err := http.ParseTime(value); err == nil {
		delay := max(time.Until(then), 0)
		return &delay
	}
	return nil
}
