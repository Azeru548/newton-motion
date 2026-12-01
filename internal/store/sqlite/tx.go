package sqlite

import (
	"context"
	"database/sql"
	"errors"

	"newton/internal/domain"
)

// txKey carries the *sql.Tx of an active transaction in the context, which is
// what makes WithTx reentrant without opening a second connection.
type txKey struct{}

// InTx returns the transaction carried by ctx, if any.
func InTx(ctx context.Context) (*sql.Tx, bool) {
	tx, ok := ctx.Value(txKey{}).(*sql.Tx)
	return tx, ok && tx != nil
}

// WithTx runs fn inside one immediate write transaction.
//
// It is the only exported way to begin a transaction (§14.2 rule 3). When ctx
// already carries a transaction — because a caller further out used WithTx —
// fn receives that same transaction and ctx, so nesting never acquires the
// writer's single connection twice and never deadlocks.
//
// The transaction is rolled back on error, on panic (the panic is re-raised
// after the rollback), and on a failed commit. Repositories accept an
// `execer`, so the *sql.DB is not in scope inside fn where the self-deadlock
// mistake is possible.
//
// No external call (FFmpeg, HTTP, a model) may run inside a transaction: it
// would hold the write lock for the duration of a network round trip. Phase 0
// has no such calls; this is the comment that keeps that true later.
func (db *DB) WithTx(ctx context.Context, fn func(context.Context, *sql.Tx) error) error {
	if tx, ok := InTx(ctx); ok {
		return fn(ctx, tx)
	}
	tx, err := db.writer.BeginTx(ctx, nil)
	if err != nil {
		return domain.E(domain.CodeInternal, "begin transaction: %v", err).WithCause(err)
	}
	committed := false
	defer func() {
		if !committed {
			// Rollback after a panic or a return is the same call; a failed
			// rollback is not allowed to mask the original error.
			_ = tx.Rollback()
		}
	}()

	if err := fn(context.WithValue(ctx, txKey{}, tx), tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return domain.E(domain.CodeInternal, "commit transaction: %v", err).WithCause(err)
	}
	committed = true
	return nil
}

// execer is the narrow interface repositories accept. Both *sql.DB and *sql.Tx
// satisfy it, so one repo implementation runs inside and outside a
// transaction, and a repository cannot accidentally reach for the wrong handle
// because it never holds one.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// readExec returns the transaction when ctx carries one, otherwise the reader
// pool. A read inside a transaction must use the transaction: issuing it on the
// read pool would return pre-transaction data, and (with the writer's single
// connection) issuing a write-side read on the writer handle would deadlock.
func (db *DB) readExec(ctx context.Context) execer {
	if tx, ok := InTx(ctx); ok {
		return tx
	}
	return db.reader
}

// writeExec returns the transaction when ctx carries one, otherwise the
// writer. Callers that need atomicity wrap several writes in WithTx.
func (db *DB) writeExec(ctx context.Context) execer {
	if tx, ok := InTx(ctx); ok {
		return tx
	}
	return db.writer
}

// Scan helpers keep driver-specific NULL handling inside the store package
// (§5.2). They are shared by repositories rather than repeated per column.

func nullString(v *string) sql.NullString {
	if v == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: *v, Valid: true}
}

func stringPtr(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	s := v.String
	return &s
}

func int64Ptr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

func nullInt64(v *int64) sql.NullInt64 {
	if v == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *v, Valid: true}
}

// isUniqueViolation reports whether err is a UNIQUE constraint failure. The
// driver does not expose a portable constraint name, so this is the one place
// that matches the message; repositories translate it to CodeConflict so
// callers never see a raw driver error.
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return containsFold(msg, "UNIQUE constraint failed") || containsFold(msg, "constraint failed: UNIQUE")
}

func containsFold(s, substr string) bool {
	if len(substr) > len(s) {
		return false
	}
	for i := 0; i+len(substr) <= len(s); i++ {
		match := true
		for j := 0; j < len(substr); j++ {
			a, b := s[i+j], substr[j]
			if 'A' <= a && a <= 'Z' {
				a += 'a' - 'A'
			}
			if 'A' <= b && b <= 'Z' {
				b += 'a' - 'A'
			}
			if a != b {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// wrapQueryError turns a driver failure into a typed error, preserving the
// cause. Query helpers use it so no raw error crosses the package boundary.
func wrapQueryError(op string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return domain.E(domain.CodeNotFound, "%s: no rows", op).WithCause(err)
	}
	return domain.E(domain.CodeInternal, "%s: %v", op, err).WithCause(err)
}
