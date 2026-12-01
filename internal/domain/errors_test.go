package domain

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestE(t *testing.T) {
	err := E(CodeConfig, "cannot read %s", "config.toml")
	if err.Code != CodeConfig {
		t.Fatalf("Code = %q, want %q", err.Code, CodeConfig)
	}
	if err.Message != "cannot read config.toml" {
		t.Fatalf("Message = %q", err.Message)
	}

	withDetail := err.WithDetail("permission denied").WithHint("check the file mode")
	if got, want := withDetail.Error(), "config: cannot read config.toml: permission denied"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
	if withDetail.Hint != "check the file mode" {
		t.Fatalf("Hint = %q", withDetail.Hint)
	}
	if err.Detail != "" || err.Hint != "" {
		t.Fatalf("WithDetail/WithHint mutated the receiver: %+v", err)
	}
}

func TestSentinelsAreImmutable(t *testing.T) {
	hinted := ErrValidation.WithHint("try again")
	if hinted.Hint != "try again" {
		t.Fatalf("copy Hint = %q", hinted.Hint)
	}
	if ErrValidation.Hint != "" {
		t.Fatalf("sentinel mutated: Hint = %q", ErrValidation.Hint)
	}
	if hinted == ErrValidation {
		t.Fatal("WithHint returned the sentinel pointer")
	}

	caused := ErrConflict.WithCause(errors.New("unique constraint"))
	if ErrConflict.Unwrap() != nil {
		t.Fatal("sentinel mutated by WithCause")
	}
	if caused.Unwrap() == nil {
		t.Fatal("copy lost its cause")
	}
}

func TestErrorsIsByCode(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		target error
		want   bool
	}{
		{"same code", E(CodeValidation, "bad name"), ErrValidation, true},
		{"different code", E(CodeConfig, "bad file"), ErrValidation, false},
		{"wrapped", fmt.Errorf("layer: %w", E(CodeNotFound, "project")), ErrNotFound, true},
		{"sentinel itself", ErrConflict, ErrConflict, true},
		{"nil", nil, ErrValidation, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := errors.Is(tt.err, tt.target); got != tt.want {
				t.Fatalf("errors.Is(%v, %v) = %v, want %v", tt.err, tt.target, got, tt.want)
			}
		})
	}
}

func TestErrorsIsFindsCodeInCause(t *testing.T) {
	err := E(CodeInternal, "write failed").WithCause(E(CodeConflict, "name taken"))
	if !errors.Is(err, ErrConflict) {
		t.Fatal("errors.Is did not walk to the cause's code")
	}
	if !errors.Is(err, ErrInternal) {
		t.Fatal("errors.Is lost the outer code")
	}
}

func TestCodeOf(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want Code
	}{
		{"nil", nil, ""},
		{"typed", E(CodeToolMissing, "ffmpeg"), CodeToolMissing},
		{"wrapped", fmt.Errorf("doctor: %w", E(CodeConfig, "bad")), CodeConfig},
		{"joined", errors.Join(E(CodeValidation, "a"), E(CodeValidation, "b")), CodeValidation},
		{"untyped", errors.New("boom"), CodeInternal},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := CodeOf(tt.err); got != tt.want {
				t.Fatalf("CodeOf(%v) = %q, want %q", tt.err, got, tt.want)
			}
		})
	}
}

func TestErrorString(t *testing.T) {
	if got, want := E(CodeInternal, "boom").Error(), "internal: boom"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
	if got := E(CodeInternal, "boom").Error(); strings.Contains(got, "<nil>") {
		t.Fatalf("Error() = %q", got)
	}
}
