package cli

import (
	"errors"
	"fmt"

	"newton/internal/domain"
)

// Exit codes (NEWTON_ARCHITECTURE.md §12.1, plan §9.3). Nothing outside this
// file calls os.Exit; main.go only forwards the result.
const (
	ExitOK          = 0
	ExitError       = 1 // internal, not_found, canceled, transient, …
	ExitUsage       = 2 // cobra parse error, unknown command, bad argument count
	ExitValidation  = 3 // validation, config, conflict
	ExitApproval    = 4 // defined for approval gates; unused in Phase 0
	ExitToolMissing = 5
	exitCodeNotSet  = -1
)

// usageError marks a command-line mistake, which exits 2. A value error inside
// an otherwise well-formed command is a domain error instead, so `--fps fast`
// exits 3 and `--fps` with no value exits 2.
type usageError struct{ err error }

func (e *usageError) Error() string { return e.err.Error() }
func (e *usageError) Unwrap() error { return e.err }

func usagef(format string, args ...any) error {
	return &usageError{err: fmt.Errorf(format, args...)}
}

// statusError carries an exit code a command has already reported on. Doctor
// uses it for an unhealthy report: it printed the diagnosis, so the error must
// not print a second one.
type statusError struct{ code int }

func (e *statusError) Error() string { return fmt.Sprintf("exit status %d", e.code) }
func (e *statusError) ExitCode() int { return e.code }
func (e *statusError) Silent() bool  { return true }

// exitCode maps an error to the process exit code. Untyped errors — cobra's
// unknown-command and flag errors included — are usage mistakes, because every
// error this program produces on purpose is a *domain.Error.
func exitCode(err error) int {
	if err == nil {
		return ExitOK
	}
	var withCode interface{ ExitCode() int }
	if errors.As(err, &withCode) {
		return withCode.ExitCode()
	}
	var usage *usageError
	if errors.As(err, &usage) {
		return ExitUsage
	}
	var typed *domain.Error
	if !errors.As(err, &typed) {
		return ExitUsage
	}
	switch typed.Code {
	case domain.CodeValidation, domain.CodeConfig, domain.CodeConflict:
		return ExitValidation
	case domain.CodeApprovalRequired:
		return ExitApproval
	case domain.CodeToolMissing:
		return ExitToolMissing
	case domain.CodeNotFound, domain.CodeInternal, domain.CodeCanceled,
		domain.CodeTransient, domain.CodeRateLimited, domain.CodeCapability:
		return ExitError
	}
	return ExitError
}

// codeName labels an untyped or usage error in the JSON envelope. It is not a
// domain code: agents branching on codes only ever see the domain ones.
const (
	codeUsage    = "usage"
	codeInternal = string(domain.CodeInternal)
)
