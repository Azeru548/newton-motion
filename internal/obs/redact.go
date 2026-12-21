package obs

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
)

// Redacted is what replaces a registered secret in a record. It is exported so
// tests and surfaces agree on the literal, and so a log query can find the
// redactions.
const Redacted = "[redacted]"

// registry holds the secrets to mask. Patterns such as "sk-" are not enough
// (§13.2): a key registered here is masked wherever it appears, even when its
// format looks innocuous. A global registry is deliberate — the values are
// process-wide credentials, and threading a redactor through every logger call
// site would guarantee a missed one.
var registry = struct {
	sync.RWMutex
	secrets []string
}{}

// AddSecret registers a value to mask in every subsequent record. Empty values
// are ignored: masking "" would corrupt every message.
func AddSecret(secret string) {
	if secret == "" {
		return
	}
	registry.Lock()
	defer registry.Unlock()
	for _, existing := range registry.secrets {
		if existing == secret {
			return
		}
	}
	registry.secrets = append(registry.secrets, secret)
	// Longest first: a secret that contains another must be masked as a
	// whole before the shorter one splits it.
	sort.Slice(registry.secrets, func(i, j int) bool {
		return len(registry.secrets[i]) > len(registry.secrets[j])
	})
}

// ResetSecrets clears the registry. It exists for tests; production code never
// un-registers a secret.
func ResetSecrets() {
	registry.Lock()
	defer registry.Unlock()
	registry.secrets = nil
}

// Secrets returns the registered secret count, for diagnostics.
func Secrets() int {
	registry.RLock()
	defer registry.RUnlock()
	return len(registry.secrets)
}

// RedactString masks every registered secret in s. It is exported for callers
// that persist or display externally-produced text outside the slog handler
// (terminal-agent output, audit records).
func RedactString(s string) string { return redact(s) }

func redact(s string) string {
	if s == "" {
		return s
	}
	registry.RLock()
	defer registry.RUnlock()
	for _, secret := range registry.secrets {
		if strings.Contains(s, secret) {
			s = strings.ReplaceAll(s, secret, Redacted)
		}
	}
	return s
}

func redactValue(v slog.Value) slog.Value {
	switch v.Kind() {
	case slog.KindString:
		return slog.StringValue(redact(v.String()))
	case slog.KindGroup:
		group := v.Group()
		out := make([]slog.Attr, len(group))
		for i, attr := range group {
			out[i] = redactAttr(attr)
		}
		return slog.GroupValue(out...)
	case slog.KindAny:
		// An error's message can carry a URL or a prompt that embeds a key.
		if err, ok := v.Any().(error); ok {
			return slog.StringValue(redact(err.Error()))
		}
		if s, ok := v.Any().(fmt.Stringer); ok {
			return slog.StringValue(redact(s.String()))
		}
	}
	return v
}

func redactAttr(attr slog.Attr) slog.Attr {
	return slog.Attr{Key: attr.Key, Value: redactValue(attr.Value)}
}

// RedactingHandler masks registered secrets in the message and in every
// attribute value, including nested groups and handler-level attrs.
type RedactingHandler struct {
	next  slog.Handler
	attrs []slog.Attr
}

// NewRedactingHandler wraps next with redaction.
func NewRedactingHandler(next slog.Handler) *RedactingHandler {
	return &RedactingHandler{next: next}
}

var _ slog.Handler = (*RedactingHandler)(nil)

func (h *RedactingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// Handle rebuilds the record with redacted contents. Records are values, so
// the caller's copy is never mutated.
func (h *RedactingHandler) Handle(ctx context.Context, r slog.Record) error {
	if len(h.attrs) > 0 {
		cp := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
		r.Attrs(func(a slog.Attr) bool {
			cp.AddAttrs(a)
			return true
		})
		r = cp
		r.AddAttrs(h.attrs...)
	}
	out := slog.NewRecord(r.Time, r.Level, redact(r.Message), r.PC)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(redactAttr(a))
		return true
	})
	return h.next.Handle(ctx, out)
}

func (h *RedactingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	merged := make([]slog.Attr, 0, len(h.attrs)+len(attrs))
	for _, attr := range h.attrs {
		merged = append(merged, redactAttr(attr))
	}
	for _, attr := range attrs {
		merged = append(merged, redactAttr(attr))
	}
	return &RedactingHandler{next: h.next, attrs: merged}
}

func (h *RedactingHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return &RedactingHandler{next: h.next.WithGroup(name), attrs: h.attrs}
}
