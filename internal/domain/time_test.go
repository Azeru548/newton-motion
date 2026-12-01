package domain

import (
	"errors"
	"testing"
)

func TestParseRate(t *testing.T) {
	tests := []struct {
		in   string
		want Rate
	}{
		{"30", Rate{30, 1}},
		{"30/1", Rate{30, 1}},
		{"30000/1001", Rate{30000, 1001}},
		{"29.97", Rate{2997, 100}},
		{"23.976", Rate{2997, 125}},
		{"29.970", Rate{2997, 100}},
		{"59.94", Rate{2997, 50}},
		{" 25 ", Rate{25, 1}},
		{"60/2", Rate{30, 1}},
		{"1000/1001", Rate{1000, 1001}},
		{"1", Rate{1, 1}},
		{"240", Rate{240, 1}},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := ParseRate(tt.in)
			if err != nil {
				t.Fatalf("ParseRate(%q): %v", tt.in, err)
			}
			if got != tt.want {
				t.Fatalf("ParseRate(%q) = %v, want %v", tt.in, got, tt.want)
			}
			if got.String() != tt.want.String() {
				t.Fatalf("ParseRate(%q).String() = %q, want %q", tt.in, got.String(), tt.want.String())
			}
		})
	}
}

func TestParseRateCanonicalises(t *testing.T) {
	got, err := ParseRate("60/2")
	if err != nil {
		t.Fatalf("ParseRate(60/2): %v", err)
	}
	if got.String() != "30/1" {
		t.Fatalf("ParseRate(60/2).String() = %q, want %q", got.String(), "30/1")
	}

	ntsc, err := ParseRate("29.97")
	if err != nil {
		t.Fatalf("ParseRate(29.97): %v", err)
	}
	if ntsc == (Rate{30, 1}) {
		t.Fatal("29.97 must not collapse to 30/1")
	}
	if ntsc.String() != "2997/100" {
		t.Fatalf("ParseRate(29.97).String() = %q, want %q", ntsc.String(), "2997/100")
	}
}

func TestParseRateRejectsInvalid(t *testing.T) {
	tests := []string{
		"", " ", "abc", "30/", "/1", "30/0", "0", "0/1", "-30", "-30/1", "30/-1",
		"241", "241/1", "30.0.0", "29.", ".", "30fps", "30/1/1", "1e3",
	}
	for _, in := range tests {
		t.Run(in, func(t *testing.T) {
			got, err := ParseRate(in)
			if err == nil {
				t.Fatalf("ParseRate(%q) = %v, want error", in, got)
			}
			if !errors.Is(err, ErrValidation) {
				t.Fatalf("ParseRate(%q) error = %v, want ErrValidation", in, err)
			}
		})
	}
}

func TestRateValidate(t *testing.T) {
	tests := []struct {
		name    string
		r       Rate
		wantErr bool
	}{
		{"valid", Rate{30000, 1001}, false},
		{"unset", Rate{0, 0}, true},
		{"zero numerator", Rate{0, 1}, true},
		{"zero denominator", Rate{30, 0}, true},
		{"negative", Rate{-30, 1}, true},
		{"not reduced", Rate{60, 2}, true},
		{"too fast", Rate{241, 1}, true},
		{"max", Rate{240, 1}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.r.Validate()
			if tt.wantErr && err == nil {
				t.Fatalf("Validate() = nil, want error")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
			if tt.wantErr && !errors.Is(err, ErrValidation) {
				t.Fatalf("Validate() = %v, want ErrValidation", err)
			}
		})
	}
}

func TestTimeRange(t *testing.T) {
	r := TimeRange{Start: 100, End: 200}

	if !r.Valid() {
		t.Fatal("Valid() = false for [100,200)")
	}
	if got := r.Duration(); got != 100 {
		t.Fatalf("Duration() = %d, want 100", got)
	}
	if r.Contains(99) {
		t.Fatal("Contains(99) = true, want false (start is inclusive)")
	}
	if !r.Contains(100) {
		t.Fatal("Contains(100) = false, want true")
	}
	if !r.Contains(199) {
		t.Fatal("Contains(199) = false, want true")
	}
	if r.Contains(200) {
		t.Fatal("Contains(200) = true, want false (end is exclusive)")
	}
}

func TestTimeRangeOverlaps(t *testing.T) {
	tests := []struct {
		name string
		a, b TimeRange
		want bool
	}{
		{"adjacent", TimeRange{0, 100}, TimeRange{100, 200}, false},
		{"adjacent reversed", TimeRange{100, 200}, TimeRange{0, 100}, false},
		{"one instant shared", TimeRange{0, 100}, TimeRange{99, 200}, true},
		{"nested", TimeRange{50, 60}, TimeRange{0, 100}, true},
		{"disjoint", TimeRange{0, 10}, TimeRange{20, 30}, false},
		{"identical", TimeRange{0, 100}, TimeRange{0, 100}, true},
		{"empty inside", TimeRange{50, 50}, TimeRange{0, 100}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.a.Overlaps(tt.b); got != tt.want {
				t.Fatalf("%v.Overlaps(%v) = %v, want %v", tt.a, tt.b, got, tt.want)
			}
			if got := tt.b.Overlaps(tt.a); got != tt.want {
				t.Fatalf("%v.Overlaps(%v) = %v, want %v", tt.b, tt.a, got, tt.want)
			}
		})
	}
}

func TestTimeRangeInvalid(t *testing.T) {
	r := TimeRange{Start: 200, End: 100}
	if r.Valid() {
		t.Fatal("Valid() = true for [200,100)")
	}
	if got := r.Duration(); got != -100 {
		t.Fatalf("Duration() = %d, want -100", got)
	}
}

func TestFrameRange(t *testing.T) {
	r := FrameRange{Start: 0, End: 30}
	if !r.Valid() {
		t.Fatal("Valid() = false for [0,30)")
	}
	if got := r.Duration(); got != 30 {
		t.Fatalf("Duration() = %d, want 30", got)
	}
	if r.Contains(30) {
		t.Fatal("Contains(30) = true, want false (end is exclusive)")
	}
	if !r.Contains(0) {
		t.Fatal("Contains(0) = false, want true")
	}
	first := FrameRange{Start: 0, End: 30}
	if first.Overlaps(FrameRange{Start: 30, End: 60}) {
		t.Fatal("adjacent frame ranges overlap")
	}
	if !first.Overlaps(FrameRange{Start: 29, End: 60}) {
		t.Fatal("frame ranges sharing frame 29 do not overlap")
	}
	if (FrameRange{Start: 30, End: 0}).Valid() {
		t.Fatal("Valid() = true for [30,0)")
	}
}
