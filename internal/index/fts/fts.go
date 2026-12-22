// Package fts owns Newton's derived full-text search table. The table and its
// owner mapping are dropped and rebuilt freely: segment observations remain the
// system of record. Writes are explicit, with no SQLite triggers, so a search
// never changes itself and rebuild is deterministic.
package fts

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"unicode"

	"newton/internal/domain"
	"newton/internal/store/sqlite"
)

// Doc is one owner's searchable text.
type Doc struct {
	OwnerKind string
	OwnerID   string
	Text      string
}

// Hit is one ranked owner. Score is positive, higher is better.
type Hit struct {
	OwnerID string
	Score   float64
	Rank    int
}

// Index is a derived FTS5 index over sqlite.
type Index struct {
	db     *sqlite.DB
	mu     sync.Mutex
	ready  bool
	closed bool
}

// New returns an index over db. Ensure creates its tables lazily.
func New(db *sqlite.DB) *Index { return &Index{db: db} }

// Ensure creates search_doc and its mapping table when absent. This is
// idempotent and safe to call before every operation.
func (i *Index) Ensure(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return domain.E(domain.CodeCanceled, "search index: context done").WithCause(err)
	}
	i.mu.Lock()
	if i.ready {
		i.mu.Unlock()
		return nil
	}
	i.mu.Unlock()
	err := i.db.WithTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		const ddl = `
CREATE VIRTUAL TABLE IF NOT EXISTS search_doc USING fts5(
  body,
  tokenize = 'unicode61 remove_diacritics 2'
);
CREATE TABLE IF NOT EXISTS search_map (
  search_id  INTEGER PRIMARY KEY AUTOINCREMENT,
  owner_kind TEXT NOT NULL,
  owner_id   TEXT NOT NULL,
  body       TEXT NOT NULL,
  UNIQUE(owner_kind, owner_id)
);`
		if _, err := i.db.ExecContext(ctx, ddl); err != nil {
			return domain.E(domain.CodeInternal, "create search index: %v", err).WithCause(err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	i.mu.Lock()
	i.ready = true
	i.mu.Unlock()
	return nil
}

// Upsert replaces the searchable text for each owner. Empty text is stored so
// an owner remains present with no matches rather than leaving a stale row.
func (i *Index) Upsert(ctx context.Context, docs []Doc) error {
	if err := i.Ensure(ctx); err != nil {
		return err
	}
	if len(docs) == 0 {
		return nil
	}
	return i.db.WithTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		for _, doc := range docs {
			if strings.TrimSpace(doc.OwnerID) == "" || strings.TrimSpace(doc.OwnerKind) == "" {
				return domain.E(domain.CodeValidation, "search index: owner kind and id are required")
			}
			if err := i.deleteOne(ctx, doc.OwnerKind, doc.OwnerID); err != nil {
				return err
			}
			res, err := i.db.ExecContext(ctx,
				`INSERT INTO search_map(owner_kind, owner_id, body) VALUES (?, ?, ?)`,
				doc.OwnerKind, doc.OwnerID, doc.Text)
			if err != nil {
				return domain.E(domain.CodeInternal, "insert search mapping for %s: %v", doc.OwnerID, err).WithCause(err)
			}
			id, err := res.LastInsertId()
			if err != nil {
				return domain.E(domain.CodeInternal, "read search row id: %v", err).WithCause(err)
			}
			if _, err := i.db.ExecContext(ctx, `INSERT INTO search_doc(rowid, body) VALUES (?, ?)`, id, doc.Text); err != nil {
				return domain.E(domain.CodeInternal, "insert search document for %s: %v", doc.OwnerID, err).WithCause(err)
			}
		}
		return nil
	})
}

// Delete removes owners from both tables. An empty list is a no-op.
func (i *Index) Delete(ctx context.Context, ownerKind string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	if err := i.Ensure(ctx); err != nil {
		return err
	}
	return i.db.WithTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		for _, id := range ids {
			if err := i.deleteOne(ctx, ownerKind, id); err != nil {
				return err
			}
		}
		return nil
	})
}

