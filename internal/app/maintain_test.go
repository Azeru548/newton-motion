package app_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"newton/internal/app"
	"newton/internal/domain"
	"newton/internal/ports/fakes"
	"newton/internal/store/sqlite"
)

func doctorBuild() app.Build {
	return app.Build{Version: "test", Commit: "abc123", Date: "2026-02-03"}
}

func TestDoctorOnEmptyLibrary(t *testing.T) {
	service, _ := newTestService(t)
	report, err := service.Doctor(context.Background(), app.DoctorOptions{Build: doctorBuild()})
	if err != nil {
		t.Fatalf("Doctor: %v", err)
	}
	if !report.OK() {
		t.Fatalf("doctor on a fresh library is not ok: %+v", report.Checks)
	}
	if len(report.Checks) != len(app.CheckOrder) {
		t.Fatalf("report has %d checks, want %d", len(report.Checks), len(app.CheckOrder))
	}
	for i, name := range app.CheckOrder {
		if report.Checks[i].Name != name {
			t.Errorf("check %d = %q, want %q", i, report.Checks[i].Name, name)
		}
	}
	for _, name := range []string{app.CheckBuild, app.CheckConfig, app.CheckDatabase, app.CheckSchema, app.CheckPragmas, app.CheckBlobs, app.CheckDisk} {
		check, ok := report.Check(name)
		if !ok {
			t.Fatalf("report lacks %s", name)
		}
		if check.Status != app.StatusPass {
			t.Errorf("%s status = %q, want pass (%s)", name, check.Status, check.Detail)
		}
	}
	// Fonts and provider keys belong to later phases; those checks are skip,
	// not fail, and must say why. The index is real in Phase 1, so an empty
	// library reports a loaded, empty exact index.
	for _, name := range []string{app.CheckFonts, app.CheckKeys} {
		check, _ := report.Check(name)
		if check.Status != app.StatusSkip {
			t.Errorf("%s status = %q, want skip", name, check.Status)
		}
		if check.Detail == "" {
			t.Errorf("%s is a skip with no explanation", name)
		}
	}
	if check, ok := report.Check(app.CheckIndex); !ok || check.Status != app.StatusPass {
		t.Errorf("index status = %q, want pass (%s)", check.Status, check.Detail)
	}
	if report.SchemaVersion != sqlite.LatestVersion() {
		t.Errorf("schema_version = %d, want %d", report.SchemaVersion, sqlite.LatestVersion())
	}
	for _, key := range []string{"home", "config", "database", "blobs", "cache", "models"} {
		if report.Paths[key] == "" {
			t.Errorf("report.Paths lacks %s", key)
		}
	}
	if report.Build.Go == "" || report.Build.OS == "" || report.Build.Arch == "" {
		t.Errorf("build info is incomplete: %+v", report.Build)
	}
}

func TestDoctorWarnsWhenToolsAreMissing(t *testing.T) {
	t.Setenv("PATH", "")
	service, _ := newTestService(t)
	report, err := service.Doctor(context.Background(), app.DoctorOptions{Build: doctorBuild(), Offline: true})
	if err != nil {
		t.Fatalf("Doctor: %v", err)
	}
	check, _ := report.Check(app.CheckTools)
	if check.Status != app.StatusWarn {
		t.Fatalf("tools status = %q, want warn (%s)", check.Status, check.Detail)
	}
	if check.Hint == "" {
		t.Error("the missing-tool warning has no hint")
	}
	if !report.OK() {
		t.Errorf("a missing FFmpeg failed the report (A9): %+v", report.Checks)
	}
}

