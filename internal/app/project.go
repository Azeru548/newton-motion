package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"newton/internal/domain"
)

// InitRequest is the validated input of `newton init`. Empty FPS and Size fall
// back to the resolved configuration's project defaults, so the flag is
// optional and the config layer stays the single source of defaults.
type InitRequest struct {
	Name      string
	FPS       string
	Size      [2]int
	ProjectID string // --project: an explicit id, otherwise a fresh ULID
	WorkDir   string // where .newton/config.toml is written; "" = cwd
}

// InitProject creates the project row and the project configuration file.
//
// Order matters and is a decision (A2): the database row is authoritative and
// the file is a pointer to it. The file is written last, and if writing it
// fails the row is deleted again, so a failed init leaves neither a half
// project nor a file that points at nothing.
func (s *Service) InitProject(ctx context.Context, req InitRequest) (domain.Project, error) {
	cfg := s.cfg.Config.Project

	fps := strings.TrimSpace(req.FPS)
	if fps == "" {
		fps = cfg.FPS
	}
	rate, err := domain.ParseRate(fps)
	if err != nil {
		return domain.Project{}, domain.E(domain.CodeValidation, "invalid --fps value").
			WithDetail("%s", firstMessage(err)).
			WithHint("use 30, 30/1, 30000/1001 or 29.97")
	}

	size := req.Size
	if size[0] == 0 && size[1] == 0 {
		size = cfg.Size
	}

	workDir := req.WorkDir
	if workDir == "" {
		workDir, err = os.Getwd()
		if err != nil {
			return domain.Project{}, domain.E(domain.CodeInternal, "cannot determine the working directory").
				WithCause(err)
		}
	}
	configPath := filepath.Join(workDir, ".newton", "config.toml")

	// Refuse before touching the database: an existing project file means the
	// directory already belongs to a project, and overwriting it would
	// silently repoint every command.
	if info, statErr := os.Stat(configPath); statErr == nil {
		if info.IsDir() {
			return domain.Project{}, domain.E(domain.CodeConfig, "%s is a directory", configPath).
				WithHint("remove it and run the command again")
		}
		return domain.Project{}, domain.E(domain.CodeConflict,
			"%s already exists", configPath).
			WithHint("pass --project to work on that project, or remove the file to create a new one")
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return domain.Project{}, domain.E(domain.CodeConfig, "cannot inspect %s", configPath).
			WithCause(statErr)
	}

	id, err := resolveProjectID(req.ProjectID)
	if err != nil {
		return domain.Project{}, err
	}

	now := domain.Millis(s.clock.Now().UnixMilli())
	project := domain.Project{
		ID:        id,
		Name:      strings.TrimSpace(req.Name),
		Rate:      rate,
		Width:     size[0],
		Height:    size[1],
		Tokens:    domain.DefaultTheme(size[0], size[1]),
		Status:    domain.StatusDraft,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := project.Validate(); err != nil {
		return domain.Project{}, err
	}

	db, err := s.DB(ctx)
	if err != nil {
		return domain.Project{}, err
	}
	if err := db.Projects().Create(ctx, project); err != nil {
		return domain.Project{}, err
	}

	if err := writeProjectConfig(configPath, project); err != nil {
		// Compensate: without the file the row is unreachable by a plain
		// `newton` invocation, and a retry would hit the name conflict.
		if delErr := db.Projects().Delete(ctx, project.ID); delErr != nil {
			err = errors.Join(err, delErr)
		}
		return domain.Project{}, err
	}
	return project, nil
}

// resolveProjectID validates an explicit id or mints a fresh one.
func resolveProjectID(explicit string) (domain.ProjectID, error) {
	if explicit == "" {
		return domain.NewProjectID(), nil
	}
	id, err := domain.ParseProjectID(explicit)
	if err != nil {
		return "", domain.E(domain.CodeValidation, "invalid --project id %q", explicit).
			WithDetail("%s", firstMessage(err)).
			WithHint("project ids look like prj_<26 uppercase Crockford characters>")
	}
	return id, nil
}

// OpenProject resolves the project a command operates on. ref is the --project
// value or the project file's [project] id; an id is looked up directly, a name
// case-insensitively. An empty ref is a not-found error with the way out:
// individual commands enforce the project requirement (decision 1).
func (s *Service) OpenProject(ctx context.Context, ref string) (domain.Project, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return domain.Project{}, domain.E(domain.CodeNotFound, "no project selected").
			WithHint("run newton init to create one, or pass --project <name|id>")
	}
	db, err := s.DB(ctx)
	if err != nil {
		return domain.Project{}, err
	}
	if id, parseErr := domain.ParseProjectID(ref); parseErr == nil {
		return db.Projects().Get(ctx, id)
	}
	return db.Projects().GetByName(ctx, ref)
}

// ListProjects returns every project in the library.
func (s *Service) ListProjects(ctx context.Context) ([]domain.Project, error) {
	db, err := s.DB(ctx)
	if err != nil {
		return nil, err
	}
	return db.Projects().List(ctx)
}

// writeProjectConfig writes .newton/config.toml atomically: a temp file in the
// same directory, then a rename. A test that kills the process mid-write must
// not leave a truncated file that makes discovery fail.
func writeProjectConfig(path string, p domain.Project) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return domain.E(domain.CodeInternal, "create %s", dir).WithCause(err)
	}
	content := renderProjectConfig(p)
	tmp, err := os.CreateTemp(dir, ".config-*.toml")
	if err != nil {
		return domain.E(domain.CodeInternal, "write %s", path).WithCause(err)
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		cleanup()
		return domain.E(domain.CodeInternal, "write %s", path).WithCause(err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return domain.E(domain.CodeInternal, "sync %s", path).WithCause(err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return domain.E(domain.CodeInternal, "close %s", path).WithCause(err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		cleanup()
		return domain.E(domain.CodeInternal, "install %s", path).WithCause(err)
	}
	return nil
}

// renderProjectConfig is the file `newton init` leaves behind. It contains only
// keys v1 understands, because loading is strict: a comment cannot excuse an
// unknown key. strconv.Quote produces TOML-compatible basic strings for the
// names domain.Project allows (it rejects control characters).
func renderProjectConfig(p domain.Project) string {
	var b strings.Builder
	b.WriteString("# Written by newton init. The database row is authoritative; this\n")
	b.WriteString("# file points a command at the project.\n\n")
	b.WriteString("[project]\n")
	b.WriteString("id = " + strconv.Quote(p.ID.String()) + "\n")
	b.WriteString("name = " + strconv.Quote(p.Name) + "\n")
	b.WriteString("fps = " + strconv.Quote(p.Rate.String()) + "\n")
	b.WriteString(fmt.Sprintf("size = [%d, %d]\n", p.Width, p.Height))
	return b.String()
}
