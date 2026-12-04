package sqlite

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"

	"newton/internal/domain"
)

func TestMigrateFromEmpty(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	if version, err := db.SchemaVersion(ctx); err != nil || version != 0 {
		t.Fatalf("empty library version = %d, %v; want 0", version, err)
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if version, err := db.SchemaVersion(ctx); err != nil || version != LatestVersion() {
		t.Fatalf("version after migrate = %d, %v; want %d", version, err, LatestVersion())
	}

	var rows, appliedAt int64
	if err := db.reader.QueryRowContext(ctx,
		`SELECT COUNT(*), MAX(applied_at) FROM schema_version`).Scan(&rows, &appliedAt); err != nil {
		t.Fatalf("read schema_version: %v", err)
	}
	// One row per applied migration, not one row total: the table is an audit
	// log, and 0002_reference_media.sql is a second migration.
	if rows != int64(LatestVersion()) {
		t.Fatalf("schema_version rows = %d, want %d (one per migration)", rows, LatestVersion())
	}
	if want := fixedTime.UnixMilli(); appliedAt != want {
		t.Fatalf("applied_at = %d, want the injected clock's %d", appliedAt, want)
	}
}

func TestMigrateCreatesFullBaseSchema(t *testing.T) {
	db := migratedTestDB(t)
	counts, err := db.TableCounts(context.Background())
	if err != nil {
		t.Fatalf("TableCounts: %v", err)
	}
	for _, table := range Tables {
		if _, ok := counts[table]; !ok {
			t.Errorf("table %s was not created by 0001_init.sql", table)
		}
	}
}

func TestMigrateIsIdempotent(t *testing.T) {
	db := migratedTestDB(t)
	ctx := context.Background()
	var before int64
	if err := db.reader.QueryRowContext(ctx,
		`SELECT MAX(applied_at) FROM schema_version`).Scan(&before); err != nil {
		t.Fatalf("read applied_at: %v", err)
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	var rows int64
	var after int64
	if err := db.reader.QueryRowContext(ctx,
		`SELECT COUNT(*), MAX(applied_at) FROM schema_version`).Scan(&rows, &after); err != nil {
		t.Fatalf("read schema_version: %v", err)
	}
	if rows != int64(LatestVersion()) {
		t.Fatalf("schema_version rows = %d after a second migrate, want %d", rows, LatestVersion())
	}
	if after != before {
		t.Fatalf("a no-op migrate rewrote applied_at: %d -> %d", before, after)
	}
}

func TestMigrateRefusesNewerDatabase(t *testing.T) {
	db := migratedTestDB(t)
	ctx := context.Background()
	if _, err := db.writer.ExecContext(ctx,
		`INSERT INTO schema_version (version, applied_at) VALUES (?, ?)`,
		LatestVersion()+1, fixedTime.UnixMilli()); err != nil {
		t.Fatalf("insert future version: %v", err)
	}
	err := db.Migrate(ctx)
	if !errors.Is(err, domain.ErrConfig) {
		t.Fatalf("Migrate on a newer database = %v, want CodeConfig", err)
	}
	var typed *domain.Error
	if !errors.As(err, &typed) || typed.Hint == "" {
		t.Fatalf("error = %v, want a hint telling the user to upgrade", err)
	}
}

func TestMigrateAppliesEachFileInOneTransaction(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	migrations := []migration{
		{version: 1, name: "0001_a.sql", sql: `CREATE TABLE a (x INTEGER NOT NULL)`},
		{version: 2, name: "0002_b.sql", sql: `
			CREATE TABLE b (x INTEGER NOT NULL);
			INSERT INTO does_not_exist (x) VALUES (1);`},
	}
	err := db.migrate(ctx, migrations)
	if err == nil {
		t.Fatal("a migration with a bad statement succeeded")
	}
	if version, err := db.SchemaVersion(ctx); err != nil || version != 1 {
		t.Fatalf("version after a failed migration = %d, %v; want 1", version, err)
	}
	// The first statement of the failed file must have rolled back with it.
	var count int64
	if err := db.reader.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'b'`).Scan(&count); err != nil {
		t.Fatalf("inspect sqlite_master: %v", err)
	}
	if count != 0 {
		t.Fatal("table b survived its failed migration; the file was not applied atomically")
	}
}

func TestLoadMigrationsRejectsGaps(t *testing.T) {
	fsys := fstest.MapFS{
		"schema/0001_init.sql": {Data: []byte("SELECT 1;")},
		"schema/0003_late.sql": {Data: []byte("SELECT 1;")},
	}
	if _, err := loadMigrations(fsys); !errors.Is(err, domain.ErrInternal) {
		t.Fatalf("loadMigrations with a gap = %v, want CodeInternal", err)
	}
}

func TestLoadMigrationsRejectsBadNames(t *testing.T) {
	for _, name := range []string{"schema/init.sql", "schema/0000_init.sql", "schema/xx_init.sql"} {
		fsys := fstest.MapFS{name: {Data: []byte("SELECT 1;")}}
		if _, err := loadMigrations(fsys); err == nil {
			t.Errorf("loadMigrations accepted %s", name)
		}
	}
}

func TestLoadMigrationsEmpty(t *testing.T) {
	if _, err := loadMigrations(fstest.MapFS{}); err == nil {
		t.Fatal("loadMigrations accepted an empty set")
	}
}

func TestEmbeddedMigrations(t *testing.T) {
	if LatestVersion() < 1 {
		t.Fatalf("LatestVersion = %d, want at least 1", LatestVersion())
	}
	names := MigrationNames()
	if len(names) == 0 || names[0] != "0001_init.sql" {
		t.Fatalf("MigrationNames = %v, want 0001_init.sql first", names)
	}
}

func TestProjectIndexIsCaseInsensitive(t *testing.T) {
	db := migratedTestDB(t)
	var sql string
	if err := db.reader.QueryRowContext(context.Background(),
		`SELECT sql FROM sqlite_master WHERE name = 'project_name_uq'`).Scan(&sql); err != nil {
		t.Fatalf("read index: %v", err)
	}
	if want := "COLLATE NOCASE"; !contains(sql, want) {
		t.Fatalf("project_name_uq = %q, want %s", sql, want)
	}
}

func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
