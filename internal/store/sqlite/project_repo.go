package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"newton/internal/domain"
)

// Theme persistence shape (§5.2: domain structs carry no tags). The column is
// the tokens document later phases read, so its JSON keys are fixed here and
// mapped explicitly to and from domain.Theme.
type themeDoc struct {
	SchemaVersion int        `json:"schema_version"`
	Palette       paletteDoc `json:"palette"`
	Type          typeDoc    `json:"type"`
	Grid          gridDoc    `json:"grid"`
	Motion        motionDoc  `json:"motion"`
}

type paletteDoc struct {
	BG     string `json:"bg"`
	Ink    string `json:"ink"`
	Accent string `json:"accent"`
}

type typeDoc struct {
	Display string `json:"display"`
	Body    string `json:"body"`
	Scale   []int  `json:"scale"`
}

type gridDoc struct {
	Cols   int `json:"cols"`
	Margin int `json:"margin"`
	Gutter int `json:"gutter"`
}

type motionDoc struct {
	Character     string `json:"character"`
	DefaultEasing string `json:"default_easing,omitempty"`
	CutOnBeat     bool   `json:"cut_on_beat"`
	MaxOverlapMS  int    `json:"max_overlap_ms"`
}

func encodeTheme(t domain.Theme) (string, error) {
	doc := themeDoc{
		SchemaVersion: t.SchemaVersion,
		Palette:       paletteDoc{BG: t.Palette.BG, Ink: t.Palette.Ink, Accent: t.Palette.Accent},
		Type:          typeDoc{Display: t.Type.Display, Body: t.Type.Body, Scale: t.Type.Scale},
		Grid:          gridDoc{Cols: t.Grid.Cols, Margin: t.Grid.Margin, Gutter: t.Grid.Gutter},
		Motion: motionDoc{
			Character:     t.Motion.Character,
			DefaultEasing: t.Motion.DefaultEasing,
			CutOnBeat:     t.Motion.CutOnBeat,
			MaxOverlapMS:  t.Motion.MaxOverlapMS,
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return "", domain.E(domain.CodeInternal, "encode theme: %v", err).WithCause(err)
	}
	return string(raw), nil
}

func decodeTheme(raw string) (domain.Theme, error) {
	var doc themeDoc
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return domain.Theme{}, domain.E(domain.CodeInternal, "decode tokens_json: %v", err).WithCause(err)
	}
	return domain.Theme{
		SchemaVersion: doc.SchemaVersion,
		Palette:       domain.Palette{BG: doc.Palette.BG, Ink: doc.Palette.Ink, Accent: doc.Palette.Accent},
		Type:          domain.TypeScale{Display: doc.Type.Display, Body: doc.Type.Body, Scale: doc.Type.Scale},
		Grid:          domain.Grid{Cols: doc.Grid.Cols, Margin: doc.Grid.Margin, Gutter: doc.Grid.Gutter},
		Motion: domain.MotionDefaults{
			Character:     doc.Motion.Character,
			DefaultEasing: doc.Motion.DefaultEasing,
			CutOnBeat:     doc.Motion.CutOnBeat,
			MaxOverlapMS:  doc.Motion.MaxOverlapMS,
		},
	}, nil
}

// ProjectRepo is the project aggregate's persistence. It maps rows explicitly
// and contains no business logic (§5.2, §4.2).
type ProjectRepo struct {
	db *DB
}

// Projects returns the project repository.
func (db *DB) Projects() *ProjectRepo { return &ProjectRepo{db: db} }

const projectColumns = `id, name, fps_num, fps_den, width, height, tokens_json,
	status, lease_owner, lease_until, created_at, updated_at`

// Create inserts p. A duplicate name (case-insensitive, index project_name_uq)
// becomes CodeConflict, not a raw driver error, so `newton init demo` twice
// exits 3 with a usable hint (A10/A19).
func (r *ProjectRepo) Create(ctx context.Context, p domain.Project) error {
	if err := p.Validate(); err != nil {
		return err
	}
	tokens, err := encodeTheme(p.Tokens)
	if err != nil {
		return err
	}
	const q = `INSERT INTO project (` + projectColumns + `, brief_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)`
	_, err = r.db.writeExec(ctx).ExecContext(ctx, q,
		p.ID.String(),
		p.Name,
		p.Rate.Num,
		p.Rate.Den,
		p.Width,
		p.Height,
		tokens,
		string(p.Status),
		nullString(stringPtrOrNil(p.LeaseOwner)),
		nullInt64(millisPtrInt64(p.LeaseUntil)),
		int64(p.CreatedAt),
		int64(p.UpdatedAt),
	)
	if err != nil {
		if isUniqueViolation(err) {
			return domain.E(domain.CodeConflict, "a project named %q already exists", p.Name).
				WithHint("choose another name, or open the existing project with --project").
				WithCause(err)
		}
		return domain.E(domain.CodeInternal, "create project %s: %v", p.ID, err).WithCause(err)
	}
	return nil
}

// Get loads one project by id.
func (r *ProjectRepo) Get(ctx context.Context, id domain.ProjectID) (domain.Project, error) {
	const q = `SELECT ` + projectColumns + ` FROM project WHERE id = ?`
	p, err := scanProject(r.db.readExec(ctx).QueryRowContext(ctx, q, id.String()))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Project{}, domain.E(domain.CodeNotFound, "project %s does not exist", id).
				WithHint("run newton init, or list projects with a command that takes --project")
		}
		return domain.Project{}, err
	}
	return p, nil
}

