package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestNewProjectID(t *testing.T) {
	id := NewProjectID()
	s := id.String()

	if !strings.HasPrefix(s, ProjectIDPrefix) {
		t.Fatalf("NewProjectID() = %q, want prefix %q", s, ProjectIDPrefix)
	}
	if len(s) != len(ProjectIDPrefix)+ulidLength {
		t.Fatalf("NewProjectID() = %q, want length %d", s, len(ProjectIDPrefix)+ulidLength)
	}
	parsed, err := ParseProjectID(s)
	if err != nil {
		t.Fatalf("ParseProjectID(%q): %v", s, err)
	}
	if parsed != id {
		t.Fatalf("ParseProjectID(%q) = %q, want %q", s, parsed, id)
	}
	if id.IsZero() {
		t.Fatal("NewProjectID() is zero")
	}
	if other := NewProjectID(); other == id {
		t.Fatalf("two NewProjectID() calls returned the same id %q", id)
	}
}

func TestParseProjectIDRejectsInvalid(t *testing.T) {
	valid := NewProjectID().String()
	enc := valid[len(ProjectIDPrefix):]

	tests := []struct {
		name string
		in   string
	}{
		{"empty", ""},
		{"prefix only", ProjectIDPrefix},
		{"wrong prefix", "ref_" + enc},
		{"no prefix", enc},
		{"lowercase", ProjectIDPrefix + strings.ToLower(enc)},
		{"too short", ProjectIDPrefix + enc[:len(enc)-1]},
		{"too long", ProjectIDPrefix + enc + "0"},
		{"non-crockford letter", ProjectIDPrefix + "I" + enc[1:]},
		{"zero ulid", ProjectIDPrefix + strings.Repeat("0", ulidLength)},
		{"overflowing ulid", ProjectIDPrefix + strings.Repeat("Z", ulidLength)},
		{"embedded space", ProjectIDPrefix + enc[:10] + " " + enc[11:]},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseProjectID(tt.in)
			if err == nil {
				t.Fatalf("ParseProjectID(%q) = %q, want error", tt.in, got)
			}
			if !errors.Is(err, ErrValidation) {
				t.Fatalf("ParseProjectID(%q) error = %v, want ErrValidation", tt.in, err)
			}
			if CodeOf(err) != CodeValidation {
				t.Fatalf("CodeOf(err) = %q, want %q", CodeOf(err), CodeValidation)
			}
		})
	}
}

func TestProjectIDZeroValue(t *testing.T) {
	var id ProjectID
	if !id.IsZero() {
		t.Fatalf("zero ProjectID reports non-zero")
	}
	if id.String() != "" {
		t.Fatalf("zero ProjectID String() = %q, want empty", id.String())
	}
}
