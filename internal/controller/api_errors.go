package controller

import (
	"errors"
	"time"

	hookbasesdk "github.com/HookbaseApp/hookbase-go"
)

const (
	// apiErrorRequeue is the wait after an API call that failed in a way that may pass if tried
	// again (a 5xx, a timeout, a network error).
	apiErrorRequeue = 30 * time.Second
	// apiRejectedRequeue is the wait after Hookbase refuses a request outright (400, 403, 409 or
	// 422): the same request gets the same answer, so it isn't sent again sooner. A change to the
	// resource reconciles it at once.
	apiRejectedRequeue = 5 * time.Minute
)

// apiFailure describes a failed API call for a condition message and picks the requeue: the
// Retry-After of a 429, apiRejectedRequeue for a request Hookbase refused (400, 403, 409, 422),
// apiErrorRequeue otherwise.
//
// The message is the error's text without the request ID, which differs on every call. The
// WebhookSource, WebhookDestination and WebhookRoute controllers reconcile again on any change to
// their resource, status included, so a condition message that changed on every attempt would
// write status each time and retry at once, without the requeue's pause. Logs keep the ID.
func apiFailure(err error) (string, time.Duration) {
	return stableErrorMessage(err), apiFailureRequeue(err)
}

// stableErrorMessage is err's text with an API error's request ID left out.
func stableErrorMessage(err error) string {
	var validation *hookbasesdk.ValidationError
	if errors.As(err, &validation) {
		v := *validation
		v.RequestID = ""
		return v.Error()
	}
	var apiErr *hookbasesdk.APIError
	if errors.As(err, &apiErr) {
		a := *apiErr
		a.RequestID = ""
		return a.Error()
	}
	return err.Error()
}

func apiFailureRequeue(err error) time.Duration {
	var (
		rateLimited *hookbasesdk.RateLimitError
		validation  *hookbasesdk.ValidationError
		forbidden   *hookbasesdk.ForbiddenError
		conflict    *hookbasesdk.ConflictError
	)
	switch {
	case errors.As(err, &rateLimited):
		return retryAfter(rateLimited)
	case errors.As(err, &validation), errors.As(err, &forbidden), errors.As(err, &conflict):
		return apiRejectedRequeue
	}
	return apiErrorRequeue
}

// apiErrorCode is the API's error code (ROUTE_PURPOSE_CONFLICT, SAMPLE_RATE_NOT_ALLOWED, ...), or
// "" when err isn't an API error.
func apiErrorCode(err error) string {
	var apiErr *hookbasesdk.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Code
	}
	return ""
}
