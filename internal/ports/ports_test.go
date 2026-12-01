// Package ports_test checks the Phase 0 port contracts and the fakes that
// satisfy them. It is an external test package because the fakes import ports.
package ports_test

import (
	"testing"
	"time"

	"newton/internal/ports"
	"newton/internal/ports/fakes"
	"newton/internal/ports/porttest"
)

func TestFixedClock(t *testing.T) {
	start := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	clock := fakes.NewFixedClock(start)

	if got := clock.Now(); !got.Equal(start) {
		t.Fatalf("Now() = %v, want %v", got, start)
	}
	// Two reads must not drift: a frozen clock is what makes timestamps exact.
	if got := clock.Now(); !got.Equal(start) {
		t.Fatalf("second Now() = %v, want %v", got, start)
	}

	clock.Advance(90 * time.Second)
	want := start.Add(90 * time.Second)
	if got := clock.Now(); !got.Equal(want) {
		t.Fatalf("after Advance: Now() = %v, want %v", got, want)
	}

	clock.Set(start)
	if got := clock.Now(); !got.Equal(start) {
		t.Fatalf("after Set: Now() = %v, want %v", got, start)
	}
}

func TestFixedClockZeroValue(t *testing.T) {
	var clock fakes.FixedClock
	if got := clock.Now(); !got.IsZero() {
		t.Fatalf("zero FixedClock Now() = %v, want the zero time", got)
	}
	clock.Advance(time.Second)
	want := time.Time{}.Add(time.Second)
	if got := clock.Now(); !got.Equal(want) {
		t.Fatalf("zero FixedClock + 1s = %v, want %v", got, want)
	}
}

// Fakes must satisfy the ports; this fails at compile time if a port changes.
var (
	_ ports.Clock     = (*fakes.FixedClock)(nil)
	_ ports.BlobStore = (*fakes.MemBlobStore)(nil)
)

// TestBlobStoreContract runs the shared suite against the in-memory fake. The
// real CAS runs the same suite in internal/store/blob.
func TestBlobStoreContract(t *testing.T) {
	porttest.BlobStore(t, func(t *testing.T) ports.BlobStore {
		return fakes.NewMemBlobStore()
	})
}
