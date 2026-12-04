package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"newton/internal/config"
	"newton/internal/domain"
	"newton/internal/embed"
	"newton/internal/index/vec"
	"newton/internal/store/blob"
	"newton/internal/store/sqlite"
)

// Check names, in report order. They are exported because `doctor --json` is a
// stable surface: an agent may key on them.
const (
	CheckBuild    = "build"
	CheckConfig   = "config"
	CheckDatabase = "database"
	CheckSchema   = "schema"
	CheckPragmas  = "pragmas"
	CheckBlobs    = "blobs"
	CheckTools    = "tools"
	CheckFonts    = "fonts"
	CheckIndex    = "index"
	CheckKeys     = "keys"
	CheckDisk     = "disk"
)

// CheckOrder is the order every doctor report uses.
var CheckOrder = []string{
	CheckBuild, CheckConfig, CheckDatabase, CheckSchema, CheckPragmas, CheckBlobs,
	CheckTools, CheckFonts, CheckIndex, CheckKeys, CheckDisk,
}

// Status is a check's outcome. Warnings never change the exit code (A9): a
// missing FFmpeg is normal on a fresh machine and must not fail Phase 0's exit
// criterion.
type Status string

// Check statuses.
const (
	StatusPass Status = "pass"
	StatusWarn Status = "warn"
	StatusFail Status = "fail"
	StatusSkip Status = "skip"
)

// Check is one line of the doctor report.
type Check struct {
	Name   string `json:"name"`
	Status Status `json:"status"`
	Detail string `json:"detail,omitempty"`
	Hint   string `json:"hint,omitempty"`
}

