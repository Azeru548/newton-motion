package obs

import (
	"context"
	"log/slog"
)

// Field names that must appear on every record where they are known
// (NEWTON_ARCHITECTURE.md §14.5). They are carried in the context and attached
// by the handler, so no call site can forget one and no signature grows.
const (
	FieldProjectID = "project_id"
	FieldJobID     = "job_id"
	FieldStage     = "stage"
	FieldRefID     = "ref_id"
)

// fieldsKey is the context key for the correlation attrs. A private struct
// type keeps it from colliding with any other package's key.
type fieldsKey struct{}

// WithProjectID returns ctx carrying project_id.
func WithProjectID(ctx context.Context, id string) context.Context {
	return WithField(ctx, slog.String(FieldProjectID, id))
}

// WithJobID returns ctx carrying job_id.
func WithJobID(ctx context.Context, id string) context.Context {
	return WithField(ctx, slog.String(FieldJobID, id))
}

// WithStage returns ctx carrying stage.
func WithStage(ctx context.Context, stage string) context.Context {
	return WithField(ctx, slog.String(FieldStage, stage))
}

// WithRefID returns ctx carrying ref_id.
func WithRefID(ctx context.Context, id string) context.Context {
	return WithField(ctx, slog.String(FieldRefID, id))
}

// WithField returns ctx carrying attr. Re-setting a key replaces the earlier
// value rather than emitting the field twice: a duplicated project_id makes a
// log query ambiguous, which is worse than a stale one.
func WithField(ctx context.Context, attr slog.Attr) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if attr.Key == "" {
		return ctx
	}
	current, _ := ctx.Value(fieldsKey{}).([]slog.Attr)
	next := make([]slog.Attr, 0, len(current)+1)
	replaced := false
	for _, existing := range current {
		if existing.Key == attr.Key {
			next = append(next, attr)
			replaced = true
			continue
		}
		next = append(next, existing)
	}
	if !replaced {
		next = append(next, attr)
	}
	return context.WithValue(ctx, fieldsKey{}, next)
}

// Fields returns the correlation attrs carried by ctx, for tests and for
// handlers that need to read rather than attach them.
func Fields(ctx context.Context) []slog.Attr {
	if ctx == nil {
		return nil
	}
	attrs, _ := ctx.Value(fieldsKey{}).([]slog.Attr)
	return attrs
}

// ContextHandler attaches the context's correlation attrs to every record.
type ContextHandler struct {
	next slog.Handler
}

// NewContextHandler wraps next with the context-aware behaviour.
func NewContextHandler(next slog.Handler) *ContextHandler {
	return &ContextHandler{next: next}
}

var _ slog.Handler = (*ContextHandler)(nil)

// Enabled delegates: the context adds fields, it does not decide filtering.
func (h *ContextHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// Handle adds the context attrs to a copy of the record before delegating.
// Appending to the record is what makes ctx fields indistinguishable from
// fields the caller passed explicitly, which is the documented JSON shape.
func (h *ContextHandler) Handle(ctx context.Context, r slog.Record) error {
	if attrs := Fields(ctx); len(attrs) > 0 {
		cp := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
		r.Attrs(func(a slog.Attr) bool {
			cp.AddAttrs(a)
			return true
		})
		cp.AddAttrs(attrs...)
		r = cp
	}
	return h.next.Handle(ctx, r)
}

// WithAttrs passes through: handler-level attrs are not context state.
func (h *ContextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &ContextHandler{next: h.next.WithAttrs(attrs)}
}

// WithGroup keeps the group around the downstream handler.
func (h *ContextHandler) WithGroup(name string) slog.Handler {
	return &ContextHandler{next: h.next.WithGroup(name)}
}