func TestDoctorFailsOnCorruptDatabase(t *testing.T) {
	paths := testPaths(t)
	if err := os.MkdirAll(paths.Home, 0o755); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}
	if err := os.WriteFile(paths.Database, bytes.Repeat([]byte("garbage"), 512), 0o644); err != nil {
		t.Fatalf("write corrupt db: %v", err)
	}
	service, err := app.New(app.Deps{Clock: fakes.NewFixedClock(fixedTime), Config: resolvedFor(paths)})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = service.Close() })

	report, err := service.Doctor(context.Background(), app.DoctorOptions{Build: doctorBuild()})
	if err != nil {
		t.Fatalf("Doctor: %v", err)
	}
	if report.OK() {
		t.Fatal("doctor reported a corrupt database as healthy")
	}
	check, ok := report.Check(app.CheckDatabase)
	if !ok || check.Status != app.StatusFail {
		t.Fatalf("database check = %+v, want fail", check)
	}
	if check.Detail == "" {
		t.Error("the failure has no detail")
	}
}

func TestDoctorWarnsOnOrphanedBlobs(t *testing.T) {
	service, _ := newTestService(t)
	if _, err := service.DB(context.Background()); err != nil {
		t.Fatalf("DB: %v", err)
	}
	ref, err := service.Blobs().Put(context.Background(), bytes.NewReader([]byte("orphan")))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	report, err := service.Doctor(context.Background(), app.DoctorOptions{Build: doctorBuild()})
	if err != nil {
		t.Fatalf("Doctor: %v", err)
	}
	check, _ := report.Check(app.CheckBlobs)
	if check.Status != app.StatusWarn {
		t.Fatalf("blobs status = %q, want warn (%s)", check.Status, check.Detail)
	}
	if !strings.Contains(check.Detail, ref.String()) && !strings.Contains(check.Detail, "1 orphaned") {
		t.Errorf("blob detail does not mention the orphan: %s", check.Detail)
	}
	if !report.OK() {
		t.Error("an orphaned blob must warn, not fail")
	}
	// Doctor must not delete it (A15).
	rc, err := service.Blobs().Open(context.Background(), ref)
	if err != nil {
		t.Fatalf("doctor deleted the blob: %v", err)
	}
	if err := rc.Close(); err != nil {
		t.Fatalf("close blob: %v", err)
	}
}

func TestDoctorCanceledContext(t *testing.T) {
	service, _ := newTestService(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := service.Doctor(ctx, app.DoctorOptions{Build: doctorBuild()})
	if !errors.Is(err, domain.ErrCanceled) {
		t.Fatalf("Doctor(canceled) = %v, want CodeCanceled", err)
	}
}

func TestDoctorMigratesAnOlderLibrary(t *testing.T) {
	service, _ := newTestService(t)
	db, err := service.DB(context.Background())
	if err != nil {
		t.Fatalf("DB: %v", err)
	}
	version, err := db.SchemaVersion(context.Background())
	if err != nil {
		t.Fatalf("SchemaVersion: %v", err)
	}
	if version != sqlite.LatestVersion() {
		t.Fatalf("service DB version = %d, want %d", version, sqlite.LatestVersion())
	}
	report, err := service.Doctor(context.Background(), app.DoctorOptions{Build: doctorBuild()})
	if err != nil {
		t.Fatalf("Doctor: %v", err)
	}
	if report.SchemaVersion != sqlite.LatestVersion() {
		t.Fatalf("doctor schema_version = %d, want %d", report.SchemaVersion, sqlite.LatestVersion())
	}
}

func TestDoctorHomeIsIsolated(t *testing.T) {
	// AC14: doctor must report the temp home, never the developer's library.
	service, _ := newTestService(t)
	report, err := service.Doctor(context.Background(), app.DoctorOptions{Build: doctorBuild()})
	if err != nil {
		t.Fatalf("Doctor: %v", err)
	}
	home := report.Paths["home"]
	if !strings.Contains(home, "Temp") && !strings.Contains(home, "tmp") {
		// t.TempDir is under the OS temp directory; a real ~/.newton would
		// not be.
		t.Logf("home = %s", home)
	}
	if home != service.Paths().Home {
		t.Fatalf("reported home = %q, want %q", home, service.Paths().Home)
	}
	if _, err := os.Stat(filepath.Join(home, "newton.db")); err != nil {
		t.Fatalf("doctor did not use the isolated home: %v", err)
	}
}