// Build is the build information the CLI injects; app never guesses a version.
type Build struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Date    string `json:"date"`
	Go      string `json:"go"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
}

// Report is the result of a doctor run.
type Report struct {
	Build         Build             `json:"-"`
	SchemaVersion int               `json:"schema_version"`
	Paths         map[string]string `json:"paths"`
	Checks        []Check           `json:"checks"`
}

// OK reports whether every check passed or warned. Any fail makes the report
// unhealthy; skip does not, because a skipped subsystem is not broken.
func (r Report) OK() bool {
	for _, check := range r.Checks {
		if check.Status == StatusFail {
			return false
		}
	}
	return true
}

// Check returns the named check.
func (r Report) Check(name string) (Check, bool) {
	for _, check := range r.Checks {
		if check.Name == name {
			return check, true
		}
	}
	return Check{}, false
}

func (r *Report) add(check Check) { r.Checks = append(r.Checks, check) }

// DoctorOptions configures a doctor run.
type DoctorOptions struct {
	// Offline is accepted and has no effect in Phase 0: nothing in the build
	// talks to the network yet (decision A7). It is still parsed and tested so
	// the CI command from §15.4 works.
	Offline bool
	Build   Build
}

// Doctor assembles the Phase 0 checks (plan §9.4, AC4). It returns a report for
// every outcome short of a canceled context: a health command that returns an
// error instead of a diagnosis is not useful.
func (s *Service) Doctor(ctx context.Context, opts DoctorOptions) (Report, error) {
	if err := ctx.Err(); err != nil {
		return Report{}, domain.E(domain.CodeCanceled, "doctor: context done").WithCause(err)
	}
	build := opts.Build
	if build.Go == "" {
		build.Go = runtime.Version()
	}
	if build.OS == "" {
		build.OS = runtime.GOOS
	}
	if build.Arch == "" {
		build.Arch = runtime.GOARCH
	}

	report := Report{Build: build, Paths: s.pathMap()}
	report.add(Check{
		Name:   CheckBuild,
		Status: StatusPass,
		Detail: fmt.Sprintf("newton %s (%s, %s) go %s %s/%s",
			build.Version, build.Commit, build.Date, build.Go, build.OS, build.Arch),
	})

	report.add(Check{
		Name:   CheckConfig,
		Status: StatusPass,
		Detail: s.configDetail(),
	})
	s.checkDatabase(ctx, &report)

	report.add(s.checkTools(ctx))
	report.add(Check{
		Name:   CheckFonts,
		Status: StatusSkip,
		Detail: "no font assets are embedded until Phase 3",
	})
	report.add(s.checkIndex(ctx))
	report.add(Check{
		Name:   CheckKeys,
		Status: StatusSkip,
		Detail: "provider keys are resolved in Phase 2",
	})
	report.add(checkDisk(s.paths.Home))
	return report, nil
}

// skipReason records checks that could not run because an earlier one failed,
// so the report always has the same shape.
func (r *Report) skipReason(names []string, reason string) {
	for _, name := range names {
		r.add(Check{Name: name, Status: StatusSkip, Detail: reason})
	}
}

func (s *Service) configDetail() string {
	root := s.cfg.ProjectRoot
	if root == "" {
		root = "(none)"
	}
	return fmt.Sprintf("home %s; project %s; %d keys resolved",
		s.paths.Home, root, len(s.cfg.Sources))
}

func (s *Service) pathMap() map[string]string {
	return map[string]string{
		"home":     s.paths.Home,
		"config":   s.paths.Config,
		"database": s.paths.Database,
		"blobs":    s.paths.Blobs,
		"cache":    s.paths.Cache,
		"models":   s.paths.Models,
	}
}

// checkDatabase opens, migrates and integrity-checks the library, then reports
// schema, pragmas and blobs. A database that cannot even be opened fails the
// check and skips the three that depend on it.
func (s *Service) checkDatabase(ctx context.Context, report *Report) {
	db, err := s.DB(ctx)
	if err != nil {
		if errors.Is(err, domain.ErrConfig) {
			// Open worked; the schema is from a newer build. That is a
			// schema failure, not a database failure.
			report.add(Check{Name: CheckDatabase, Status: StatusPass, Detail: "opened"})
			report.add(Check{
				Name:   CheckSchema,
				Status: StatusFail,
				Detail: firstMessage(err),
				Hint:   hintOf(err),
			})
			report.skipReason([]string{CheckPragmas, CheckBlobs}, "the database schema was refused")
			return
		}
		report.add(Check{
			Name:   CheckDatabase,
			Status: StatusFail,
			Detail: firstMessage(err),
			Hint:   hintOf(err),
		})
		report.skipReason([]string{CheckSchema, CheckPragmas, CheckBlobs}, "the database did not open")
		return
	}

	if err := db.IntegrityCheck(ctx); err != nil {
		report.add(Check{
			Name:   CheckDatabase,
			Status: StatusFail,
			Detail: firstMessage(err),
			Hint:   "restore the library from a backup; a corrupt database is not repaired in place",
		})
	} else {
		report.add(Check{Name: CheckDatabase, Status: StatusPass, Detail: "PRAGMA integrity_check returned ok"})
	}

	version, versionErr := db.SchemaVersion(ctx)
	report.SchemaVersion = version
	want := sqlite.LatestVersion()
	switch {
	case versionErr != nil:
		report.add(Check{
			Name: CheckSchema, Status: StatusFail,
			Detail: firstMessage(versionErr), Hint: hintOf(versionErr),
		})
	case version != want:
		report.add(Check{
			Name: CheckSchema, Status: StatusFail,
			Detail: fmt.Sprintf("schema version %d, want %d", version, want),
			Hint:   "run newton doctor again after upgrading; the store migrates on open",
		})
	default:
		report.add(Check{
			Name: CheckSchema, Status: StatusPass,
			Detail: fmt.Sprintf("schema version %d is current", version),
		})
	}

	pragmas, pragmaErr := db.Pragmas(ctx)
	if pragmaErr != nil {
		report.add(Check{
			Name: CheckPragmas, Status: StatusFail,
			Detail: firstMessage(pragmaErr), Hint: hintOf(pragmaErr),
		})
	} else {
		report.add(checkPragmas(pragmas))
	}

	report.add(s.checkBlobs(ctx, db))
}

func checkPragmas(pragmas map[string]string) Check {
	var problems []string
	if !strings.EqualFold(pragmas["journal_mode"], "wal") {
		problems = append(problems, "journal_mode is "+pragmas["journal_mode"]+", want wal")
	}
	if pragmas["foreign_keys"] != "1" {
		problems = append(problems, "foreign_keys is off")
	}
	if len(problems) > 0 {
		return Check{
			Name: CheckPragmas, Status: StatusWarn,
			Detail: strings.Join(problems, "; "),
			Hint:   "a pragma mismatch means the DSN is wrong; report it as a bug",
		}
	}
	return Check{
		Name: CheckPragmas, Status: StatusPass,
		Detail: fmt.Sprintf("journal_mode=wal foreign_keys=on busy_timeout=%sms synchronous=normal",
			pragmas["busy_timeout"]),
	}
}

// blobStatter is the optional capability the real CAS and the in-memory fake
// both provide. It is not part of ports.BlobStore because a remote store may
// not be able to answer it cheaply.
type blobStatter interface {
	Stats(ctx context.Context, live func(domain.BlobRef) bool) (blob.Stats, error)
}

func (s *Service) checkBlobs(ctx context.Context, db *sqlite.DB) Check {
	stats, ok := s.blobs.(blobStatter)
	if !ok {
		return Check{Name: CheckBlobs, Status: StatusSkip, Detail: "the blob store cannot report statistics"}
	}
	refs, err := db.LiveBlobRefs(ctx)
	if err != nil {
		return Check{
			Name: CheckBlobs, Status: StatusFail,
			Detail: firstMessage(err), Hint: hintOf(err),
		}
	}
	live := make(map[domain.BlobRef]bool, len(refs))
	for _, ref := range refs {
		live[ref] = true
	}
	result, err := stats.Stats(ctx, func(ref domain.BlobRef) bool { return live[ref] })
	if err != nil {
		return Check{
			Name: CheckBlobs, Status: StatusFail,
			Detail: firstMessage(err), Hint: hintOf(err),
		}
	}
	if result.OrphanFiles > 0 {
		return Check{
			Name: CheckBlobs, Status: StatusWarn,
			Detail: fmt.Sprintf("%d blobs, %d bytes; %d orphaned files, %d bytes",
				result.Files, result.Bytes, result.OrphanFiles, result.OrphanBytes),
			Hint: "orphaned blobs are not deleted in Phase 0; collection runs in a later phase",
		}
	}
	return Check{
		Name: CheckBlobs, Status: StatusPass,
		Detail: fmt.Sprintf("%d blobs, %d bytes", result.Files, result.Bytes),
	}
}

// checkTools looks for FFmpeg. Absence is a warning, not a failure: FFmpeg is
// required from Phase 1, and a fresh machine without it must still pass the
// Phase 0 exit criterion (A9).
func (s *Service) checkTools(ctx context.Context) Check {
	const hint = "install ffmpeg >= 6.0 (and ffprobe); Newton needs it from Phase 1, not for doctor"
	var found []string
	var missing []string
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			missing = append(missing, tool)
			continue
		}
		found = append(found, path)
	}
	if len(missing) > 0 {
		detail := "not found on PATH: " + strings.Join(missing, ", ")
		if len(found) > 0 {
			detail += "; found: " + strings.Join(found, ", ")
		}
		return Check{Name: CheckTools, Status: StatusWarn, Detail: detail, Hint: hint}
	}

	// Report the build string so a version mismatch is diagnosable from the
	// report instead of a failed ingest. The probe is bounded and optional:
	// presence alone still passes.
	build := ""
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "ffmpeg", "-version").Output(); err == nil {
		if line, _, ok := strings.Cut(string(out), "\n"); ok {
			build = "; " + strings.TrimSpace(line)
		} else {
			build = "; " + strings.TrimSpace(string(out))
		}
	}
	return Check{
		Name: CheckTools, Status: StatusPass,
		Detail: "found " + strings.Join(found, ", ") + build,
	}
}

// checkIndex reports the configured vector backend's real residency. A backend
// that is configured but not implemented is a warning, not a failure: the rest
// of the library still works, and the fix is configuration.
func (s *Service) checkIndex(ctx context.Context) Check {
	backend := s.cfg.Config.Index.VectorBackend
	if backend != config.VectorExact {
		return Check{
			Name: CheckIndex, Status: StatusWarn,
			Detail: fmt.Sprintf("vector_backend = %q is not implemented", backend),
			Hint:   "set index.vector_backend = \"exact\"",
		}
	}
	db, err := s.DB(ctx)
	if err != nil {
		return Check{
			Name: CheckIndex, Status: StatusFail,
			Detail: firstMessage(err), Hint: hintOf(err),
		}
	}
	embedder := embed.NewHash(embed.DefaultDim)
	index := vec.New(db)
	if err := index.Ensure(ctx, embedder.Identity()); err != nil {
		return Check{
			Name: CheckIndex, Status: StatusFail,
			Detail: firstMessage(err), Hint: hintOf(err),
		}
	}
	stats, err := index.Stats(ctx)
	if err != nil {
		return Check{
			Name: CheckIndex, Status: StatusFail,
			Detail: firstMessage(err), Hint: hintOf(err),
		}
	}
	identity := stats.Identity
	return Check{
		Name: CheckIndex, Status: StatusPass,
		Detail: fmt.Sprintf("exact: %d vectors, dim %d, %d bytes; embedder %s/%s",
			stats.Rows, stats.Dim, stats.Bytes, identity.Model, identity.Revision),
	}
}

// checkDisk warns below 1 GB free on the home volume. The filesystem call is
// per-OS (disk_windows.go / disk_unix.go) because Go's stdlib has no portable
// statfs and a single syscall package would break CGO-free builds.
func checkDisk(home string) Check {
	if _, err := os.Stat(home); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Check{
				Name: CheckDisk, Status: StatusPass,
				Detail: "state directory does not exist yet; nothing is consuming space",
			}
		}
		return Check{
			Name: CheckDisk, Status: StatusSkip,
			Detail: "cannot stat the state directory",
		}
	}
	free, err := freeBytes(home)
	if err != nil {
		return Check{
			Name: CheckDisk, Status: StatusSkip,
			Detail: fmt.Sprintf("cannot determine free space: %v", err),
		}
	}
	const warnBelow = 1 << 30
	if free < warnBelow {
		return Check{
			Name: CheckDisk, Status: StatusWarn,
			Detail: fmt.Sprintf("%d bytes free on the home volume", free),
			Hint:   "free at least 1 GB before ingesting references or rendering",
		}
	}
	return Check{
		Name: CheckDisk, Status: StatusPass,
		Detail: fmt.Sprintf("%d bytes free on the home volume", free),
	}
}
