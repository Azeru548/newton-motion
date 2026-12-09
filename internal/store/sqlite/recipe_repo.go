package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"newton/internal/domain"
)

// RecipeFilter narrows recipe retrieval. Zero values mean "any". ProjectID
// matches project-scoped recipes and, when IncludeGlobal is true, shared ones.
type RecipeFilter struct {
	ProjectID     domain.ProjectID
	IncludeGlobal bool
	Category      domain.RecipeCategory
	Intent        string
	Status        domain.RecipeStatus
	NamePrefix    string
	MaxDurationMS int64
	IDs           []string
	Limit         int
	Offset        int
}

// RecipeVersion is one immutable stored revision.
type RecipeVersion struct {
	RecipeID    domain.RecipeID
	Version     string
	ContentHash string
	Status      domain.RecipeStatus
	Document    json.RawMessage
	Findings    []domain.RecipeFinding
	CreatedAt   domain.Millis
}

// RecipeRepo persists recipe metadata and every document revision.
type RecipeRepo struct {
	db *DB
}

// Recipes returns the recipe repository.
func (db *DB) Recipes() *RecipeRepo { return &RecipeRepo{db: db} }

// Save stores a recipe. An unchanged content hash updates metadata only; a
// changed document appends a version and bumps PATCH. The caller's Version is
// updated to the stored value.
func (r *RecipeRepo) Save(ctx context.Context, recipe *domain.Recipe) (created, bumped bool, err error) {
	if recipe == nil {
		return false, false, domain.E(domain.CodeInternal, "save recipe: nil recipe")
	}
	if recipe.ID.IsZero() || strings.TrimSpace(recipe.Name) == "" {
		return false, false, domain.E(domain.CodeValidation, "recipe: id and name are required")
	}
	if !recipe.Status.Valid() || !recipe.Origin.Valid() {
		return false, false, domain.E(domain.CodeValidation,
			"recipe %s: invalid status %q or origin %q", recipe.ID, recipe.Status, recipe.Origin)
	}
	if _, err := domain.VersionParts(recipe.Version); err != nil {
		return false, false, domain.E(domain.CodeValidation, "recipe %s: %v", recipe.ID, err).WithCause(err)
	}
	if len(recipe.ContentHash) != 64 {
		return false, false, domain.E(domain.CodeValidation,
			"recipe %s: content hash must be a 64-character digest", recipe.ID)
	}
	document, err := json.Marshal(recipe.Document)
	if err != nil {
		return false, false, domain.E(domain.CodeInternal, "encode recipe %s: %v", recipe.ID, err).WithCause(err)
	}
	provenance, err := json.Marshal(recipe.Provenance)
	if err != nil {
		return false, false, domain.E(domain.CodeInternal, "encode provenance for %s: %v", recipe.ID, err).WithCause(err)
	}
	intent := recipe.IntentTags
	if intent == nil {
		intent = recipe.Document.Intent
	}
	intentJSON, err := json.Marshal(intent)
	if err != nil {
		return false, false, domain.E(domain.CodeInternal, "encode intent for %s: %v", recipe.ID, err).WithCause(err)
	}
	findings, err := json.Marshal(recipe.Findings)
	if err != nil {
		return false, false, domain.E(domain.CodeInternal, "encode findings for %s: %v", recipe.ID, err).WithCause(err)
	}
	var project any
	if !recipe.ProjectID.IsZero() {
		project = recipe.ProjectID.String()
	}

	err = r.db.WithTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		var existingVersion, existingHash, existingStatus string
		err := r.db.readExec(ctx).QueryRowContext(ctx,
			`SELECT version, COALESCE(content_hash, ''), status FROM recipe WHERE id = ?`,
			recipe.ID.String()).Scan(&existingVersion, &existingHash, &existingStatus)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			created = true
			if _, err := r.db.writeExec(ctx).ExecContext(ctx,
				`INSERT INTO recipe
				 (id, project_id, name, intent_tags, schema_version, document_json, duration_ms,
				  provenance_json, usage_count, origin, created_at, version, category, status,
				  content_hash, findings_json, updated_at)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?, ?, ?)`,
				recipe.ID.String(), project, recipe.Name, string(intentJSON),
				recipe.SchemaVersion, string(document), int64(recipe.DurationMS),
				string(provenance), string(recipe.Origin), int64(recipe.CreatedAt),
				recipe.Version, string(recipe.Category), string(recipe.Status),
				recipe.ContentHash, string(findings), int64(recipe.UpdatedAt),
			); err != nil {
				return domain.E(domain.CodeInternal, "insert recipe %s: %v", recipe.ID, err).WithCause(err)
			}
		case err != nil:
			return wrapQueryError("read recipe", err)
		case existingHash == recipe.ContentHash:
			// Metadata-only update. Content hash is the identity of a revision;
			// an identical document must not create a version or overwrite a
			// promotion (re-running the miner is not a status change).
			recipe.Version = existingVersion
			recipe.Status = domain.RecipeStatus(existingStatus)
			if _, err := r.db.writeExec(ctx).ExecContext(ctx,
				`UPDATE recipe SET project_id = ?, name = ?, intent_tags = ?, schema_version = ?,
				 document_json = ?, duration_ms = ?, provenance_json = ?, origin = ?,
				 category = ?, status = ?, findings_json = ?, updated_at = ? WHERE id = ?`,
				project, recipe.Name, string(intentJSON), recipe.SchemaVersion,
				string(document), int64(recipe.DurationMS), string(provenance), string(recipe.Origin),
				string(recipe.Category), string(recipe.Status), string(findings),
				int64(recipe.UpdatedAt), recipe.ID.String(),
			); err != nil {
				return domain.E(domain.CodeInternal, "update recipe %s: %v", recipe.ID, err).WithCause(err)
			}
		default:
			parts, err := domain.VersionParts(existingVersion)
			if err != nil {
				return domain.E(domain.CodeInternal, "recipe %s has an invalid stored version: %v", recipe.ID, err)
			}
			parts[2]++
			recipe.Version = fmt.Sprintf("%d.%d.%d", parts[0], parts[1], parts[2])
			bumped = true
			if _, err := r.db.writeExec(ctx).ExecContext(ctx,
				`UPDATE recipe SET project_id = ?, name = ?, intent_tags = ?, schema_version = ?,
				 document_json = ?, duration_ms = ?, provenance_json = ?, origin = ?,
				 category = ?, status = ?, content_hash = ?, findings_json = ?, version = ?,
				 updated_at = ? WHERE id = ?`,
				project, recipe.Name, string(intentJSON), recipe.SchemaVersion,
				string(document), int64(recipe.DurationMS), string(provenance), string(recipe.Origin),
				string(recipe.Category), string(recipe.Status), recipe.ContentHash, string(findings),
				recipe.Version, int64(recipe.UpdatedAt), recipe.ID.String(),
			); err != nil {
				return domain.E(domain.CodeInternal, "update recipe %s: %v", recipe.ID, err).WithCause(err)
			}
		}
		_, err = r.db.writeExec(ctx).ExecContext(ctx,
			`INSERT INTO recipe_version (recipe_id, version, document_json, content_hash, status, findings_json, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (recipe_id, version) DO NOTHING`,
			recipe.ID.String(), recipe.Version, string(document), recipe.ContentHash,
			string(recipe.Status), string(findings), int64(recipe.UpdatedAt),
		)
		if err != nil {
			return domain.E(domain.CodeInternal, "store recipe version %s@%s: %v", recipe.ID, recipe.Version, err).WithCause(err)
		}
		return nil
	})
	return created, bumped, err
}

