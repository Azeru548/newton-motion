package sqlite

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"

	"newton/internal/domain"
)

// schemaFS embeds the migrations. They are part of the binary: a Newton build
// that cannot create its own library is not a build.
//
//go:embed schema/*.sql
var schemaFS embed.FS

// migration is one embedded file and its numeric version.
type migration struct {
	version int
	name    string
	sql     string
}

// LatestVersion is the schema version this binary understands. It is derived
// from the embedded files, so bumping the schema means adding a file, not
// editing a constant.
var latestVersion = mustLatestVersion()

func mustLatestVersion() int {
	migrations, err := loadMigrations(schemaFS)
	if err != nil {
		panic("sqlite: embedded migrations are invalid: " + err.Error())
	}
	return migrations[len(migrations)-1].version
}

// LatestVersion returns the number of the newest embedded migration.
func LatestVersion() int { return latestVersion }

// Migrate applies every pending migration, each in its own transaction
// together with its schema_version row (plan §7.2). Applying is idempotent:
// the second run finds nothing pending and changes nothing.
func (db *DB) Migrate(ctx context.Context) error {
	migrations, err := loadMigrations(schemaFS)
	if err != nil {
		return err
	}
	return db.migrate(ctx, migrations)
}

// migrate is the injectable form: tests pass a MapFS to exercise ordering and
// contiguity without editing the embedded set.
func (db *DB) migrate(ctx context.Context, migrations []migration) error {
	if len(migrations) == 0 {
		return domain.E(domain.CodeInternal, "no migrations are embedded")
	}
	if err := db.ensureSchemaTable(ctx); err != nil {
		return err
	}
	current, err := db.SchemaVersion(ctx)
	if err != nil {
		return err
	}
	newest := migrations[len(migrations)-1].version
	if current > newest {
		return domain.E(domain.CodeConfig,
			"database schema version %d is newer than this build supports (%d)", current, newest).
			WithHint("this library was created by a newer newton; upgrade newton instead of downgrading the database")
	}
	for _, m := range migrations {
		if m.version <= current {
			continue
		}
		if err := db.applyMigration(ctx, m); err != nil {
			return err
		}
	}
	return nil
}

// ensureSchemaTable creates the version table itself. It is not a migration:
// reading MAX(version) is what decides which migrations to run, so the table
// must exist before the first one. 0001_init.sql also declares it with
// IF NOT EXISTS, so the file remains the schema's written record.
func (db *DB) ensureSchemaTable(ctx context.Context) error {
	const ddl = `CREATE TABLE IF NOT EXISTS schema_version (
  version    INTEGER NOT NULL,
  applied_at INTEGER NOT NULL
)`
	if _, err := db.writer.ExecContext(ctx, ddl); err != nil {
		return domain.E(domain.CodeInternal, "create schema_version: %v", err).WithCause(err)
	}
	return nil
}

// applyMigration runs one file and records its version in the same
// transaction. SQLite has transactional DDL, so a syntax error halfway through
// leaves the database exactly as it was.
func (db *DB) applyMigration(ctx context.Context, m migration) error {
	return db.WithTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			return domain.E(domain.CodeInternal, "apply migration %s: %v", m.name, err).WithCause(err)
		}
		appliedAt := db.clock.Now().UnixMilli()
		return insertVersion(ctx, tx, m.version, appliedAt)
	})
}

func insertVersion(ctx context.Context, tx *sql.Tx, version int, appliedAt int64) error {
	const q = `INSERT INTO schema_version (version, applied_at) VALUES (?, ?)`
	if _, err := tx.ExecContext(ctx, q, version, appliedAt); err != nil {
		return domain.E(domain.CodeInternal, "record schema version %d: %v", version, err).WithCause(err)
	}
	return nil
}

// SchemaVersion returns the highest applied migration, or 0 for an empty
// library. A missing table reads as 0 rather than as an error, because that is
// exactly the state before Migrate creates it.
func (db *DB) SchemaVersion(ctx context.Context) (int, error) {
	var version int64
	err := db.readExec(ctx).QueryRowContext(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version)
	if err != nil {
		if isMissingTable(err) {
			return 0, nil
		}
		return 0, wrapQueryError("read schema version", err)
	}
	return int(version), nil
}

func isMissingTable(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "no such table")
}

// loadMigrations reads and validates every NNNN_name.sql in fsys. The numeric
// prefix is the version; files must start at 1 and be contiguous, because a
// gap means a migration was lost in review and applying the rest would build a
// schema nobody tested.
func loadMigrations(fsys fs.FS) ([]migration, error) {
	entries, err := fs.Glob(fsys, "schema/*.sql")
	if err != nil {
		return nil, domain.E(domain.CodeInternal, "list migrations: %v", err).WithCause(err)
	}
	if len(entries) == 0 {
		return nil, domain.E(domain.CodeInternal, "no migration files found")
	}
	paths := make([]string, 0, len(entries))
	for _, entry := range entries {
		paths = append(paths, entry)
	}
	sort.Strings(paths)

	migrations := make([]migration, 0, len(paths))
	for _, path := range paths {
		body, err := fs.ReadFile(fsys, path)
		if err != nil {
			return nil, domain.E(domain.CodeInternal, "read migration %s: %v", path, err).WithCause(err)
		}
		name := path[len("schema/"):]
		version, err := parseMigrationVersion(name)
		if err != nil {
			return nil, err
		}
		migrations = append(migrations, migration{version: version, name: name, sql: string(body)})
	}
	for i, m := range migrations {
		want := i + 1
		if m.version != want {
			return nil, domain.E(domain.CodeInternal,
				"migrations are not contiguous: %s has version %d, expected %d", m.name, m.version, want).
				WithHint("renumber the migration files so they run 1..n with no gaps")
		}
	}
	return migrations, nil
}

func parseMigrationVersion(name string) (int, error) {
	prefix, _, found := strings.Cut(name, "_")
	if !found {
		return 0, domain.E(domain.CodeInternal,
			"migration %s is not named NNNN_description.sql", name)
	}
	version, err := strconv.Atoi(prefix)
	if err != nil || version <= 0 {
		return 0, domain.E(domain.CodeInternal,
			"migration %s has no positive numeric prefix", name)
	}
	return version, nil
}

// MigrationNames returns the embedded migration file names, for doctor.
func MigrationNames() []string {
	migrations, err := loadMigrations(schemaFS)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(migrations))
	for _, m := range migrations {
		names = append(names, m.name)
	}
	return names
}

// String renders the migration set for diagnostics.
func (m migration) String() string { return fmt.Sprintf("%d:%s", m.version, m.name) }
