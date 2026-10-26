// Package apperr defines the domain error vocabulary shared by services.
// Services return these; the HTTP layer maps them to status codes in one place.
package apperr

import (
	"errors"
	"fmt"
	"time"
)

type Kind int

const (
	KindNotFound Kind = iota + 1
	KindValidation
	KindConflict
	// KindUnprocessable means the request is well formed but breaks a
	// business rule (e.g. idempotency key reused with a different body).
	KindUnprocessable
	// KindUnauthorized: no valid credentials. The client should sign in.
	KindUnauthorized
	// KindForbidden: valid credentials, but the role may not do this.
	KindForbidden
	// KindRateLimited: too many attempts; see RetryAfter.
	KindRateLimited
)

type Error struct {
	Kind    Kind
	Code    string // stable, machine readable: "dish_unavailable"
	Message string
	Fields  map[string]string
	Err     error
	// RetryAfter is set for KindRateLimited.
	RetryAfter time.Duration
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.Err)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *Error) Unwrap() error { return e.Err }

func NotFound(code, message string) *Error {
	return &Error{Kind: KindNotFound, Code: code, Message: message}
}

func Conflict(code, message string) *Error {
	return &Error{Kind: KindConflict, Code: code, Message: message}
}

func Unprocessable(code, message string) *Error {
	return &Error{Kind: KindUnprocessable, Code: code, Message: message}
}

func Unauthorized(code, message string) *Error {
	return &Error{Kind: KindUnauthorized, Code: code, Message: message}
}

func Forbidden(code, message string) *Error {
	return &Error{Kind: KindForbidden, Code: code, Message: message}
}

func RateLimited(retryAfter time.Duration) *Error {
	return &Error{Kind: KindRateLimited, Code: "too_many_attempts", Message: "too many attempts, try again later", RetryAfter: retryAfter}
}

// Validation reports per-field problems. Field keys use the JSON names of
// the request so clients can attach messages to inputs.
func Validation(fields map[string]string) *Error {
	return &Error{Kind: KindValidation, Code: "validation_failed", Message: "request is invalid", Fields: fields}
}

// As extracts an *Error from err's chain.
func As(err error) (*Error, bool) {
	var e *Error
	ok := errors.As(err, &e)
	return e, ok
}