// GetByName loads one project by name, case-insensitively, matching the
// uniqueness index.
func (r *ProjectRepo) GetByName(ctx context.Context, name string) (domain.Project, error) {
	const q = `SELECT ` + projectColumns + ` FROM project WHERE name = ? COLLATE NOCASE`
	p, err := scanProject(r.db.readExec(ctx).QueryRowContext(ctx, q, name))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Project{}, domain.E(domain.CodeNotFound, "no project named %q", name).
				WithHint("run newton init to create it")
		}
		return domain.Project{}, err
	}
	return p, nil
}

// List returns every project, oldest first.
func (r *ProjectRepo) List(ctx context.Context) ([]domain.Project, error) {
	const q = `SELECT ` + projectColumns + ` FROM project ORDER BY created_at, id`
	rows, err := r.db.readExec(ctx).QueryContext(ctx, q)
	if err != nil {
		return nil, wrapQueryError("list projects", err)
	}
	defer rows.Close()

	var projects []domain.Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		projects = append(projects, p)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapQueryError("list projects", err)
	}
	return projects, nil
}

// NameExists reports whether a project with name exists, case-insensitively.
func (r *ProjectRepo) NameExists(ctx context.Context, name string) (bool, error) {
	const q = `SELECT EXISTS (SELECT 1 FROM project WHERE name = ? COLLATE NOCASE)`
	var exists bool
	if err := r.db.readExec(ctx).QueryRowContext(ctx, q, name).Scan(&exists); err != nil {
		return false, wrapQueryError("check project name", err)
	}
	return exists, nil
}

// SaveBrief replaces the project's current brief and moves the project into
// directing. The brief document has already been validated by app/domain; the
// repository only stores bytes.
func (r *ProjectRepo) SaveBrief(ctx context.Context, id domain.ProjectID, raw string, now domain.Millis) error {
	const q = `UPDATE project SET brief_json = ?, status = ?, updated_at = ? WHERE id = ?`
	result, err := r.db.writeExec(ctx).ExecContext(ctx, q, raw, string(domain.StatusDirecting), int64(now), id.String())
	if err != nil {
		return domain.E(domain.CodeInternal, "save brief for project %s: %v", id, err).WithCause(err)
	}
	if n, err := result.RowsAffected(); err == nil && n == 0 {
		return domain.E(domain.CodeNotFound, "project %s does not exist", id)
	}
	return nil
}

// SetStatus updates the project lifecycle state.
func (r *ProjectRepo) SetStatus(ctx context.Context, id domain.ProjectID, status domain.ProjectStatus, now domain.Millis) error {
	if !status.Valid() {
		return domain.E(domain.CodeValidation, "project.status: unknown status %q", status)
	}
	result, err := r.db.writeExec(ctx).ExecContext(ctx,
		`UPDATE project SET status = ?, updated_at = ? WHERE id = ?`, string(status), int64(now), id.String())
	if err != nil {
		return domain.E(domain.CodeInternal, "update project status: %v", err).WithCause(err)
	}
	if n, err := result.RowsAffected(); err == nil && n == 0 {
		return domain.E(domain.CodeNotFound, "project %s does not exist", id)
	}
	return nil
}

// LoadBrief returns the stored brief JSON, if one has been set.
func (r *ProjectRepo) LoadBrief(ctx context.Context, id domain.ProjectID) (string, bool, error) {
	var raw sql.NullString
	if err := r.db.readExec(ctx).QueryRowContext(ctx,
		`SELECT brief_json FROM project WHERE id = ?`, id.String()).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, domain.E(domain.CodeNotFound, "project %s does not exist", id)
		}
		return "", false, wrapQueryError("load project brief", err)
	}
	if !raw.Valid || raw.String == "" {
		return "", false, nil
	}
	return raw.String, true, nil
}

// Delete removes a project row. It exists for `init`'s compensating action: if
// the project file cannot be written after the row is inserted, the row is
// removed so a retry is not a conflict.
func (r *ProjectRepo) Delete(ctx context.Context, id domain.ProjectID) error {
	const q = `DELETE FROM project WHERE id = ?`
	if _, err := r.db.writeExec(ctx).ExecContext(ctx, q, id.String()); err != nil {
		return domain.E(domain.CodeInternal, "delete project %s: %v", id, err).WithCause(err)
	}
	return nil
}

// rowScanner is satisfied by *sql.Row and *sql.Rows; scanProject accepts both
// so Get and List share the mapping.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanProject(row rowScanner) (domain.Project, error) {
	var (
		p          domain.Project
		id         string
		fpsNum     int64
		fpsDen     int64
		width      int64
		height     int64
		tokens     string
		status     string
		leaseOwner sql.NullString
		leaseUntil sql.NullInt64
		createdAt  int64
		updatedAt  int64
	)
	if err := row.Scan(&id, &p.Name, &fpsNum, &fpsDen, &width, &height, &tokens,
		&status, &leaseOwner, &leaseUntil, &createdAt, &updatedAt); err != nil {
		return domain.Project{}, wrapQueryError("scan project", err)
	}
	theme, err := decodeTheme(tokens)
	if err != nil {
		return domain.Project{}, err
	}
	p.ID = domain.ProjectID(id)
	p.Rate = domain.Rate{Num: fpsNum, Den: fpsDen}
	p.Width = int(width)
	p.Height = int(height)
	p.Tokens = theme
	p.Status = domain.ProjectStatus(status)
	p.LeaseOwner = leaseOwner.String
	if leaseUntil.Valid {
		until := domain.Millis(leaseUntil.Int64)
		p.LeaseUntil = &until
	}
	p.CreatedAt = domain.Millis(createdAt)
	p.UpdatedAt = domain.Millis(updatedAt)
	return p, nil
}

func stringPtrOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func millisPtrInt64(v *domain.Millis) *int64 {
	if v == nil {
		return nil
	}
	n := int64(*v)
	return &n
}
