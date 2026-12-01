package sqlite

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"newton/internal/domain"
	"newton/internal/ports/fakes"
)

// fixedTime is the instant every store test stamps rows with, so created_at is
// an exact assertion rather than a range.
var fixedTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func testClock() *fakes.FixedClock { return fakes.NewFixedClock(fixedTime) }

// openTestDB opens a fresh library in a temp directory.
func openTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(context.Background(), Options{
		Path:  filepath.Join(t.TempDir(), "newton.db"),
		Clock: testClock(),
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return db
}

// migratedTestDB opens and migrates a fresh library.
func migratedTestDB(t *testing.T) *DB {
	t.Helper()
	db := openTestDB(t)
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return db
}

func TestOpenSetsEffectivePragmas(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	pragmas, err := db.Pragmas(ctx)
	if err != nil {
		t.Fatalf("Pragmas: %v", err)
	}
	for name, want := range map[string]string{
		"journal_mode": "wal",
		"foreign_keys": "1",
		"busy_timeout": "5000",
		"synchronous":  "1",
	} {
		if got := pragmas[name]; got != want {
			t.Errorf("pragma %s = %q, want %q", name, got, want)
		}
	}
	// The read pool must also enforce foreign keys, or a cascade delete on a
	// reader connection would silently orphan rows.
	var readerForeignKeys int64
	if err := db.reader.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&readerForeignKeys); err != nil {
		t.Fatalf("read reader pragma: %v", err)
	}
	if readerForeignKeys != 1 {
		t.Errorf("reader foreign_keys = %d, want 1", readerForeignKeys)
	}
}

func TestOpenRefusesMemoryDSN(t *testing.T) {
	_, err := Open(context.Background(), Options{Path: ":memory:", Clock: testClock()})
	if !errors.Is(err, domain.ErrInternal) {
		t.Fatalf("Open(:memory:) error = %v, want CodeInternal", err)
	}
}

func TestOpenRequiresClock(t *testing.T) {
	_, err := Open(context.Background(), Options{Path: filepath.Join(t.TempDir(), "x.db")})
	if !errors.Is(err, domain.ErrInternal) {
		t.Fatalf("Open without a clock = %v, want CodeInternal", err)
	}
}

func TestOpenCorruptFileFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "newton.db")
	if err := os.WriteFile(path, []byte(strings.Repeat("not a sqlite database", 64)), 0o644); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	_, err := Open(context.Background(), Options{Path: path, Clock: testClock()})
	if err == nil {
		t.Fatal("Open of a corrupt file succeeded")
	}
	if !errors.Is(err, domain.ErrInternal) {
		t.Fatalf("Open error = %v, want a typed error", err)
	}
}

func TestOpenMissingDirectoryFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "newton.db")
	if _, err := Open(context.Background(), Options{Path: path, Clock: testClock()}); err == nil {
		t.Fatal("Open in a missing directory succeeded")
	}
}

func TestDSNCarriesPerConnectionPragmas(t *testing.T) {
	reader := dsn("C:/tmp/x.db", false)
	for _, want := range []string{"busy_timeout(5000)", "foreign_keys(1)", "journal_mode(WAL)"} {
		if !strings.Contains(reader, want) {
			t.Errorf("reader DSN %q lacks %s", reader, want)
		}
	}
	if strings.Contains(reader, "_txlock") {
		t.Errorf("reader DSN must not force immediate transactions: %q", reader)
	}
	writer := dsn("C:/tmp/x.db", true)
	for _, want := range []string{"synchronous(NORMAL)", "_txlock=immediate"} {
		if !strings.Contains(writer, want) {
			t.Errorf("writer DSN %q lacks %s", writer, want)
		}
	}
	if !strings.HasPrefix(dsn("newton.db", false), "file:newton.db?") {
		t.Errorf("plain path DSN = %q", dsn("newton.db", false))
	}
}

func TestPathFor(t *testing.T) {
	if got, want := PathFor("/home/u/.newton"), filepath.Join("/home/u/.newton", "newton.db"); got != want {
		t.Fatalf("PathFor = %q, want %q", got, want)
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	db := openTestDB(t)
	if err := db.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}
