package modelgateway

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"
)

type ErrorClass string

const (
	ErrorBadRequest          ErrorClass = "bad_request"
	ErrorAuth                ErrorClass = "auth"
	ErrorRateLimited         ErrorClass = "rate_limited"
	ErrorUpstreamHTTP        ErrorClass = "upstream_http"
	ErrorUpstreamUnreachable ErrorClass = "upstream_unreachable"
	ErrorUpstreamStream      ErrorClass = "upstream_stream"
	ErrorLoopDetected        ErrorClass = "loop_detected"
	ErrorClientAborted       ErrorClass = "client_aborted"
	ErrorUnsupported         ErrorClass = "unsupported"
	ErrorInternal            ErrorClass = "internal"
	ErrorReplayUnmatched     ErrorClass = "replay_unmatched"

	ErrorManagementNotConfigured ErrorClass = "management_not_configured"
	ErrorManagementForbidden     ErrorClass = "management_forbidden"
	ErrorIsolationRequired       ErrorClass = "isolation_required"
	ErrorBackendPrecondition     ErrorClass = "backend_precondition"
)

func (c ErrorClass) Retryable() bool {
	switch c {
	case ErrorAuth, ErrorRateLimited, ErrorUpstreamHTTP, ErrorUpstreamUnreachable:
		return true
	}
	return false
}

type Error struct {
	Class          ErrorClass
	StatusCode     int
	RetryAfter     time.Duration
	ModelScoped    bool
	QuotaExhausted bool
	SlowStart      bool
	TokenExpired   bool
	TokenRevoked   bool
	Restricted     bool
	Detail         string
	cause          error
}

func (e *Error) Error() string {
	if e.StatusCode != 0 {
		return "model gateway: " + string(e.Class) + " (upstream status " + strconv.Itoa(e.StatusCode) + ")"
	}
	return "model gateway: " + string(e.Class)
}

func (e *Error) Unwrap() error { return e.cause }

func NewError(class ErrorClass, statusCode int, cause error) *Error {
	return &Error{Class: class, StatusCode: statusCode, cause: cause}
}

var ErrUnsupported = &Error{Class: ErrorUnsupported}

func ClassifyStatus(status int) ErrorClass {
	switch {
	case status < http.StatusBadRequest:
		return ""
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return ErrorAuth
	case status == http.StatusTooManyRequests:
		return ErrorRateLimited
	case status < http.StatusInternalServerError:
		return ErrorBadRequest
	default:
		return ErrorUpstreamHTTP
	}
}

func Classify(err error) ErrorClass {
	var e *Error
	switch {
	case err == nil:
		return ""
	case errors.As(err, &e):
		return e.Class
	case errors.Is(err, context.Canceled):
		return ErrorClientAborted
	case errors.Is(err, context.DeadlineExceeded):
		return ErrorUpstreamUnreachable
	default:
		return ErrorInternal
	}
}

func IsQuotaExhausted(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.QuotaExhausted
}

func IsSlowStart(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.SlowStart
}

func IsTokenExpired(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.TokenExpired
}

func IsTokenRevoked(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.TokenRevoked
}

func IsRestricted(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Restricted
}