// Get loads a recipe at its current version, or one explicit revision.
func (r *RecipeRepo) Get(ctx context.Context, id domain.RecipeID, version string) (domain.Recipe, error) {
	const q = `SELECT id, project_id, name, intent_tags, schema_version, duration_ms,
		provenance_json, usage_count, origin, created_at, version, category, status,
		content_hash, updated_at FROM recipe WHERE id = ?`
	row := r.db.readExec(ctx).QueryRowContext(ctx, q, id.String())
	recipe, err := scanRecipeRow(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Recipe{}, domain.E(domain.CodeNotFound, "recipe %s does not exist", id)
		}
		return domain.Recipe{}, err
	}
	if version == "" {
		version = recipe.Version
	}
	recipe.Version = version
	var document, findings string
	err = r.db.readExec(ctx).QueryRowContext(ctx,
		`SELECT document_json, content_hash, status, COALESCE(findings_json, ''), created_at
		 FROM recipe_version WHERE recipe_id = ? AND version = ?`,
		id.String(), version).Scan(&document, &recipe.ContentHash, &recipe.Status, &findings, &recipe.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Recipe{}, domain.E(domain.CodeNotFound, "recipe %s has no version %s", id, version)
		}
		return domain.Recipe{}, wrapQueryError("read recipe version", err)
	}
	if err := json.Unmarshal([]byte(document), &recipe.Document); err != nil {
		return domain.Recipe{}, domain.E(domain.CodeInternal, "decode recipe document: %v", err).WithCause(err)
	}
	if findings != "" {
		if err := json.Unmarshal([]byte(findings), &recipe.Findings); err != nil {
			return domain.Recipe{}, domain.E(domain.CodeInternal, "decode recipe findings: %v", err).WithCause(err)
		}
	}
	return recipe, nil
}

