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

	// TriggerNotFound matches the pinned Hub's 404 error signature for a trigger.
	// It is not proof of absence without a trigger item GET in a verified scope.
	TriggerNotFound bool
	// WebhookEndpointNotFound matches the webhook item error. The Hub also uses
	// it to hide endpoints from agent callers, so it alone cannot confirm absence.
	WebhookEndpointNotFound bool
	// ResourceNotFound matches the generic pinned store error, excluding route and parent errors.
	// Callers must still establish that their handler does not mask the item's absence.
	ResourceNotFound bool
	// ScheduleNotFound matches the schedule item error for non-agent callers.
	// Confirm the caller and project independently before treating it as absence.
	ScheduleNotFound bool
	// PricingItemNotFound matches the exact pinned error for the requested
	// pricing item kind on GET. Callers must also verify the Hub and user.
	PricingItemNotFound bool
	// QuotaItemNotFound matches the exact pinned error for the requested
	// quota item kind. Callers must verify scope and confirm absence on GET.
	QuotaItemNotFound bool

	triggerLimitHint string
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
	if e.triggerLimitHint != "" {
		message += ": " + e.triggerLimitHint
	}
	if e.RetryAfter != nil {
		message += "; retry after " + e.RetryAfter.String()
	}
	if e.RequestID != "" {
		message += "; request ID " + e.RequestID
	}
	return message
}

func (c *Client) apiError(method, pricingKind string, pricingItem bool, quotaKind string, response Response, resp *http.Response) *APIError {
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

	// Use the message only for exact classification. Hub messages and details
	// may carry request values or upstream text, so never expose them.
	var envelope struct {
		Error struct {
			Code      string          `json:"code"`
			Message   json.RawMessage `json:"message"`
			RequestID string          `json:"requestId"`
		} `json:"error"`
	}
	if json.Unmarshal(data, &envelope) == nil {
		apiError.Code = c.safeIdentifier(envelope.Error.Code, errorCodePattern)
		if apiError.RequestID == "" {
			apiError.RequestID = c.safeIdentifier(envelope.Error.RequestID, requestIDPattern)
		}
		var message string
		if json.Unmarshal(envelope.Error.Message, &message) == nil {
			switch {
			case resp.StatusCode == http.StatusNotFound && envelope.Error.Code == "not_found":
				apiError.TriggerNotFound = message == "Trigger not found"
				apiError.WebhookEndpointNotFound = message == "webhook endpoint not found"
				apiError.ResourceNotFound = message == "Resource not found"
				apiError.ScheduleNotFound = message == "Schedule not found"
				apiError.PricingItemNotFound = method == http.MethodGet && pricingItem &&
					((pricingKind == "aliases" && message == "Pricing Alias not found") ||
						(pricingKind == "overrides" && message == "Pricing Override not found"))
				apiError.QuotaItemNotFound = (method == http.MethodGet || method == http.MethodDelete) &&
					((quotaKind == "limits" && message == "Limit Definition not found") ||
						(quotaKind == "entitlements" && message == "Entitlement Binding not found"))
			case resp.StatusCode == http.StatusConflict && envelope.Error.Code == "limit_exceeded":
				switch message {
				case "project has reached the maximum of 200 triggers":
					apiError.triggerLimitHint = "limit of 200 triggers per project reached"
				case "GitHub trigger source has reached the maximum of 50 active triggers",
					"webhook endpoint has reached the maximum of 50 active triggers":
					apiError.triggerLimitHint = "limit of 50 active triggers per source reached"
				}
			}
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
