package domain

import (
	"errors"
	"testing"
)

// sha256("abc")
const abcDigest = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"

func TestBlobRefString(t *testing.T) {
	ref, err := ParseBlobRef(abcDigest, 3)
	if err != nil {
		t.Fatalf("ParseBlobRef: %v", err)
	}
	if ref.Hex() != abcDigest {
		t.Fatalf("Hex() = %q, want %q", ref.Hex(), abcDigest)
	}
	if got, want := ref.String(), "sha256:"+abcDigest; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
	if ref.Size != 3 {
		t.Fatalf("Size = %d, want 3", ref.Size)
	}
}

func TestParseBlobRef(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		size    int64
		wantErr bool
	}{
		{"hex", abcDigest, 3, false},
		{"prefixed", "sha256:" + abcDigest, 3, false},
		{"empty blob", abcDigest, 0, false},
		{"uppercase hex", "sha256:" + "BA7816BF8F01CFEA414140DE5DAE2223B00361A396177A9CB410FF61F20015AD", 3, false},
		{"short", abcDigest[:63], 3, true},
		{"long", abcDigest + "0", 3, true},
		{"non-hex", abcDigest[:63] + "z", 3, true},
		{"empty", "", 3, true},
		{"negative size", abcDigest, -1, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ref, err := ParseBlobRef(tt.in, tt.size)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ParseBlobRef(%q, %d) = %v, want error", tt.in, tt.size, ref)
				}
				if !errors.Is(err, ErrValidation) {
					t.Fatalf("ParseBlobRef error = %v, want ErrValidation", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseBlobRef(%q, %d): %v", tt.in, tt.size, err)
			}
			if ref.Hex() != abcDigest {
				t.Fatalf("Hex() = %q, want %q", ref.Hex(), abcDigest)
			}
			if ref.Size != tt.size {
				t.Fatalf("Size = %d, want %d", ref.Size, tt.size)
			}
		})
	}
}
