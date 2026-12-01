package domain

import (
	"math"
	"strconv"
	"strings"
)

// Millis is source-media time in milliseconds. Intervals are half-open:
// [Start, End).
type Millis int64

// Frame is an output frame index, always an integer.
type Frame int64

// MaxRateFPS is the highest frame rate the system accepts.
const MaxRateFPS = 240

// maxRateDen bounds the denominator to keep rate validation overflow-free.
const maxRateDen = 1 << 40

// Rate is a rational frame rate such as 30000/1001. It is always stored
// reduced. Conversion to and from Frame happens only in compose (§2.3).
type Rate struct {
	Num, Den int64
}

// ParseRate parses "30", "30/1", "30000/1001" or a decimal such as "29.97"
// (→ 2997/100). The result is reduced and validated.
func ParseRate(s string) (Rate, error) {
	t := strings.TrimSpace(s)
	r, ok := parseRateLiteral(t)
	if !ok {
		return Rate{}, E(CodeValidation, "invalid frame rate %q", s).
			WithHint("use 30, 30/1, 30000/1001 or 29.97")
	}
	r = r.reduce()
	if problem := r.problem(); problem != "" {
		return Rate{}, E(CodeValidation, "invalid frame rate %q: %s", s, problem).
			WithHint("the rate must be positive and at most %d fps", MaxRateFPS)
	}
	return r, nil
}

// parseRateLiteral parses the syntax without validating the values; that keeps
// "0", "-30" and "30/0" distinguishable from "abc" in error messages.
func parseRateLiteral(t string) (Rate, bool) {
	if t == "" {
		return Rate{}, false
	}
	if numStr, denStr, found := strings.Cut(t, "/"); found {
		if denStr == "" || strings.Contains(denStr, "/") {
			return Rate{}, false
		}
		num, err := strconv.ParseInt(numStr, 10, 64)
		if err != nil {
			return Rate{}, false
		}
		den, err := strconv.ParseInt(denStr, 10, 64)
		if err != nil {
			return Rate{}, false
		}
		return Rate{Num: num, Den: den}, true
	}
	if whole, frac, found := strings.Cut(t, "."); found {
		if frac == "" || strings.Contains(frac, ".") {
			return Rate{}, false
		}
		den := int64(1)
		for _, ch := range frac {
			if ch < '0' || ch > '9' {
				return Rate{}, false
			}
			den *= 10
			if den > maxRateDen {
				return Rate{}, false
			}
		}
		if whole == "" || whole == "-" || whole == "+" {
			whole += "0"
		}
		num, err := strconv.ParseInt(whole+frac, 10, 64)
		if err != nil {
			return Rate{}, false
		}
		return Rate{Num: num, Den: den}, true
	}
	num, err := strconv.ParseInt(t, 10, 64)
	if err != nil {
		return Rate{}, false
	}
	return Rate{Num: num, Den: 1}, true
}

// Validate reports whether r is a positive, reduced rate of at most 240 fps.
func (r Rate) Validate() error {
	if problem := r.problem(); problem != "" {
		return E(CodeValidation, "invalid frame rate %s: %s", r, problem)
	}
	return nil
}

func (r Rate) problem() string {
	switch {
	case r.Num == 0 && r.Den == 0:
		return "rate is unset"
	case r.Den == 0:
		return "denominator is zero"
	case r.Num == 0:
		return "rate must be positive"
	case r.Num < 0 || r.Den < 0:
		return "numerator and denominator must be positive"
	case r.Den > maxRateDen:
		return "denominator is too large"
	case gcd(r.Num, r.Den) != 1:
		return "fraction is not reduced"
	case r.Num > MaxRateFPS*r.Den:
		return "rate exceeds the maximum"
	}
	return ""
}

// String returns the canonical "num/den" form.
func (r Rate) String() string {
	return strconv.FormatInt(r.Num, 10) + "/" + strconv.FormatInt(r.Den, 10)
}

func (r Rate) reduce() Rate {
	if r.Num == 0 || r.Den == 0 {
		return r
	}
	g := gcd(r.Num, r.Den)
	return Rate{Num: r.Num / g, Den: r.Den / g}
}

func gcd(a, b int64) int64 {
	a, b = abs(a), abs(b)
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

func abs(v int64) int64 {
	if v == math.MinInt64 {
		return math.MaxInt64
	}
	if v < 0 {
		return -v
	}
	return v
}

// TimeRange is a half-open interval [Start, End) in source-media time.
type TimeRange struct {
	Start, End Millis
}

// Valid reports whether the range is well formed: Start <= End. An empty range
// (Start == End) is well formed but contains nothing.
func (r TimeRange) Valid() bool { return r.Start <= r.End }

// Duration returns End-Start. It is never called on an invalid range.
func (r TimeRange) Duration() Millis { return r.End - r.Start }

// Contains reports whether t lies in [Start, End).
func (r TimeRange) Contains(t Millis) bool { return t >= r.Start && t < r.End }

// Overlaps reports whether the two ranges share at least one instant.
// Adjacency — [0,100) and [100,200) — is not overlap, and an empty or invalid
// range overlaps nothing.
func (r TimeRange) Overlaps(o TimeRange) bool {
	if r.End <= r.Start || o.End <= o.Start {
		return false
	}
	return r.Start < o.End && o.Start < r.End
}

// FrameRange is a half-open interval [Start, End) in output frames.
type FrameRange struct {
	Start, End Frame
}

// Valid reports whether the range is well formed: Start <= End.
func (r FrameRange) Valid() bool { return r.Start <= r.End }

// Duration returns the number of frames, End-Start.
func (r FrameRange) Duration() Frame { return r.End - r.Start }

// Contains reports whether f lies in [Start, End).
func (r FrameRange) Contains(f Frame) bool { return f >= r.Start && f < r.End }

// Overlaps reports whether the two ranges share at least one frame. An empty
// or invalid range overlaps nothing.
func (r FrameRange) Overlaps(o FrameRange) bool {
	if r.End <= r.Start || o.End <= o.Start {
		return false
	}
	return r.Start < o.End && o.Start < r.End
}