// List returns current recipe rows matching the filter, newest first.
func (r *RecipeRepo) List(ctx context.Context, f RecipeFilter) ([]domain.Recipe, error) {
	query := recipeSelect + ` WHERE 1=1`
	var args []any
	if !f.ProjectID.IsZero() {
		if f.IncludeGlobal {
			query += ` AND (project_id = ? OR project_id IS NULL)`
		} else {
			query += ` AND project_id = ?`
		}
		args = append(args, f.ProjectID.String())
	}
	if f.Category != "" {
		query += ` AND category = ?`
		args = append(args, string(f.Category))
	}
	if f.Intent != "" {
		query += ` AND intent_tags LIKE ? ESCAPE '\'`
		args = append(args, "%"+escapeLike(f.Intent)+"%")
	}
	if f.Status != "" {
		query += ` AND status = ?`
		args = append(args, string(f.Status))
	}
	if f.NamePrefix != "" {
		query += ` AND name LIKE ? ESCAPE '\'`
		args = append(args, escapeLike(f.NamePrefix)+"%")
	}
	if f.MaxDurationMS > 0 {
		query += ` AND duration_ms <= ?`
		args = append(args, f.MaxDurationMS)
	}
	if f.IDs != nil {
		if len(f.IDs) == 0 {
			return nil, nil
		}
		query += ` AND id IN (` + placeholders(len(f.IDs)) + `)`
		for _, id := range f.IDs {
			args = append(args, id)
		}
	}
	query += ` ORDER BY updated_at DESC, id`
	if f.Limit > 0 {
		query += ` LIMIT ? OFFSET ?`
		args = append(args, f.Limit, max(f.Offset, 0))
	}
	rows, err := r.db.readExec(ctx).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrapQueryError("list recipes", err)
	}
	var out []domain.Recipe
	for rows.Next() {
		recipe, err := scanRecipeRow(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, recipe)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, wrapQueryError("list recipes", err)
	}
	rows.Close()
	for i := range out {
		hash, doc, findings, err := r.currentVersion(ctx, out[i])
		if err != nil {
			return nil, wrapQueryError("read recipe version", err)
		}
		out[i].ContentHash = hash
		out[i].Document = doc
		out[i].Findings = findings
	}
	return out, nil
}

const recipeSelect = `SELECT id, project_id, name, intent_tags, schema_version, duration_ms,
	provenance_json, usage_count, origin, created_at, version, category, status,
	content_hash, updated_at FROM recipe`

func (r *RecipeRepo) currentVersion(ctx context.Context, recipe domain.Recipe) (string, domain.RecipeDocument, []domain.RecipeFinding, error) {
	var document, findings string
	err := r.db.readExec(ctx).QueryRowContext(ctx,
		`SELECT document_json, COALESCE(findings_json, '') FROM recipe_version
		 WHERE recipe_id = ? AND version = ?`, recipe.ID.String(), recipe.Version).
		Scan(&document, &findings)
	if err != nil {
		return "", domain.RecipeDocument{}, nil, err
	}
	var doc domain.RecipeDocument
	if err := json.Unmarshal([]byte(document), &doc); err != nil {
		return "", domain.RecipeDocument{}, nil, err
	}
	var fs []domain.RecipeFinding
	if findings != "" {
		_ = json.Unmarshal([]byte(findings), &fs)
	}
	return recipe.ContentHash, doc, fs, nil
}

