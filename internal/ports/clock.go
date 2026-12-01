// Package ports holds the interfaces at Newton's external boundaries
// (NEWTON_ARCHITECTURE.md §6, ADR-004). Interfaces are defined by the
// application core, not by the adapters, and are deliberately small.
//
// At Phase 0 the package contains exactly two ports: the clock and the blob
// store. Store, LLM, Embedder, Renderer, Notifier and Keyring arrive with the
// packages that consume them, because defining them earlier would fix an
// abstraction before a caller exists.
package ports

import "time"

// Clock is the only source of "now" in the application (§2.3). Nothing calls
// time.Now directly: a frozen clock is what makes created_at, applied_at and
// lease timestamps exact assertions in tests, and the two-clock rule of §2.3
// (wall clock for metadata, media time for content) starts with this seam.
//
// Implementations must be safe for concurrent use.
type Clock interface {
	Now() time.Time
}
