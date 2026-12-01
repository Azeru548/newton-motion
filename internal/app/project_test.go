package app_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"newton/internal/app"
	"newton/internal/config"
	"newton/internal/domain"
	"newton/internal/ports"
	"newton/internal/ports/fakes"
	"newton/internal/store/blob"
)

var fixedTime = time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)

// testHome builds an isolated state directory. No test may touch the real
// ~/.newton (AC14).
func testPaths(t *testing.T) config.Paths {
	t.Helper()
	home := t.TempDir()
	return config.Paths{
		Home:     home,
		Config:   filepath.Join(home, "config.toml"),
		Database: filepath.Join(home, "newton.db"),
		Blobs:    filepath.Join(home, "blobs"),
		Cache:    filepath.Join(home, "cache"),
		Models:   filepath.Join(home, "models"),
	}
}

func resolvedFor(paths config.Paths) config.Resolved {
	return config.Resolved{
		Config:  config.Defaults(),
		Sources: map[string]string{"project.fps": "default"},
		Paths:   paths,
	}
}

func newTestService(t *testing.T) (*app.Service, *fakes.FixedClock) {
	t.Helper()
	clock := fakes.NewFixedClock(fixedTime)
	service, err := app.New(app.Deps{
		Clock:  clock,
		Config: resolvedFor(testPaths(t)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() {
		if err := service.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return service, clock
}

func TestNewRequiresClock(t *testing.T) {
	_, err := app.New(app.Deps{Config: resolvedFor(testPaths(t))})
	if !errors.Is(err, domain.ErrInternal) {
		t.Fatalf("New without a clock = %v, want CodeInternal", err)
	}
}

func TestNewRequiresHome(t *testing.T) {
	_, err := app.New(app.Deps{
		Clock:  fakes.NewFixedClock(fixedTime),
		Config: config.Resolved{Config: config.Defaults()},
	})
	if !errors.Is(err, domain.ErrInternal) {
		t.Fatalf("New without a home = %v, want CodeInternal", err)
	}
}

func TestNewDefaultsToLocalBlobStore(t *testing.T) {
	service, _ := newTestService(t)
	if _, ok := service.Blobs().(*blob.Store); !ok {
		t.Fatalf("default blob store = %T, want *blob.Store", service.Blobs())
	}
}

func TestInitProjectCreatesRowAndConfigFile(t *testing.T) {
	service, _ := newTestService(t)
	workDir := t.TempDir()

	project, err := service.InitProject(context.Background(), app.InitRequest{
		Name:    "demo",
		WorkDir: workDir,
	})
	if err != nil {
		t.Fatalf("InitProject: %v", err)
	}
	if !strings.HasPrefix(project.ID.String(), domain.ProjectIDPrefix) {
		t.Errorf("id = %q, want the prj_ prefix", project.ID)
	}
	if project.Rate.String() != "30/1" {
		t.Errorf("rate = %s, want the default 30/1", project.Rate)
	}
	if project.Width != 1920 || project.Height != 1080 {
		t.Errorf("size = %dx%d, want 1920x1080", project.Width, project.Height)
	}
	if project.Status != domain.StatusDraft {
		t.Errorf("status = %q, want draft", project.Status)
	}
	if want := domain.Millis(fixedTime.UnixMilli()); project.CreatedAt != want || project.UpdatedAt != want {
		t.Errorf("timestamps = %d/%d, want the injected clock's %d",
			project.CreatedAt, project.UpdatedAt, want)
	}

	configPath := filepath.Join(workDir, ".newton", "config.toml")
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read project config: %v", err)
	}
	text := string(raw)
	for _, want := range []string{"[project]", "id = \"" + project.ID.String() + "\"", `name = "demo"`, `fps = "30/1"`, "size = [1920, 1080]"} {
		if !strings.Contains(text, want) {
			t.Errorf("project config lacks %q:\n%s", want, text)
		}
	}

	// The file must be loadable by the real config loader: init writing a file
	// config rejects is a broken bootstrap.
	resolved, err := config.Load(config.Options{
		Home:    service.Paths().Home,
		WorkDir: workDir,
		Env:     []string{},
	})
	if err != nil {
		t.Fatalf("Load of the written project config: %v", err)
	}
	if resolved.ProjectRoot != workDir {
		t.Errorf("ProjectRoot = %q, want %q", resolved.ProjectRoot, workDir)
	}
	if resolved.Config.Project.ID != project.ID.String() {
		t.Errorf("loaded id = %q, want %q", resolved.Config.Project.ID, project.ID)
	}
	if resolved.Sources["project.id"] != config.SourceProject {
		t.Errorf("project.id source = %q, want project", resolved.Sources["project.id"])
	}

	stored, err := service.OpenProject(context.Background(), project.ID.String())
	if err != nil {
		t.Fatalf("OpenProject: %v", err)
	}
	if stored.ID != project.ID || stored.Name != "demo" {
		t.Fatalf("stored project = %s/%s, want %s/demo", stored.ID, stored.Name, project.ID)
	}
}

func TestInitProjectUsesConfiguredDefaults(t *testing.T) {
	paths := testPaths(t)
	resolved := resolvedFor(paths)
	resolved.Config.Project.FPS = "30000/1001"
	resolved.Config.Project.Size = [2]int{3840, 2160}
	service, err := app.New(app.Deps{Clock: fakes.NewFixedClock(fixedTime), Config: resolved})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = service.Close() })

	project, err := service.InitProject(context.Background(), app.InitRequest{
		Name:    "from-config",
		WorkDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("InitProject: %v", err)
	}
	if project.Rate.String() != "30000/1001" {
		t.Errorf("rate = %s, want 30000/1001", project.Rate)
	}
	if project.Width != 3840 || project.Height != 2160 {
		t.Errorf("size = %dx%d, want 3840x2160", project.Width, project.Height)
	}
}

func TestInitProjectExplicitFlagsWin(t *testing.T) {
	service, _ := newTestService(t)
	project, err := service.InitProject(context.Background(), app.InitRequest{
		Name:    "explicit",
		FPS:     "29.97",
		Size:    [2]int{1280, 720},
		WorkDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("InitProject: %v", err)
	}
	if project.Rate.String() != "2997/100" {
		t.Errorf("rate = %s, want 2997/100 (29.97 is not 30)", project.Rate)
	}
	if project.Width != 1280 || project.Height != 720 {
		t.Errorf("size = %dx%d, want 1280x720", project.Width, project.Height)
	}
}

func TestInitProjectAcceptsExplicitID(t *testing.T) {
	service, _ := newTestService(t)
	id := domain.NewProjectID()
	project, err := service.InitProject(context.Background(), app.InitRequest{
		Name:      "with-id",
		ProjectID: id.String(),
		WorkDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("InitProject: %v", err)
	}
	if project.ID != id {
		t.Fatalf("id = %s, want %s", project.ID, id)
	}
}

func TestInitProjectRejectsInvalidID(t *testing.T) {
	service, _ := newTestService(t)
	_, err := service.InitProject(context.Background(), app.InitRequest{
		Name:      "bad-id",
		ProjectID: "not-a-project-id",
		WorkDir:   t.TempDir(),
	})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("InitProject with a bad id = %v, want CodeValidation", err)
	}
}

func TestInitProjectValidation(t *testing.T) {
	tests := []struct {
		name string
		req  app.InitRequest
	}{
		{name: "empty name", req: app.InitRequest{Name: ""}},
		{name: "path separator", req: app.InitRequest{Name: "a/b"}},
		{name: "odd width", req: app.InitRequest{Name: "odd", Size: [2]int{1281, 720}}},
		{name: "too large", req: app.InitRequest{Name: "huge", Size: [2]int{8192, 4320}}},
		{name: "bad fps", req: app.InitRequest{Name: "fps", FPS: "fast"}},
		{name: "zero fps", req: app.InitRequest{Name: "fps0", FPS: "0"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service, _ := newTestService(t)
			tt.req.WorkDir = t.TempDir()
			_, err := service.InitProject(context.Background(), tt.req)
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("InitProject(%s) = %v, want CodeValidation", tt.name, err)
			}
			projects, listErr := service.ListProjects(context.Background())
			if listErr != nil {
				t.Fatalf("ListProjects: %v", listErr)
			}
			if len(projects) != 0 {
				t.Fatalf("a rejected init left %d projects behind", len(projects))
			}
			if _, statErr := os.Stat(filepath.Join(tt.req.WorkDir, ".newton", "config.toml")); !os.IsNotExist(statErr) {
				t.Fatalf("a rejected init wrote a project file: %v", statErr)
			}
		})
	}
}

func TestInitProjectDuplicateNameConflicts(t *testing.T) {
	service, _ := newTestService(t)
	first, err := service.InitProject(context.Background(), app.InitRequest{Name: "demo", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatalf("first init: %v", err)
	}
	secondDir := t.TempDir()
	_, err = service.InitProject(context.Background(), app.InitRequest{Name: "Demo", WorkDir: secondDir})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("duplicate init = %v, want CodeConflict", err)
	}
	if _, statErr := os.Stat(filepath.Join(secondDir, ".newton", "config.toml")); !os.IsNotExist(statErr) {
		t.Fatal("a rejected duplicate wrote a project file")
	}
	if projects, _ := service.ListProjects(context.Background()); len(projects) != 1 || projects[0].ID != first.ID {
		t.Fatalf("library holds %d projects after a failed init, want 1", len(projects))
	}
}

func TestInitProjectRefusesExistingProjectFile(t *testing.T) {
	service, _ := newTestService(t)
	workDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workDir, ".newton"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	existing := filepath.Join(workDir, ".newton", "config.toml")
	if err := os.WriteFile(existing, []byte("[project]\nname = \"other\"\n"), 0o644); err != nil {
		t.Fatalf("write existing config: %v", err)
	}
	_, err := service.InitProject(context.Background(), app.InitRequest{Name: "demo", WorkDir: workDir})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("init over an existing project file = %v, want CodeConflict", err)
	}
	raw, readErr := os.ReadFile(existing)
	if readErr != nil {
		t.Fatalf("read existing config: %v", readErr)
	}
	if string(raw) != "[project]\nname = \"other\"\n" {
		t.Fatalf("the existing project file was modified:\n%s", raw)
	}
}

func TestOpenProjectResolution(t *testing.T) {
	service, _ := newTestService(t)
	ctx := context.Background()

	if _, err := service.OpenProject(ctx, ""); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("OpenProject(\"\") = %v, want CodeNotFound", err)
	}
	if _, err := service.OpenProject(ctx, "absent"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("OpenProject(absent) = %v, want CodeNotFound", err)
	}

	created, err := service.InitProject(ctx, app.InitRequest{Name: "Brand Film", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatalf("InitProject: %v", err)
	}
	for _, ref := range []string{created.ID.String(), "brand film", "BRAND FILM"} {
		got, err := service.OpenProject(ctx, ref)
		if err != nil {
			t.Fatalf("OpenProject(%q): %v", ref, err)
		}
		if got.ID != created.ID {
			t.Fatalf("OpenProject(%q) = %s, want %s", ref, got.ID, created.ID)
		}
	}
}

func TestListProjects(t *testing.T) {
	service, _ := newTestService(t)
	ctx := context.Background()
	projects, err := service.ListProjects(ctx)
	if err != nil || len(projects) != 0 {
		t.Fatalf("empty library = %v, %v", projects, err)
	}
	first, err := service.InitProject(ctx, app.InitRequest{Name: "one", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatalf("init one: %v", err)
	}
	second, err := service.InitProject(ctx, app.InitRequest{Name: "two", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatalf("init two: %v", err)
	}
	projects, err = service.ListProjects(ctx)
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	if len(projects) != 2 {
		t.Fatalf("ListProjects returned %d, want 2", len(projects))
	}
	ids := map[domain.ProjectID]bool{projects[0].ID: true, projects[1].ID: true}
	if !ids[first.ID] || !ids[second.ID] {
		t.Fatalf("ListProjects ids = %s, %s", projects[0].ID, projects[1].ID)
	}
}

func TestOpenProjectUsesProjectFileID(t *testing.T) {
	// The CLI passes the merged config's project.id; this test pins the
	// contract that an id from the project file resolves without --project.
	paths := testPaths(t)
	workDir := t.TempDir()
	resolved := resolvedFor(paths)
	service, err := app.New(app.Deps{Clock: fakes.NewFixedClock(fixedTime), Config: resolved})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = service.Close() })
	created, err := service.InitProject(context.Background(), app.InitRequest{Name: "pointer", WorkDir: workDir})
	if err != nil {
		t.Fatalf("InitProject: %v", err)
	}
	loaded, err := config.Load(config.Options{Home: paths.Home, WorkDir: workDir, Env: []string{}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	got, err := service.OpenProject(context.Background(), loaded.Config.Project.ID)
	if err != nil {
		t.Fatalf("OpenProject: %v", err)
	}
	if got.ID != created.ID {
		t.Fatalf("resolved %s from the project file, want %s", got.ID, created.ID)
	}
}

// Compile-time proof that the service exposes the ports it documents.
var _ ports.Clock = fakes.NewFixedClock(fixedTime)
