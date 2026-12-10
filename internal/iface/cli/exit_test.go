package cli

import (
	"errors"
	"fmt"
	"testing"

	"newton/internal/domain"
)

// TestExitCodeMapping pins the architecture's exit table, including the
// approval gate's dedicated code.
func TestExitCodeMapping(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want int
	}{
		{name: "success", err: nil, want: ExitOK},
		{name: "validation", err: domain.E(domain.CodeValidation, "bad"), want: ExitValidation},
		{name: "config", err: domain.E(domain.CodeConfig, "bad"), want: ExitValidation},
		{name: "conflict", err: domain.E(domain.CodeConflict, "taken"), want: ExitValidation},
		{name: "approval required", err: domain.E(domain.CodeApprovalRequired, "gate"), want: ExitApproval},
		{name: "not found", err: domain.E(domain.CodeNotFound, "gone"), want: ExitError},
		{name: "internal", err: domain.E(domain.CodeInternal, "bug"), want: ExitError},
		{name: "canceled", err: domain.E(domain.CodeCanceled, "stopped"), want: ExitError},
		{name: "tool missing", err: domain.E(domain.CodeToolMissing, "ffmpeg"), want: ExitToolMissing},
		{name: "usage", err: usagef("unknown flag"), want: ExitUsage},
		{name: "untyped", err: errors.New("cobra said no"), want: ExitUsage},
		{name: "wrapped validation", err: fmt.Errorf("init: %w", domain.E(domain.CodeValidation, "bad")), want: ExitValidation},
		{name: "status", err: &statusError{code: ExitError}, want: ExitError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := exitCode(tt.err); got != tt.want {
				t.Fatalf("exitCode(%v) = %d, want %d", tt.err, got, tt.want)
			}
		})
	}
	if ExitApproval != 4 {
		t.Fatalf("ExitApproval = %d, want 4", ExitApproval)
	}
}

func TestParseSize(t *testing.T) {
	width, height, err := parseSize("1280x720")
	if err != nil || width != 1280 || height != 720 {
		t.Fatalf("parseSize = %d, %d, %v", width, height, err)
	}
	if width, height, err := parseSize(""); err != nil || width != 0 || height != 0 {
		t.Fatalf("parseSize(\"\") = %d, %d, %v", width, height, err)
	}
	for _, bad := range []string{"wide", "1920", "1920x", "axb"} {
		if _, _, err := parseSize(bad); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("parseSize(%q) = %v, want CodeValidation", bad, err)
		}
	}
}

func TestTypedErrorsFlattensJoins(t *testing.T) {
	joined := errors.Join(
		domain.E(domain.CodeValidation, "first"),
		domain.E(domain.CodeValidation, "second"),
	)
	problems := typedErrors(joined)
	if len(problems) != 2 || problems[0].Message != "first" || problems[1].Message != "second" {
		t.Fatalf("typedErrors = %v", problems)
	}
	if got := typedErrors(errors.New("plain")); got != nil {
		t.Fatalf("typedErrors(plain) = %v", got)
	}
}
