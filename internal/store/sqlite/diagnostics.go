package sqlite

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"newton/internal/domain"
)

// Tables lists the base tables created by 0001_init.sql. Derived tables
// (search_doc, vec_d*) are absent on purpose: they belong to the index
// adapters. Doctor reports counts only for tables that exist.
var Tables = []string{
	"project", "reference", "segment", "observation", "embedding",
	"recipe", "storyboard", "approval", "render", "job", "stage_run",
}

// IntegrityCheck runs PRAGMA integrity_check and returns an error describing
// the first problems when the database is not "ok". Doctor maps it to a failed
// `database` check; a corrupt file must never be reported as healthy.
func (db *DB) IntegrityCheck(ctx context.Context) error {
	rows, err := db.reader.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		return wrapQueryError("integrity check", err)
	}
	defer rows.Close()

	var problems []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return wrapQueryError("integrity check", err)
		}
		if !strings.EqualFold(strings.TrimSpace(line), "ok") {
			problems = append(problems, line)
		}
	}
	if err := rows.Err(); err != nil {
		return wrapQueryError("integrity check", err)
	}
	if len(problems) > 0 {
		return domain.E(domain.CodeInternal, "integrity_check reported %d problem(s)", len(problems)).
			WithDetail("%s", strings.Join(problems, "; "))
	}
	return nil
}

// TableCounts returns the row count of every base table that exists. A library
// migrated by an older schema simply lacks some rows from the map; doctor
// reports the missing tables as an empty count rather than failing.
func (db *DB) TableCounts(ctx context.Context) (map[string]int64, error) {
	counts := make(map[string]int64, len(Tables))
	for _, table := range Tables {
		var exists bool
		const existsQuery = `SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?)`
		if err := db.reader.QueryRowContext(ctx, existsQuery, table).Scan(&exists); err != nil {
			return nil, wrapQueryError("table count", err)
		}
		if !exists {
			continue
		}
		// Table names come from the constant list above, never from input.
		var count int64
		if err := db.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM "`+table+`"`).Scan(&count); err != nil {
			return nil, wrapQueryError("table count", err)
		}
		counts[table] = count
	}
	return counts, nil
}

// Pragmas reports the effective connection pragmas doctor asserts. Values are
// read from the writer, which is the handle whose DSN carries synchronous and
// the immediate transaction mode.
func (db *DB) Pragmas(ctx context.Context) (map[string]string, error) {
	out := make(map[string]string, 4)
	text, err := db.pragmaText(ctx, db.writer, "journal_mode")
	if err != nil {
		return nil, err
	}
	out["journal_mode"] = text
	for _, name := range []string{"foreign_keys", "busy_timeout", "synchronous"} {
		value, err := db.pragmaInt(ctx, db.writer, name)
		if err != nil {
			return nil, err
		}
		out[name] = formatInt(value)
	}
	out["schema_version"] = ""
	if version, err := db.SchemaVersion(ctx); err == nil {
		out["schema_version"] = formatInt(int64(version))
	}
	return out, nil
}

// LiveBlobRefs returns the blob references the database considers live
// (decision A6). Liveness is derived from reference.sha256 and from the
// artifacts each stage recorded in stage_run.artifact_json, never stored as a
// refcount: `store/blob` GC takes this set as its predicate, so a refcount
// column cannot drift.
func (db *DB) LiveBlobRefs(ctx context.Context) ([]domain.BlobRef, error) {
	refs, err := db.liveSourceBlobs(ctx)
	if err != nil {
		return nil, err
	}
	artifacts, err := db.artifactBlobRefs(ctx, db.reader)
	if err != nil {
		return nil, err
	}
	qaSheets, err := db.qaBlobRefs(ctx)
	if err != nil {
		return nil, err
	}
	seen := make(map[domain.BlobRef]bool, len(refs)+len(artifacts)+len(qaSheets))
	merged := append(refs, artifacts...)
	merged = append(merged, qaSheets...)
	out := merged[:0]
	for _, ref := range merged {
		if seen[ref] {
			continue
		}
		seen[ref] = true
		out = append(out, ref)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Hex() < out[j].Hex() })
	return out, nil
}

// qaBlobRefs returns contact sheets stored by QA reports. They live inside
// report_json rather than a column, so garbage collection parses just that
// field; an unreadable report must not let its artifact be deleted.
func (db *DB) qaBlobRefs(ctx context.Context) ([]domain.BlobRef, error) {
	rows, err := db.reader.QueryContext(ctx, `SELECT report_json FROM qa_report`)
	if err != nil {
		if isMissingTable(err) {
			return nil, nil
		}
		return nil, wrapQueryError("list qa blob refs", err)
	}
	defer rows.Close()
	var refs []domain.BlobRef
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, wrapQueryError("scan qa blob refs", err)
		}
		var report struct {
			ContactSheet *domain.QAContactSheet `json:"contact_sheet"`
		}
		if err := json.Unmarshal([]byte(raw), &report); err != nil {
			return nil, domain.E(domain.CodeInternal, "decode qa report for GC: %v", err).WithCause(err)
		}
		if report.ContactSheet == nil {
			continue
		}
		ref, err := domain.ParseBlobRef(report.ContactSheet.SHA256, report.ContactSheet.Bytes)
		if err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapQueryError("list qa blob refs", err)
	}
	return refs, nil
}

// liveSourceBlobs returns the registered source files.
func (db *DB) liveSourceBlobs(ctx context.Context) ([]domain.BlobRef, error) {
	const q = `SELECT DISTINCT sha256, bytes FROM reference`
	rows, err := db.reader.QueryContext(ctx, q)
	if err != nil {
		if isMissingTable(err) {
			return nil, nil
		}
		return nil, wrapQueryError("list live blobs", err)
	}
	defer rows.Close()

	var refs []domain.BlobRef
	for rows.Next() {
		var (
			hex  string
			size int64
		)
		if err := rows.Scan(&hex, &size); err != nil {
			return nil, wrapQueryError("list live blobs", err)
		}
		ref, err := domain.ParseBlobRef(hex, size)
		if err != nil {
			// A corrupt digest is a data problem, not a reason to skip GC
			// safety: return it so doctor can report it.
			return nil, err
		}
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapQueryError("list live blobs", err)
	}
	return refs, nil
}

func formatInt(v int64) string {
	// Small helper keeps diagnostics free of a strconv import elsewhere.
	if v == 0 {
		return "0"
	}
	negative := v < 0
	if negative {
		v = -v
	}
	var digits [20]byte
	i := len(digits)
	for v > 0 {
		i--
		digits[i] = byte('0' + v%10)
		v /= 10
	}
	if negative {
		i--
		digits[i] = '-'
	}
	return string(digits[i:])
}
