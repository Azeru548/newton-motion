// Package sqlite is Newton's concrete store: `database/sql` over
// modernc.org/sqlite, hand-written SQL, explicit row↔domain mapping, and the
// transaction rules of NEWTON_ARCHITECTURE.md §14.2 enforced by the package
// rather than by discipline.
//
// Two handles share one file: a read pool and a single writer. WAL lets
// readers run while one writer commits, which is the throughput the pipeline
// needs without serialising every read behind the write lock.
//
// There is no Store port (§6): app consumes *DB directly, and a fake is only
// worth introducing when a second implementation exists.
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"newton/internal/domain"
	"newton/internal/ports"
)

// driverName is the database/sql driver registered by modernc.org/sqlite.
const driverName = "sqlite"

// busyTimeoutMS is how long SQLite waits on a locked file before returning
// SQLITE_BUSY (§14.2). It is a per-connection pragma, so it must be in the
// DSN: a one-off Exec would only configure whichever connection ran it.
const busyTimeoutMS = 5000

// Options configures Open.
type Options struct {
	// Path is the database file. "file:" URIs are accepted as-is; a plain
	// filesystem path is converted to one. ":memory:" is refused: it hides
	// WAL and pragma behaviour, which is half of what the store tests assert.
	Path string
	// Clock stamps schema_version.applied_at. It is required: timestamps
	// come from the injected clock, never from time.Now (§2.3).
	Clock ports.Clock
}

// DB is an open library: a read pool, a single writer, and the path they
// share. It is safe for concurrent use.
type DB struct {
	path   string
	reader *sql.DB
	writer *sql.DB
	clock  ports.Clock
}

var _ interface {
	Close() error
	WithTx(context.Context, func(context.Context, *sql.Tx) error) error
} = (*DB)(nil)