func (i *Index) deleteOne(ctx context.Context, ownerKind, ownerID string) error {
	rows, err := i.db.QueryContext(ctx,
		`SELECT search_id FROM search_map WHERE owner_kind = ? AND owner_id = ?`, ownerKind, ownerID)
	if err != nil {
		return domain.E(domain.CodeInternal, "lookup search mapping: %v", err).WithCause(err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return domain.E(domain.CodeInternal, "scan search mapping: %v", err).WithCause(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return domain.E(domain.CodeInternal, "read search mapping: %v", err).WithCause(err)
	}
	_ = rows.Close()
	for _, id := range ids {
		if _, err := i.db.ExecContext(ctx, `DELETE FROM search_doc WHERE rowid = ?`, id); err != nil {
			return domain.E(domain.CodeInternal, "delete search document: %v", err).WithCause(err)
		}
	}
	if _, err := i.db.ExecContext(ctx,
		`DELETE FROM search_map WHERE owner_kind = ? AND owner_id = ?`, ownerKind, ownerID); err != nil {
		return domain.E(domain.CodeInternal, "delete search mapping: %v", err).WithCause(err)
	}
	return nil
}

// Rebuild replaces the whole index from docs.
func (i *Index) Rebuild(ctx context.Context, docs []Doc) error {
	if err := i.Ensure(ctx); err != nil {
		return err
	}
	if err := i.db.WithTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		if _, err := i.db.ExecContext(ctx, `DELETE FROM search_doc`); err != nil {
			return err
		}
		if _, err := i.db.ExecContext(ctx, `DELETE FROM search_map`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		return domain.E(domain.CodeInternal, "clear search index: %v", err).WithCause(err)
	}
	return i.Upsert(ctx, docs)
}

// Query runs an FTS5 MATCH over quoted terms. When allowed is non-nil only
// those owner ids are returned; an empty allowed slice returns no hits.
func (i *Index) Query(ctx context.Context, ownerKind, query string, allowed []string, k int) ([]Hit, error) {
	if err := ctx.Err(); err != nil {
		return nil, domain.E(domain.CodeCanceled, "search index: context done").WithCause(err)
	}
	if allowed != nil && len(allowed) == 0 {
		return nil, nil
	}
	if k <= 0 {
		k = 10
	}
	if k > 100 {
		k = 100
	}
	match := ftsQuery(query)
	if match == "" {
		return nil, nil
	}
	if err := i.Ensure(ctx); err != nil {
		return nil, err
	}
	allowedSet := map[string]bool(nil)
	if allowed != nil {
		allowedSet = make(map[string]bool, len(allowed))
		for _, id := range allowed {
			allowedSet[id] = true
		}
	}
	const q = `SELECT m.owner_id, bm25(search_doc) AS score
		FROM search_doc JOIN search_map m ON m.search_id = search_doc.rowid
		WHERE search_doc MATCH ? AND m.owner_kind = ?
		ORDER BY score LIMIT ?`
	limit := k * 8
	if len(allowedSet) > 0 && len(allowedSet) < limit {
		limit = len(allowedSet)
	}
	if limit < k*4 {
		limit = k * 4
	}
	rows, err := i.db.QueryContext(ctx, q, match, ownerKind, limit)
	if err != nil {
		return nil, domain.E(domain.CodeInternal, "search query: %v", err).WithCause(err)
	}
	defer rows.Close()
	var hits []Hit
	for rows.Next() {
		var id string
		var bm float64
		if err := rows.Scan(&id, &bm); err != nil {
			return nil, domain.E(domain.CodeInternal, "scan search hit: %v", err).WithCause(err)
		}
		if allowedSet != nil && !allowedSet[id] {
			continue
		}
		hits = append(hits, Hit{OwnerID: id, Score: -bm})
		if len(hits) >= k {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, domain.E(domain.CodeInternal, "read search hits: %v", err).WithCause(err)
	}
	for idx := range hits {
		hits[idx].Rank = idx + 1
	}
	return hits, nil
}

// Stats reports the number of indexed owners and returns the SQLite table
// count for doctor.
func (i *Index) Stats(ctx context.Context) (int, error) {
	if err := i.Ensure(ctx); err != nil {
		return 0, err
	}
	var n int64
	rows, err := i.db.QueryContext(ctx, `SELECT COUNT(*) FROM search_map`)
	if err != nil {
		return 0, domain.E(domain.CodeInternal, "count search documents: %v", err).WithCause(err)
	}
	defer rows.Close()
	if rows.Next() {
		if err := rows.Scan(&n); err != nil {
			return 0, domain.E(domain.CodeInternal, "scan search count: %v", err).WithCause(err)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, domain.E(domain.CodeInternal, "read search count: %v", err).WithCause(err)
	}
	return int(n), nil
}

// ftsQuery keeps letters and digits, quotes each token and joins with OR so a
// natural-language query recalls documents containing any meaningful term.
// FTS operators in user input never reach MATCH syntax unquoted.
func ftsQuery(query string) string {
	fields := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	seen := map[string]bool{}
	var terms []string
	for _, f := range fields {
		if f == "" || seen[f] {
			continue
		}
		seen[f] = true
		terms = append(terms, `"`+strings.ReplaceAll(f, `"`, `""`)+`"`)
		if len(terms) >= 32 {
			break
		}
	}
	return strings.Join(terms, " OR ")
}
