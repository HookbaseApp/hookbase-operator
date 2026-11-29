package hookbase

import (
	"encoding/json"
	"fmt"
)

// Error is the base error type for all Hookbase SDK errors.
type Error struct {
	Message string
}

func (e *Error) Error() string {
	return e.Message
}

// ErrorDetails contains the structured validation details the API returns
// alongside an error message (top-level `details` field of the response body).
type ErrorDetails struct {
	FormErrors  []string            `json:"formErrors"`
	FieldErrors map[string][]string `json:"fieldErrors"`
	// Raw is the response's `details` value as sent. Most routes send the object above, but some
	// send a string (an invalid transform's compile error, for example), which only Raw carries.
	// Nil when the response had no details.
	Raw json.RawMessage `json:"-"`
}

// APIError is returned when the API responds with an error status code.
type APIError struct {
	Message string
	Status  int
	// Code is the body's code (CONNECTION_CONFLICT, PROVIDER_CREDENTIAL_INVALID ...), or
	// "unknown_error" when it has none.
	Code string
	// Reason is the body's reason, which some errors send to say more than Code does: a 409
	// RECONCILE_REFUSED from Sources.RunRecovery says pending, credential_invalid, disabled,
	// running or too_soon. Empty when the body has none.
	Reason    string
	RequestID string
	Details   *ErrorDetails
}

func (e *APIError) Error() string {
	if e.RequestID != "" {
		return fmt.Sprintf("hookbase: API error %d (%s): %s [request_id=%s]", e.Status, e.Code, e.Message, e.RequestID)
	}
	return fmt.Sprintf("hookbase: API error %d (%s): %s", e.Status, e.Code, e.Message)
}

// AuthenticationError is returned when the API key is invalid or missing (401).
type AuthenticationError struct {
	APIError
}

// Unwrap returns the embedded *APIError, so errors.As(err, &apiErr) matches it.
func (e *AuthenticationError) Unwrap() error { return &e.APIError }

// ForbiddenError is returned when access is denied (403).
type ForbiddenError struct {
	APIError
}

// Unwrap returns the embedded *APIError, so errors.As(err, &apiErr) matches it.
func (e *ForbiddenError) Unwrap() error { return &e.APIError }

// NotFoundError is returned when a resource is not found (404).
type NotFoundError struct {
	APIError
}

// Unwrap returns the embedded *APIError, so errors.As(err, &apiErr) matches it.
func (e *NotFoundError) Unwrap() error { return &e.APIError }

// ConflictError is returned when the request conflicts with the current state of a resource
// (409), for example a duplicate slug or name. It is never retried.
type ConflictError struct {
	APIError
}

// Unwrap returns the embedded *APIError, so errors.As(err, &apiErr) matches it.
func (e *ConflictError) Unwrap() error { return &e.APIError }

// ValidationError is returned when request validation fails (400/422).
type ValidationError struct {
	APIError
	ValidationErrors map[string][]string
}

// Unwrap returns the embedded *APIError, so errors.As(err, &apiErr) matches it.
func (e *ValidationError) Unwrap() error { return &e.APIError }

func (e *ValidationError) Error() string {
	base := e.APIError.Error()
	if len(e.ValidationErrors) > 0 {
		return fmt.Sprintf("%s (validation: %v)", base, e.ValidationErrors)
	}
	return base
}

// RateLimitError is returned when the rate limit is exceeded (429).
type RateLimitError struct {
	APIError
	RetryAfter int // seconds
}

// Unwrap returns the embedded *APIError, so errors.As(err, &apiErr) matches it.
func (e *RateLimitError) Unwrap() error { return &e.APIError }

// TimeoutError is returned when a request times out or its context is cancelled. Err is the
// underlying context error (context.DeadlineExceeded or context.Canceled), so
// errors.Is(err, context.Canceled) works.
type TimeoutError struct {
	Message string
	Err     error
}

// Unwrap returns the underlying context error.
func (e *TimeoutError) Unwrap() error { return e.Err }

func (e *TimeoutError) Error() string {
	return fmt.Sprintf("hookbase: request timed out: %s", e.Message)
}

// NetworkError is returned when a network-level error occurs.
type NetworkError struct {
	Message string
	Cause   error
}

func (e *NetworkError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("hookbase: network error: %s: %v", e.Message, e.Cause)
	}
	return fmt.Sprintf("hookbase: network error: %s", e.Message)
}

func (e *NetworkError) Unwrap() error {
	return e.Cause
}

// WebhookVerificationError is returned when webhook signature verification fails.
type WebhookVerificationError struct {
	Message string
}

func (e *WebhookVerificationError) Error() string {
	return fmt.Sprintf("hookbase: webhook verification failed: %s", e.Message)
}