// Open opens both handles, verifies the effective pragmas and returns the DB.
// It does not migrate and does not create directories: `config.Paths` decides
// where state lives, and a caller that only reads should not mutate the tree.
func Open(ctx context.Context, opts Options) (*DB, error) {
	if opts.Path == "" {
		return nil, domain.E(domain.CodeInternal, "open database: no path given")
	}
	if opts.Clock == nil {
		return nil, domain.E(domain.CodeInternal, "open database: no clock given")
	}
	if opts.Path == ":memory:" {
		return nil, domain.E(domain.CodeInternal, "open database: in-memory DSNs are refused").
			WithHint("tests and the application both need a real file to exercise WAL")
	}

	reader, err := openHandle(dsn(opts.Path, false))
	if err != nil {
		return nil, err
	}
	writer, err := openHandle(dsn(opts.Path, true))
	if err != nil {
		_ = reader.Close()
		return nil, err
	}

	db := &DB{path: opts.Path, reader: reader, writer: writer, clock: opts.Clock}
	if err := db.verifyPragmas(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func openHandle(dsn string) (*sql.DB, error) {
	handle, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, domain.E(domain.CodeInternal, "open database: %v", err).WithCause(err)
	}
	if strings.Contains(dsn, "_txlock=immediate") {
		// The writer: one connection, because the whole point of the
		// single-writer handle is that no second connection can exist.
		handle.SetMaxOpenConns(1)
		handle.SetMaxIdleConns(1)
	} else {
		readers := runtime.NumCPU()
		if readers < 1 {
			readers = 1
		}
		handle.SetMaxOpenConns(readers)
		handle.SetMaxIdleConns(readers)
	}
	handle.SetConnMaxLifetime(0)
	return handle, nil
}

// dsn builds the connection string. The writer adds synchronous=NORMAL and
// _txlock=immediate: immediate makes WithTx start with BEGIN IMMEDIATE, so a
// read→write upgrade cannot hit SQLITE_BUSY_SNAPSHOT under a concurrent reader.
func dsn(path string, writer bool) string {
	params := []string{
		"_pragma=busy_timeout(" + strconv.Itoa(busyTimeoutMS) + ")",
		"_pragma=foreign_keys(1)",
		"_pragma=journal_mode(WAL)",
	}
	if writer {
		params = append(params, "_pragma=synchronous(NORMAL)", "_txlock=immediate")
	}
	base := path
	if !strings.HasPrefix(path, "file:") {
		base = "file:" + filepath.ToSlash(path)
	}
	separator := "?"
	if strings.Contains(base, "?") {
		separator = "&"
	}
	return base + separator + strings.Join(params, "&")
}

// verifyPragmas reads the effective values back. A network share can refuse
// WAL silently; discovering that at ingest time instead of at open time is the
// failure this check exists to prevent. A pragma that is off means the DSN is
// wrong, so it is an internal error, not a warning.
func (db *DB) verifyPragmas(ctx context.Context) error {
	journal, err := db.pragmaText(ctx, db.writer, "journal_mode")
	if err != nil {
		return err
	}
	if !strings.EqualFold(journal, "wal") {
		return domain.E(domain.CodeInternal, "database journal_mode is %q, want wal", journal).
			WithHint("check that the library file is on a local, writable filesystem")
	}
	checks := []struct {
		name string
		want int64
	}{
		{"foreign_keys", 1},
		{"busy_timeout", busyTimeoutMS},
		{"synchronous", 1}, // NORMAL
	}
	for _, check := range checks {
		got, err := db.pragmaInt(ctx, db.writer, check.name)
		if err != nil {
			return err
		}
		if got != check.want {
			return domain.E(domain.CodeInternal,
				"database pragma %s is %d, want %d", check.name, got, check.want)
		}
	}
	return nil
}

func (db *DB) pragmaText(ctx context.Context, handle *sql.DB, name string) (string, error) {
	var value string
	if err := handle.QueryRowContext(ctx, "PRAGMA "+name).Scan(&value); err != nil {
		return "", domain.E(domain.CodeInternal, "read pragma %s: %v", name, err).WithCause(err)
	}
	return value, nil
}

func (db *DB) pragmaInt(ctx context.Context, handle *sql.DB, name string) (int64, error) {
	var value int64
	if err := handle.QueryRowContext(ctx, "PRAGMA "+name).Scan(&value); err != nil {
		return 0, domain.E(domain.CodeInternal, "read pragma %s: %v", name, err).WithCause(err)
	}
	return value, nil
}

// Path returns the database file path as given to Open.
func (db *DB) Path() string { return db.path }

// QueryContext runs a read on the reader pool or the transaction carried by
// ctx. It exists for derived-index adapters that own tables outside the
// repositories.
func (db *DB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return db.readExec(ctx).QueryContext(ctx, query, args...)
}

// ExecContext runs a write on the single writer or the transaction carried by
// ctx. Derived-index adapters use WithTx for schema and batch changes.
func (db *DB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return db.writeExec(ctx).ExecContext(ctx, query, args...)
}

// Clock returns the clock the store stamps rows with.
func (db *DB) Clock() ports.Clock { return db.clock }

// Close closes both handles, reporting the first failure.
func (db *DB) Close() error {
	var problems []error
	if db.reader != nil {
		if err := db.reader.Close(); err != nil {
			problems = append(problems, err)
		}
		db.reader = nil
	}
	if db.writer != nil {
		if err := db.writer.Close(); err != nil {
			problems = append(problems, err)
		}
		db.writer = nil
	}
	if len(problems) > 0 {
		return domain.E(domain.CodeInternal, "close database: %v", errors.Join(problems...)).
			WithCause(errors.Join(problems...))
	}
	return nil
}

// PathFor builds the library file path for a state directory. It exists so the
// "one canonical file name" decision lives in one place.
func PathFor(home string) string { return filepath.Join(home, "newton.db") }

// String renders the database for logs without exposing rows.
func (db *DB) String() string { return fmt.Sprintf("sqlite(%s)", db.path) }