// Versions lists every stored revision of a recipe, oldest first.
func (r *RecipeRepo) Versions(ctx context.Context, id domain.RecipeID) ([]RecipeVersion, error) {
	rows, err := r.db.readExec(ctx).QueryContext(ctx,
		`SELECT recipe_id, version, content_hash, status, document_json, COALESCE(findings_json, ''), created_at
		 FROM recipe_version WHERE recipe_id = ? ORDER BY created_at, version`, id.String())
	if err != nil {
		return nil, wrapQueryError("list recipe versions", err)
	}
	defer rows.Close()
	var out []RecipeVersion
	for rows.Next() {
		var (
			v        RecipeVersion
			recipeID string
			status   string
			document string
			findings string
			created  int64
		)
		if err := rows.Scan(&recipeID, &v.Version, &v.ContentHash, &status, &document, &findings, &created); err != nil {
			return nil, wrapQueryError("scan recipe version", err)
		}
		v.RecipeID = domain.RecipeID(recipeID)
		v.Status = domain.RecipeStatus(status)
		v.Document = json.RawMessage(document)
		v.CreatedAt = domain.Millis(created)
		if findings != "" {
			if err := json.Unmarshal([]byte(findings), &v.Findings); err != nil {
				return nil, domain.E(domain.CodeInternal, "decode version findings: %v", err).WithCause(err)
			}
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapQueryError("list recipe versions", err)
	}
	return out, nil
}

// Promote marks the current revision as promoted. It is idempotent.
func (r *RecipeRepo) Promote(ctx context.Context, id domain.RecipeID) (string, error) {
	recipe, err := r.Get(ctx, id, "")
	if err != nil {
		return "", err
	}
	now := r.db.Clock().Now()
	return recipe.Version, r.db.WithTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		if _, err := r.db.writeExec(ctx).ExecContext(ctx,
			`UPDATE recipe SET status = 'promoted', updated_at = ? WHERE id = ?`,
			now.UnixMilli(), id.String()); err != nil {
			return domain.E(domain.CodeInternal, "promote recipe %s: %v", id, err).WithCause(err)
		}
		if _, err := r.db.writeExec(ctx).ExecContext(ctx,
			`UPDATE recipe_version SET status = 'promoted' WHERE recipe_id = ? AND version = ?`,
			id.String(), recipe.Version); err != nil {
			return domain.E(domain.CodeInternal, "promote recipe version %s: %v", id, err).WithCause(err)
		}
		return nil
	})
}

func scanRecipeRow(row rowScanner) (domain.Recipe, error) {
	var (
		recipe     domain.Recipe
		id         string
		project    sql.NullString
		intent     string
		provenance string
		origin     string
		category   string
		status     string
		hash       sql.NullString
		schema     int64
		duration   int64
		usage      int64
		created    int64
		updated    int64
	)
	if err := row.Scan(&id, &project, &recipe.Name, &intent, &schema, &duration,
		&provenance, &usage, &origin, &created, &recipe.Version, &category, &status,
		&hash, &updated); err != nil {
		return domain.Recipe{}, wrapQueryError("scan recipe", err)
	}
	recipe.ID = domain.RecipeID(id)
	if project.Valid {
		recipe.ProjectID = domain.ProjectID(project.String)
	}
	recipe.SchemaVersion = int(schema)
	recipe.DurationMS = domain.Millis(duration)
	recipe.UsageCount = int(usage)
	recipe.Origin = domain.RecipeOrigin(origin)
	recipe.Category = domain.RecipeCategory(category)
	recipe.Status = domain.RecipeStatus(status)
	recipe.ContentHash = hash.String
	recipe.CreatedAt = domain.Millis(created)
	recipe.UpdatedAt = domain.Millis(updated)
	if err := json.Unmarshal([]byte(intent), &recipe.IntentTags); err != nil {
		return domain.Recipe{}, domain.E(domain.CodeInternal, "decode recipe intent: %v", err).WithCause(err)
	}
	if err := json.Unmarshal([]byte(provenance), &recipe.Provenance); err != nil {
		return domain.Recipe{}, domain.E(domain.CodeInternal, "decode recipe provenance: %v", err).WithCause(err)
	}
	return recipe, nil
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}
