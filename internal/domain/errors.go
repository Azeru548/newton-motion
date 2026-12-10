package domain

import (
	"errors"
	"fmt"
)

// Code classifies an error for surfaces and logs. The CLI maps codes to exit
// codes; agents branch on codes, never on message text.
type Code string

const (
	// CodeValidation marks bad input that must not be retried.
	CodeValidation Code = "validation"
	// CodeCapability marks a model or tool that cannot do the requested thing.
	CodeCapability Code = "capability"
	// CodeConfig marks unreadable, invalid or unsupported configuration.
	CodeConfig Code = "config"
	// CodeConflict marks a concurrent or duplicate write (name taken, stale hash).
	CodeConflict Code = "conflict"
	// CodeApprovalRequired marks an operation blocked by an approval gate.
	CodeApprovalRequired Code = "approval_required"
	// CodeNotFound marks a missing project, reference or artifact.
	CodeNotFound Code = "not_found"
	// CodeToolMissing marks an absent external tool such as ffmpeg.
	CodeToolMissing Code = "tool_missing"
	// CodeRateLimited marks a provider throttling a request.
	CodeRateLimited Code = "rate_limited"
	// CodeTransient marks a retryable failure.
	CodeTransient Code = "transient"
	// CodeCanceled marks a canceled operation.
	CodeCanceled Code = "canceled"
	// CodeInternal marks a bug or an unrecoverable local failure.
	CodeInternal Code = "internal"
)

// Error is Newton's typed error. Every error crossing a surface has a code, a
// message, and optionally a detail (already redacted) and a hint (§14.4).
type Error struct {
	Code    Code
	Message string
	Detail  string
	Hint    string
	cause   error
}

// Sentinel errors, one per code from §14.4 plus the Phase 0 codes. They exist
// for errors.Is; use E to build an error with context.
var (
	ErrValidation  = &Error{Code: CodeValidation, Message: "validation"}
	ErrCapability  = &Error{Code: CodeCapability, Message: "capability"}
	ErrConfig      = &Error{Code: CodeConfig, Message: "config"}
	ErrConflict    = &Error{Code: CodeConflict, Message: "conflict"}
	ErrApproval    = &Error{Code: CodeApprovalRequired, Message: "approval required"}
	ErrNotFound    = &Error{Code: CodeNotFound, Message: "not found"}
	ErrToolMissing = &Error{Code: CodeToolMissing, Message: "tool missing"}
	ErrRateLimited = &Error{Code: CodeRateLimited, Message: "rate limited"}
	ErrTransient   = &Error{Code: CodeTransient, Message: "transient"}
	ErrCanceled    = &Error{Code: CodeCanceled, Message: "canceled"}
	ErrInternal    = &Error{Code: CodeInternal, Message: "internal"}
)

// E builds an error with a code and a formatted message.
func E(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// WithHint returns a copy carrying "what to do next". The receiver is never
// mutated: sentinels are shared.
func (e *Error) WithHint(format string, args ...any) *Error {
	c := e.clone()
	c.Hint = fmt.Sprintf(format, args...)
	return c
}

// WithDetail returns a copy carrying a detail line. The detail must already be
// free of secrets; surfaces print it verbatim.
func (e *Error) WithDetail(format string, args ...any) *Error {
	c := e.clone()
	c.Detail = fmt.Sprintf(format, args...)
	return c
}

// WithCause returns a copy wrapping err, so errors.Is/As still see the cause.
func (e *Error) WithCause(err error) *Error {
	c := e.clone()
	c.cause = err
	return c
}

func (e *Error) clone() *Error {
	if e == nil {
		return &Error{Code: CodeInternal}
	}
	c := *e
	return &c
}

// Error renders "code: message" plus the detail when present.
func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Detail != "" {
		return fmt.Sprintf("%s: %s: %s", e.Code, e.Message, e.Detail)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// Unwrap exposes the wrapped cause.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// Is compares by code, so errors.Is(err, domain.ErrValidation) holds for any
// validation error in the chain regardless of message or pointer identity.
func (e *Error) Is(target error) bool {
	if e == nil {
		return false
	}
	var t *Error
	if errors.As(target, &t) {
		return t != nil && e.Code == t.Code
	}
	return false
}

// CodeOf returns the code of the first typed error in err's chain. It returns
// "" for a nil error and CodeInternal for an untyped error.
func CodeOf(err error) Code {
	if err == nil {
		return ""
	}
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return CodeInternal
}
