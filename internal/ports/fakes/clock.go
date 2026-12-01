// Package fakes holds the in-memory implementations of the ports
// (ADR-004: every port has at least one fake, and higher-level tests use it).
package fakes

import (
	"sync"
	"time"

	"newton/internal/ports"
)

// FixedClock is a ports.Clock frozen at a chosen instant. Tests advance it
// explicitly instead of sleeping, so timestamps in assertions are exact.
//
// The zero value reads as the zero time. All methods are safe for concurrent
// use; a test that advances a shared clock gets a total order rather than a
// data race under -race.
type FixedClock struct {
	mu  sync.Mutex
	now time.Time
}

var _ ports.Clock = (*FixedClock)(nil)

// NewFixedClock returns a clock stopped at t.
func NewFixedClock(t time.Time) *FixedClock {
	return &FixedClock{now: t}
}

// Now returns the current fixed instant.
func (c *FixedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Set moves the clock to t.
func (c *FixedClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

// Advance moves the clock forward by d. A negative d moves it back, which is
// occasionally useful to test clock-skew handling.
func (c *FixedClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}
