# NEWTON — Phase 0 Implementation Plan

**Phase:** 0 — Skeleton and invariants (`NEWTON_ARCHITECTURE.md` §17).
**Goal:** a single binary that opens a real SQLite library, migrates it, creates and reads a project,
reports its own health, and proves its package boundaries in CI. No analysis, no LLM, no pixels.
**Status:** plan only. No code exists yet.

**Source of truth:** `NEWTON_ARCHITECTURE.md` (revision 2). Where this plan is silent, that document
decides. Where this plan disagrees with it, that is an ambiguity listed in §2, not a redesign.

**Environment assumed:** Go 1.27.2, `CGO_ENABLED=0`, Windows dev machine, `modernc.org/sqlite` v1.63.0
(per ADR-003), `github.com/oklog/ulid/v2`, `github.com/BurntSushi/toml`, `github.com/spf13/cobra`.
Nothing else is added in Phase 0.

---

## 1. Scope

**In scope:** `go.mod`; `domain` (ids, time, project/theme, errors); `ports` (clock, blob);
`config` (layering, validation, paths); `obs`; `store/sqlite` (open, pragmas, migrations, transactions,
project repo, diagnostics); `store/blob`; a minimal `app` (init, doctor); `iface/cli` (`init`, `doctor`,
`config`, `version`); the import-matrix test.

**Out of scope, explicitly:** LLM/embedder ports and adapters, `analysis`, `media`, `compose`, `raster`,
`render`, `eval`, `knowledge`, `index/*`, `jobs`, `pipeline`, `iface/mcp`, `iface/tui`, recipe/storyboard
types, blob GC as a user-facing command, any network call, any FFmpeg invocation.

**Effort:** ~5 working days (architecture says "≈1 week"); §11 splits it into nine steps with gates.

---

## 2. Ambiguities and contradictions to resolve before coding

These are real gaps between the documents, or places where implementing Phase 0 forces a decision the
architecture leaves open. Each has a **proposed default**; the plan assumes it. If one is wrong, the
affected step changes, so these should be confirmed first — they are cheap now and expensive in step 6.

| # | Question | Proposed default | Cost if wrong |
|---|---|---|---|
| **A1** | `§17` Phase 0 does not list `internal/app`, but §2.2 forbids `iface/*` from importing `store`. `init` and `doctor` are use cases. | Add a minimal `app` (service, project, maintain). No architecture change: §4.1 already has `app/`, §2.2 already allows `iface → app`. | `init`/`doctor` would sit in the CLI and violate the import matrix on day one. |
| **A2** | A project needs an identity, but `[project]` in §14.1 has no `id`, and there is no project-local file in the tree. | `newton init` writes `.newton/config.toml` with `[project] id = "prj_…"` plus name/fps/size; the DB row is authoritative, the file is a pointer. `--project` overrides. | Commands need `--project` on every invocation, or a second config file concept appears. |
| **A3** | §12.1 lists `config get`, `config set`, `config path`; §14.1 instead documents `config check --explain`. Two names for one diagnostic. `set` also needs round-trip TOML editing and is only meaningful once real keys exist. | Phase 0 ships `config path` and `config show [--explain]` (value + source); `get`/`set`/`check` are deferred to Phase 2, which is when the architecture's two names must be reconciled. | Low; these are additive, but the architecture should end up with one name. |
| **A4** | §14.4 defines the error taxonomy but no package owns it; `domain` may import only stdlib. | `internal/domain/errors.go`: `Code`, `*Error` with `Code/Message/Detail/Hint/cause`, `errors.Is` support. CLI maps `Code → exit code`. | If the taxonomy lands in `iface`, `app` cannot return typed errors. |
| **A5** | §14.1 says unknown config keys are errors, but the same sample contains `[roles]`, `[analysis]`, `[render]`, `[budget]` that Phase 0 does not use. Strict + phased = a Phase 0 binary rejects a valid Phase 2 config. | Define the **full** v1 config struct now; every field is validated and inert until its phase. Strictness then means "unknown to v1", not "unknown to this build". | Either strictness is dropped (typos go unnoticed) or configs break across versions. |
| **A6** | §5.4 calls blobs "refcounted" but `ports.BlobStore.GC(live func(BlobRef) bool)` computes liveness externally. | Liveness is **derived** (a query over `reference.sha256`), never stored. No `blob` table. "Refcounted" in §5.4 is prose for "derived liveness". | A refcount column would be a second source of truth that drifts. |
| **A7** | §15.4 runs `newton doctor --offline`; §12.1 does not list the flag. | `doctor` gets `--offline` (skip network checks) and `--gc-blobs` is *not* added. In Phase 0 `--offline` is a no-op that is still parsed and tested. | CI command in §15.4 would fail with usage exit 2. |
| **A8** | `newton init --fps 30` (transcript) vs `fps = "30/1"` (config) vs `fps_num/fps_den` (schema). | One parser: accept `30`, `30/1`, `30000/1001`, and `29.97` (→ `2997/100`); canonicalise to a reduced fraction; store num/den; print as `num/den`. Reject non-positive and > 240 fps. | Three parsers appear, or 29.97 becomes 30 and every frame drifts. |
| **A9** | `doctor` must "report every dependency", but FFmpeg is not required until Phase 1 and missing tools map to exit 5. | Missing FFmpeg/ffprobe is `warn`, exit stays 0, `Hint` names the requirement. Only DB corruption / unreadable config are `fail`. | `newton doctor` exits 5 on every machine without FFmpeg, breaking the Phase 0 exit criterion. |
| **A10** | Exit codes cover 0/1/2/3/4/5; a duplicate project name is none of them. | `ErrConflict` (project name taken) maps to **3** (validation failure, user must choose another name), with `Hint`. `not_found` maps to **1**. | A new exit code is invented ad hoc. |
| **A11** | IDs are ULIDs, but tests that snapshot JSON need stability. | IDs come from `crypto/rand` via `ulid.Make`; tests never assert exact ids, only prefix and parseability. No injectable entropy in Phase 0. | Golden-file tests become flaky and get weakened. |
| **A12** | §11.3 records `newton: 0.4.1`; nothing defines where the version string lives. | `cmd/newton/main.go` declares `var version, commit, date = "dev", "none", "unknown"` and passes a `cli.BuildInfo` in. Set via `-ldflags`. No new package. | A `internal/version` package appears that §4.1 does not list. |
| **A13** | `project.tokens_json` is `NOT NULL`, but no default token document is specified. | `domain.DefaultTheme(width, height)` with `schema_version: 1`, palette `#0B0B0C/#F4F1EA/#E4572E`, type scale `[96,64,40,28]`, 12-col grid, `decisive` motion character. Validated by `Theme.Validate`. | Phase 0 must write `{}` or `NULL`-like junk into a column every later phase reads. |
| **A14** | Migrations are forward-only, but §5.3 shows the full v1 schema while Phase 0 only needs `project`. | `0001_init.sql` creates the **full v1 base schema** (all §5.3 tables, no derived tables). Derived tables (`search_doc`, `vec_d*`) are created by their adapters later. | Incremental: 10 tables arrive as 6–8 later migrations; full: unused tables exist for 2 phases. |
| **A15** | `store/blob` must GC, but no CLI command exists for it and Phase 0 has no references. | GC is implemented and unit-tested at package level; no CLI surface until Phase 1. `doctor` only reports orphan count/bytes. | Dead code with no proof it works — worse than a tested unused function. |
| **A16** | `~/.newton` is hard-coded in §5.4; tests need an isolated home. | `--home` flag `< NEWTON_HOME < os.UserHomeDir()/.newton`. Documented as a test/CI seam, not a user feature. | Tests write to the developer's real library. |
| **A17** | `internal/arch_test.go` implies a package in `internal/` with no other source. | Add `internal/doc.go` (`package internal`, doc comment only) to anchor the directory, then `arch_test.go` in `package internal_test`. | A test-only directory is legal but fragile; the anchor costs one file. |
| **A18** | CI wants `-race`, but `-race` requires cgo, and the product is `CGO_ENABLED=0`. | One Linux CI job runs `CGO_ENABLED=1 go test -race ./internal/store/... ./internal/app/...`; the product build stays CGO-free everywhere. | Store concurrency is never race-tested, or the CGO-free claim quietly breaks. |
| **A19** | Duplicate project names: §5.3 has no `UNIQUE` on `project.name`. | Add `CREATE UNIQUE INDEX project_name_uq ON project(name COLLATE NOCASE)` in `0001_init.sql`; `init` returns `ErrConflict`. | Two projects share a name and `--project <name>` becomes ambiguous forever. |

**Two things that look like contradictions but are not:** (a) `domain` has no conversion between
`Millis` and `Frame` — §2.3 says conversion happens only in `compose`, so Phase 0 ships the types and
their interval algebra, not the conversion; (b) `app` exists in Phase 0 even though Phase 0 has "no
features", because `init` and `doctor` are use cases, not transport.

---

## 3. Package and file plan

Everything below is new. Line counts are estimates for sizing, not targets.

```
newton/
├── go.mod                                   # module newton, go 1.27, 4 direct deps
├── cmd/
│   └── newton/
│       ├── main.go                          # 40   build info vars, Execute, os.Exit
│       └── main_test.go                     # 60   exit-code smoke via exec of built binary (opt-in)
├── internal/
│   ├── doc.go                               # 10   package internal anchor (A17)
│   ├── arch_test.go                         # 160  import matrix + domain-stdlib-only
│   ├── domain/
│   │   ├── ids.go                           # 90   ProjectID, prefix+ULID, parse/format
│   │   ├── time.go                          # 190  Millis, Frame, Rate, TimeRange, FrameRange
│   │   ├── project.go                       # 210  Project, ProjectStatus, Theme, DesignTokens
│   │   ├── errors.go                        # 120  Code, Error, Is, sentinels, helpers
│   │   ├── blob.go                          # 60   BlobRef (hex sha256 + size)
│   │   ├── ids_test.go                      # 80
│   │   ├── time_test.go                     # 180
│   │   ├── project_test.go                  # 140
│   │   └── errors_test.go                   # 70
│   ├── ports/
│   │   ├── clock.go                         # 25   Clock
│   │   ├── blob.go                          # 45   BlobStore
│   │   └── fakes/
│   │       └── clock.go                     # 35   FixedClock
│   ├── config/
│   │   ├── config.go                        # 150  Config struct (full v1), enums, defaults
│   │   ├── layers.go                        # 220  layer merge, provenance, env mapping, strict decode
│   │   ├── paths.go                         # 80   home resolution, DB/blobs/cache/models paths
│   │   ├── validate.go                      # 180  per-field validation, joined errors
│   │   ├── config_test.go                   # 220  precedence, unknown keys, types, explain
│   │   ├── layers_test.go                   # 160  merge + env parsing edge cases
│   │   └── validate_test.go                 # 140
│   ├── obs/
│   │   ├── log.go                           # 110  slog setup, level/format from flags+env
│   │   ├── fields.go                        # 80   ctx attrs: project_id, job_id, stage, ref_id
│   │   ├── redact.go                        # 110  secret registry + masking handler
│   │   └── log_test.go                      # 140  JSON shape, redaction, level filtering
│   ├── store/
│   │   ├── sqlite/
│   │   │   ├── sqlite.go                    # 170  DSN, read pool, writer, Open/Close, ping
│   │   │   ├── tx.go                        # 130  WithTx, execer, ctx-carrying tx, panic rollback
│   │   │   ├── migrate.go                   # 140  embed FS, ordering, one tx per file, version guard
│   │   │   ├── project_repo.go              # 150  Create/Get/List/NameExists + mapping
│   │   │   ├── diagnostics.go               # 120  integrity_check, counts, version, pragma report
│   │   │   ├── schema/0001_init.sql         # 260  §5.3 full base schema + indexes
│   │   │   ├── sqlite_test.go               # 180  open/pragmas/WAL/read-only behaviour
│   │   │   ├── tx_test.go                   # 160  rollback, panic, nesting, deadlock (A18 in CI)
│   │   │   ├── migrate_test.go              # 150  empty→1, idempotent, future-version refusal
│   │   │   └── project_repo_test.go         # 170  round-trip, mapping, conflict, FK
│   │   └── blob/
│   │       ├── cas.go                       # 180  Put (stream+hash+temp+rename), Open, Path, stat
│   │       ├── gc.go                        # 110  Walk, GC(live), Stats
│   │       ├── cas_test.go                  # 180  dedupe, atomicity, corrupt/short file, Windows rename
│   │       └── gc_test.go                   # 110  live/dead, freed bytes, no-op on empty
│   ├── app/
│   │   ├── service.go                       # 110  Deps, New, Close, validation of deps
│   │   ├── project.go                       # 140  InitProject, OpenProject, ListProjects
│   │   ├── maintain.go                      # 200  Doctor: assemble checks from store/blob/config
│   │   ├── project_test.go                  # 160
│   │   └── maintain_test.go                 # 150  warn vs fail, offline, empty DB
│   └── iface/
│       └── cli/
│           ├── cli.go                       # 190  root cmd, global flags, service wiring, Execute
│           ├── init.go                      # 100  init command
│           ├── doctor.go                    # 120  doctor command + text/JSON rendering
│           ├── config.go                    # 130  path / show / show --explain
│           ├── version.go                   # 50   version command
│           ├── output.go                    # 120  envelope, human formatting, --quiet
│           ├── exit.go                      # 90   Code→exit mapping, usage errors
│           └── cli_test.go                  # 260  commands, exit codes, JSON stability
```

**Production ≈ 4,000 LOC; tests ≈ 3,000 LOC.** If it lands much above that, a package is doing someone
else's job.

**Import rules to verify at every step (from §2.2):** `domain` → stdlib only; `ports` → `domain`;
`config`, `obs` → stdlib (+ `toml`); `store/*` → `domain`, `ports`; `app` → `domain`, `ports`,
`store`, `config`, `obs`; `iface/cli` → `app`, `config`, `obs`; `cmd/newton` → anything (wiring only).

---

## 4. Domain types to freeze in Phase 0

Only these. Everything in §4.1 not listed here is deferred.

```go
// domain/time.go
type Millis int64                      // source-media time, Unix-ms-compatible
type Frame  int64                      // output frame index, integer
type Rate   struct{ Num, Den int64 }   // 30000/1001, 30/1

func ParseRate(s string) (Rate, error) // "30" | "30/1" | "30000/1001" | "29.97" (A8)
func (r Rate) Validate() error         // Num>0, Den>0, Num/Den <= 240, reduced
func (r Rate) String() string          // "num/den", always canonical

type TimeRange  struct{ Start, End Millis }  // half-open [Start, End)
type FrameRange struct{ Start, End Frame }

func (r TimeRange) Valid() bool
func (r TimeRange) Duration() Millis
func (r TimeRange) Contains(t Millis) bool
func (r TimeRange) Overlaps(o TimeRange) bool   // adjacency is NOT overlap
```

No `Millis → Frame` conversion exists here (that is `compose`'s job, §2.3). Phase 0 tests assert that
`[0,100)` and `[100,200)` do not overlap and that `Duration` is `End-Start`.

```go
// domain/ids.go
type ProjectID string

const ProjectIDPrefix = "prj_"

func NewProjectID() ProjectID                       // prefix + ULID (crypto/rand)
func ParseProjectID(s string) (ProjectID, error)    // prefix, length, Crockford alphabet
func (p ProjectID) String() string
func (p ProjectID) IsZero() bool
```

Adding `ReferenceID`, `SegmentID`, … in later phases is ~12 lines each; Phase 0 does not pre-create
unused ID types.

```go
// domain/project.go
type ProjectStatus string  // draft|directing|approved|producing|done|failed

type Project struct {
    ID         ProjectID
    Name       string
    Rate       Rate
    Width      int
    Height     int
    Tokens     Theme
    Status     ProjectStatus
    LeaseOwner string      // "" = unleased
    LeaseUntil *Millis
    CreatedAt  Millis
    UpdatedAt  Millis
}

type Theme struct {          // serialised into project.tokens_json
    SchemaVersion int
    Palette       Palette     // BG, Ink, Accent (hex)
    Type          TypeScale   // Display, Body string; Scale []int
    Grid          Grid        // Cols, Margin, Gutter int
    Motion        MotionDefaults
}

func DefaultTheme(width, height int) Theme   // A13
func (t Theme) Validate() error
func (p Project) Validate() error            // name, rate, size, theme
```

`Project.Brief` is deliberately absent until Phase 4: `brief_json` is nullable and the column stays
NULL. Adding the field later is additive and does not change the table.

```go
// domain/errors.go
type Code string

const (
    CodeValidation  Code = "validation"
    CodeConfig      Code = "config"
    CodeConflict    Code = "conflict"
    CodeNotFound    Code = "not_found"
    CodeToolMissing Code = "tool_missing"
    CodeInternal    Code = "internal"
)

type Error struct {
    Code    Code
    Message string
    Detail  string   // optional, already redacted by obs before crossing a surface
    Hint    string   // "what to do next", shown by the CLI
    cause   error
}

func E(code Code, format string, args ...any) *Error
func (e *Error) WithHint(format string, args ...any) *Error
func (e *Error) WithDetail(format string, args ...any) *Error
func (e *Error) WithCause(err error) *Error
func (e *Error) Error() string
func (e *Error) Unwrap() error
func (e *Error) Is(target error) bool   // code equality, not pointer identity
func CodeOf(err error) Code             // "" when unknown → CodeInternal
```

`errors.Is(err, domain.ErrValidation)` works through wrapping; the CLI never inspects strings
(§14.4's "never return raw `err.Error()` to a client").

```go
// domain/blob.go
type BlobRef struct {
    SHA256 [32]byte
    Size   int64
}
func (b BlobRef) Hex() string        // lowercase hex
func (b BlobRef) String() string     // "sha256:<hex>"
func ParseBlobRef(hex string, size int64) (BlobRef, error)
```

---

## 5. Ports at Phase 0

Two interfaces only. The rest of §6 arrives with the packages that consume them; defining them now
would be guessing at their consumers.

```go
// ports/clock.go
type Clock interface{ Now() time.Time }

// ports/blob.go  (signatures verbatim from §6; only BlobRef is qualified)
type BlobStore interface {
    Put(ctx context.Context, r io.Reader) (domain.BlobRef, error)
    Open(ctx context.Context, ref domain.BlobRef) (io.ReadCloser, error)
    Path(ref domain.BlobRef) string
    GC(ctx context.Context, live func(domain.BlobRef) bool) (int64, error)   // bytes freed
}
```

`BlobRef` lives in `domain` (§6 writes it unqualified; it is a value type with no I/O and is also
referenced later by `domain.Reference` and the render manifest). `GCStats` is a package-local struct in
`store/blob`, returned by its own `Stats` method for `doctor`, not part of the port.

`ports/fakes/clock.go` provides `FixedClock` (per ADR-004: every port has a fake). `ports` imports
`domain` and stdlib only; the blob port does not mention filesystem types, which is what lets a remote
CAS replace it later.

**Deliberately not defined yet:** `ports.Store`, `ports.LLM`, `ports.Embedder`, `ports.Renderer`,
`ports.Notifier`, `ports.Keyring`. §6 does not define a `Store` port at all — the store is a concrete
`*sqlite.DB` consumed by `app` — and inventing one now would fix an abstraction before its consumers
exist. Phase 1 owns that decision.

---

## 6. Configuration

### 6.1 Layers and precedence

```
defaults  <  user config (~/.newton/config.toml)  <  project config (.newton/config.toml, discovered
          by walking up from cwd)  <  NEWTON_* env  <  flags
```

Implementation: each layer decodes into `map[string]any`; maps are deep-merged in order while recording
`path → layer name` in a provenance map; the merged map is strict-decoded into `Config` once. This
gives `config show --explain` for free and makes "unknown key" a single check against the struct
(`MetaData.Undecoded()`), not one per layer.

```go
type Options struct {
    Home       string    // A16: flag > NEWTON_HOME > os.UserHomeDir()/.newton
    ConfigPath string    // --config, overrides user config only
    ProjectID  string    // --project; "" = use [project] id from project config
    WorkDir    string    // discovery root, default "."
    Env        []string  // injected for tests ("K=V")
}

type Resolved struct {
    Config      Config
    Sources     map[string]string // "render.crf" → "project", "env", "default"
    Paths       Paths
    ProjectRoot string            // dir holding .newton/config.toml, "" if none
}

func Load(opts Options) (Resolved, error)
```

### 6.2 The struct (full v1, A5)

```go
type Config struct {
    Project  ProjectConfig  // ID, Name, FPS string, Size [2]int
    Roles    map[string]string
    Analysis AnalysisConfig // Level enum, ProxyHeight int, ScdetThreshold int
    Index    IndexConfig    // VectorBackend enum: exact|vec0
    Render   RenderConfig   // Raster enum: canvas|chrome; CRF int; KeepFrames bool
    Budget   BudgetConfig   // PerRenderUSD float64
}
```

All fields exist and are validated in Phase 0; `Roles`, `Analysis`, `Index`, `Render`, `Budget` are
read by nothing yet. That is the point of A5: a Phase 2 config must not be rejected by a Phase 0 binary.

`[project] id` is added relative to §14.1 (A2). Defaults: `fps = "30/1"`, `size = [1920, 1080]`,
`level = "standard"`, `proxy_height = 720`, `scdet_threshold = 12`, `vector_backend = "exact"`,
`raster = "canvas"`, `crf = 18`, `keep_frames = false`, `per_render_usd = 2.00`.

### 6.3 Validation rules

| Field | Rule | Failure |
|---|---|---|
| `project.id` | parses as `ProjectID`, prefix `prj_` | error, names the file and key |
| `project.name` | 1–64 chars, no path separators | error |
| `project.fps` | `ParseRate` succeeds; 1–240 fps | error |
| `project.size` | 16 ≤ w,h ≤ 7680, both even | error (H.264 4:2:0 constraint, stated in the message) |
| `roles.*` | non-empty `provider/model` string | error |
| `analysis.level` | `structural`, `standard` or `deep` | error |
| `analysis.proxy_height` | 144–2160, even | error |
| `analysis.scdet_threshold` | 0–100 | error |
| `index.vector_backend` | `exact` or `vec0` | error |
| `render.raster` | `canvas` or `chrome` | error |
| `render.crf` | 0–51 | error |
| `budget.per_render_usd` | ≥ 0 | error |

Validation returns **all** failures joined (`errors.Join`), each rendered as
`<file>:<key>: <problem>`; the CLI prints them together with exit 3. One error per run is how config
validation becomes whack-a-mole.

### 6.4 Error handling in config

- Unknown key → `CodeConfig` with `Hint: "remove it or check the spelling"` and the key path.
- File unreadable → `CodeConfig` + path + `os` error as cause (never swallowed).
- No home directory → `CodeConfig` + hint to set `NEWTON_HOME`.
- Env var unparseable → `CodeConfig` naming the variable and the expected shape.
- Missing project config while `--project` absent → `CodeNotFound` + hint `run newton init` or pass
  `--project`.

---

## 7. SQLite

### 7.1 Opening

Two handles on one file (§14.2), one DSN builder:

```
reader: file:<path>?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)
writer: same + &_pragma=synchronous(NORMAL)&_txlock=immediate
```

- `journal_mode=WAL` is persistent in the file but harmless to set; `foreign_keys`, `busy_timeout`,
  `synchronous` are per-connection and therefore must be in the DSN, not in a one-off `Exec`.
- `_txlock=immediate` on the writer is what makes `WithTx` start with `BEGIN IMMEDIATE`, avoiding
  `SQLITE_BUSY_SNAPSHOT` when a deferred transaction upgrades read→write under a concurrent reader.
- Reader pool `SetMaxOpenConns(NumCPU)`, `SetMaxIdleConns(NumCPU)`, `SetConnMaxLifetime(0)`.
- Writer `SetMaxOpenConns(1)`, `SetConnMaxIdleTime(0)`.
- `Open` verifies `PRAGMA journal_mode` actually returned `wal` and fails with `CodeInternal` otherwise
  (a network share can silently refuse WAL; that must not be discovered at ingest time).
- Directory creation for the parent path is the caller's job (`config.Paths`), not the store's.

### 7.2 Migrations

- `schema/0001_init.sql` embedded with `go:embed`, files named `NNNN_name.sql`, sorted lexicographically,
  version = numeric prefix. Non-contiguous versions are a startup error.
- Each file applies in **one transaction**, including its `INSERT INTO schema_version`. DDL is
  transactional in SQLite, so a failed migration leaves no partial schema.
- `schema_version(version INTEGER NOT NULL, applied_at INTEGER NOT NULL)`; latest = `MAX(version)`;
  one row per applied migration, no updates. `applied_at` is Unix ms from `ports.Clock`.
- **Refuse to run against a newer database:** if `MAX(version) > max(embedded)`, return `CodeConfig`
  with hint "this library was created by a newer newton". Silent downgrade is data loss.
- **Decision A14:** `0001_init.sql` creates the full v1 base schema from §5.3: `schema_version`,
  `project`, `reference`, `segment` (+2 indexes), `observation` (+index), `embedding`, `recipe`,
  `storyboard`, `approval`, `render`, `job` (+index), `stage_run`, plus
  `CREATE UNIQUE INDEX project_name_uq ON project(name COLLATE NOCASE)` (A19).
  Derived tables are **not** created here: `search_doc` belongs to `index/fts` and `vec_d{dim}` to the
  optional `vec0` adapter (§5.3 as revised).
- No down migrations. Restore-from-backup is documented in the migration README comment.

### 7.3 Transactions

```go
func (db *DB) WithTx(ctx context.Context, fn func(context.Context, *sql.Tx) error) error
```

- Reentrant: if `ctx` already carries a `*sql.Tx`, `fn` is called with it (no second connection, no
  deadlock). `WithTx` is the **only** exported way to start one.
- `defer` rollback on error or panic; repanic after rollback.
- `execer` interface (`ExecContext`, `QueryContext`, `QueryRowContext`) is what repos accept, so the
  same repo code runs inside and outside a transaction, and `*sql.DB` is not in scope where the
  mistake is possible.
- **§14.2 rule enforced here, not by convention:** reads whose results the transaction needs happen
  before `Begin`; anything else takes `*sql.Tx`. `tx_test.go` contains
  `TestTxDoesNotSelfDeadlock` (2 s context, expect `CodeInternal` naming the timeout) and
  `TestWithTxNestedReusesTx` (must not block).
- No external call (FFmpeg, HTTP, model) inside a transaction. Phase 0 has none, so this is a review
  rule with a comment in `tx.go`, not a test.

### 7.4 Repositories (Phase 0: project only)

```go
func (r *ProjectRepo) Create(ctx context.Context, p domain.Project) error
func (r *ProjectRepo) Get(ctx context.Context, id domain.ProjectID) (domain.Project, error)
func (r *ProjectRepo) List(ctx context.Context) ([]domain.Project, error)
func (r *ProjectRepo) NameExists(ctx context.Context, name string) (bool, error)
```

Mapping is explicit row↔domain (§5.2): no struct tags on domain types, `sql.NullString`/`NullInt64`
scanning confined to `project_repo.go`, `tokens_json` marshalled/unmarshalled in one place. Create
detects the unique-name violation and returns `ErrConflict` (A10/A19), not a raw driver error.

`diagnostics.go` exposes `IntegrityCheck`, `SchemaVersion`, `TableCounts` (used by doctor).

---

## 8. Blob store

- Path: `<home>/blobs/<h[0:2]>/<h[2:4]>/<hex>` from the SHA-256 of the content (§5.4).
- `Put` streams through `io.TeeReader` into `sha256`, writes to `<final>.tmp-<rand>`, `Sync`, then
  `os.Rename`. If the destination exists, compare size, discard the temp, return the existing ref
  (dedupe is the normal case, not an error).
- Windows: `os.Rename` over an existing file fails; the exists-check-then-rename path is what makes
  this work, and `cas_test.go` covers it explicitly.
- `Open` verifies the file size matches `BlobRef.Size` and returns `CodeInternal` on mismatch (a
  truncated blob must not reach FFmpeg).
- `GC(live func(BlobRef) bool) (int64, error)` walks shards, deletes dead refs, returns bytes freed
  (§6 signature). Counting them is `Stats() (Stats, error)`, a package-local method used by `doctor`.
  Liveness is caller-supplied (A6); Phase 0's only caller is `doctor`, which reports and does not
  delete.
- No refcount table, no lock files, no concurrent-writer protocol beyond rename atomicity. Two processes
  writing the same content is a dedupe, not a race.

---

## 9. CLI

### 9.1 Commands in Phase 0

| Command | Behaviour | Exit |
|---|---|---|
| `newton version` | prints version/commit/date/go/os/arch | 0 |
| `newton init <name> [--fps] [--size] [--project]` | validates, creates project row, writes `.newton/config.toml` with `[project] id`, prints `project <name> created (<id>)` | 0 / 3 |
| `newton doctor [--offline] [--json]` | runs checks, prints text or JSON | 0 (warn ok) / 1 / 5 |
| `newton config path` | prints resolved user config path | 0 |
| `newton config show [--json]` | prints resolved config | 0 / 3 |
| `newton config show --explain` | prints `key = value  (source)` per leaf | 0 / 3 |
| `newton --help`, `<cmd> --help` | usage | 0 |
| unknown command / bad flag | usage error to stderr | 2 |

Global persistent flags: `--project`, `--json`, `--quiet`, `--log-level`, `--config`, `--home`.
`init`'s `--fps`/`--size` are the only flags that feed config values, and only for the row it creates.

`newton init` is the one command that writes a config file. It refuses to overwrite an existing
`.newton/config.toml` (`CodeConflict`, hint to pass `--project` or remove the file), and it does not
touch `out/` or create render directories.

### 9.2 Output contract

- **stdout is data**, stderr is progress/logs (§12.1), so `newton config show | jq` works.
- Human output is one line per fact; no tables, no colour when not a TTY.
- JSON envelope for every command: `{"ok":true,"data":{…}}` /
  `{"ok":false,"error":{"code":"…","message":"…","detail":"…","hint":"…"}}` (§14.4).
- `doctor --json` shape is a stable struct, snapshot-tested:
  `{"ok":bool,"data":{"version","go","os","arch","schema_version","paths":{…},"checks":[{"name","status","detail","hint"}]}}`
  with `status ∈ pass|warn|fail|skip`.

### 9.3 Exit codes

| Code | Meaning | Source |
|---|---|---|
| 0 | success | — |
| 1 | generic/internal error, incl. `not_found`, `internal` | `CodeInternal`, `CodeNotFound` |
| 2 | usage (cobra parse error, unknown command) | flag/arg errors only |
| 3 | validation / config / conflict | `CodeValidation`, `CodeConfig`, `CodeConflict` |
| 4 | approval required (unused in Phase 0, defined) | — |
| 5 | external tool missing | `CodeToolMissing` (doctor only when a *required* tool is absent) |

Mapping lives in `iface/cli/exit.go` as a single `exitCode(err error) int`; nothing else calls
`os.Exit`. `main.go` is 40 lines and contains no logic.

### 9.4 Doctor checks (Phase 0)

| Check | Status when | Notes |
|---|---|---|
| `build` | always pass | version, commit, go, os/arch |
| `config` | fail if unreadable/invalid | reports project root and config sources |
| `database` | fail if open/migrate/integrity fails | `PRAGMA integrity_check` must return `ok` |
| `schema` | fail if version ≠ latest or DB newer | prints applied version |
| `pragmas` | warn if WAL off, foreign_keys off | should never warn; if it does, the DSN is wrong |
| `blobs` | pass; warn if orphans > 0 | count + bytes, no deletion (A15) |
| `tools` | warn if ffmpeg/ffprobe absent, pass if present | version and encoder list parsed when present (§14.5; A9) |
| `fonts` | pass | count of embedded font assets (0 until Phase 3; check says `skip`) |
| `index` | skip | reports configured `vector_backend` and `"not built until Phase 1"`; no matrix exists yet |
| `keys` | skip | provider keys arrive in Phase 2 |
| `disk` | warn below 1 GB free on the home volume | uses `syscall`-free `os.Statfs` equivalent per OS |

`OK = no check has status fail`. Warnings never change the exit code (A9).

---

## 10. Logging and observability

- `log/slog` only. Handler: text to stderr by default; JSON when `--json` or `NEWTON_LOG=json`.
- Level: `warn` default for CLI (keeps stderr readable), `info` with `--verbose`, `debug` with
  `--log-level=debug`; `NEWTON_LOG_LEVEL` between flags and default.
- Mandatory fields when known: `project_id`, `job_id`, `stage`, `ref_id` — carried in `context` and
  attached by a handler wrapper, not passed by hand at every call site.
- One record per command completion: `command`, `duration_ms`, `exit_code`, `error_code` (never the
  error message at `warn`+, to avoid leaking paths into agent transcripts).
- Redaction: `obs.AddSecret(string)` registers a value; the handler replaces any occurrence in
  message or attrs with `[redacted]`. Phase 0 registers nothing (no keys yet) but the handler and its
  test exist, because §13.2's "pattern-matching on `sk-` is not enough" is a design property that is
  cheap to establish now and expensive to retrofit.
- No OpenTelemetry, no metrics endpoint, no log files (§14.5).
- `obs` must not import `config` (it would create a cycle for `config`'s own logging); it takes a
  small `Options{Level, JSON}` struct instead.

---

## 11. Testing strategy

### 11.1 Layers

| Layer | Files | Asserts | Speed |
|---|---|---|---|
| Domain unit | `domain/*_test.go` | rate parsing/normalisation (`29.97` → `2997/100`), interval half-openness, adjacency, ID round-trip/rejection, theme validation, error `Is`/`CodeOf`, blob ref formatting | ms |
| Config | `config/*_test.go` | precedence matrix (defaults < user < project < env < flags), depth merge, unknown-key rejection, every validation rule, `--explain` provenance, `NEWTON_HOME` isolation, TOML type errors name file+key | ms |
| Store | `store/sqlite/*_test.go` | migrate empty→1, second run no-op, future version refused, pragmas actually set, project round-trip, unique-name conflict, FK enforcement, `WithTx` rollback on error and panic, nested tx reuses connection, **no self-deadlock** | ms–s |
| Blob | `store/blob/*_test.go` | dedupe returns same ref, tmp file never left behind, truncated file rejected on Open, GC keeps live/deletes dead and reports bytes, Windows rename path | ms |
| App | `app/*_test.go` | `InitProject` validation → typed error, doctor warns on missing ffmpeg but stays `ok`, doctor fails on corrupt DB, doctor on empty DB | ms–s |
| CLI | `iface/cli/cli_test.go` | command tree, JSON envelope shape, exit code per error class, `--quiet`, stdout/stderr separation, unknown command = 2 | ms |
| Architecture | `internal/arch_test.go` | import matrix from §2.2, `domain` stdlib-only, plus a **pure** `checkImports(edges)` unit test with synthetic violations | ms |
| Integration | `cmd/newton/main_test.go` (`-tags cli_e2e`) | built binary: `NEWTON_HOME=$(mktemp) init demo --fps 30` then `doctor --json` → exit 0, DB file exists, second `init demo` → exit 3 | s |

Store tests use `t.TempDir()`; no in-memory DSN, because `:memory:` hides WAL/pragma behaviour that is
half the point of these tests. Every test that touches the clock uses `fakes.FixedClock`, so
`created_at` is an exact assertion rather than a range.

### 11.2 What is deliberately not tested

Rendering, extraction, model output, performance. None exists yet. No golden frames, no benchmarks, no
fuzzing in Phase 0 — the fuzz targets worth having (rate parser, ID parser, config decoder) become
worth it once their inputs come from outside the process, i.e. Phase 1.

### 11.3 Commands

```bash
go vet ./...
go test ./...
CGO_ENABLED=0 go build ./...
CGO_ENABLED=0 go build -o bin/newton ./cmd/newton
go test -tags cli_e2e ./cmd/newton
```

CI matrix (§15.4): `windows/amd64`, `linux/amd64`, `darwin/arm64`; the four commands above on each,
plus one Linux-only `CGO_ENABLED=1 go test -race ./internal/store/... ./internal/app/...` (A18).

---

## 12. Implementation order

Each step ends with something runnable and a gate. No step depends on a later one.

| Step | Work | Depends on | Gate |
|---|---|---|---|
| **S0** | `go.mod` (4 deps), `cmd/newton/main.go` stub, `internal/doc.go`, `.gitignore` if a repo is added | — | `CGO_ENABLED=0 go build ./...` produces a binary that prints usage |
| **S1** | `domain`: ids, time, errors, blob ref, project/theme + tests | S0 | `go test ./internal/domain` green; `go vet` clean; no non-stdlib import in the package |
| **S2** | `ports`: clock, blob; `ports/fakes` | S1 | `go build ./internal/ports` |
| **S3** | `config`: struct, defaults, layer merge, env mapping, paths, validation + tests | S1 | precedence table test green; unknown-key test green |
| **S4** | `obs`: handler, fields, redaction + tests | S1 | redaction test green; JSON handler emits the documented field set |
| **S5** | `store/sqlite`: open/DSN, migrate, `0001_init.sql`, `WithTx`, project repo, diagnostics + tests | S1, S2 | migrate/rollback/deadlock/nesting tests green; `integrity_check` clean; `PRAGMA journal_mode` = `wal` |
| **S6** | `store/blob`: CAS, GC + tests | S1, S2 | dedupe/atomicity/truncation/GC tests green |
| **S7** | `app`: Deps/Service, InitProject, Doctor + tests | S3–S6 | app tests green; doctor on an empty DB returns `ok` with warnings only |
| **S8** | `iface/cli`: root, init, doctor, config, version, output, exit codes + tests; wire `main.go` | S7 | `newton init` + `doctor --json` end to end in a temp home; exit-code table test green |
| **S9** | `internal/arch_test.go`; CI workflow; final acceptance pass (§13) | S8 | matrix test fails when a forbidden import is added (verified by hand, then reverted), passes otherwise |

**Critical path:** S0 → S1 → S5 → S7 → S8. `config`, `obs` and `blob` (S3, S4, S6) can run in parallel
with S5 by a second pair of hands; alone, do them in order.

**Explicitly after Phase 0:** journal mode/WAL tuning beyond the DSN, blob GC CLI, `config set`,
`newton worker`, job table use, any `index/*` code.

---

## 13. Acceptance criteria

Phase 0 is done when all of the following are true and demonstrated in CI. AC1–AC3 are §17's exit
criterion verbatim; the rest make "skeleton and invariants" testable.

| # | Criterion | Verified by |
|---|---|---|
| AC1 | `go vet ./...` is clean on all three OSes | CI |
| AC2 | `go test ./...` passes on all three OSes, including the import-matrix test | CI |
| AC3 | `CGO_ENABLED=0 go build ./...` succeeds on linux/amd64, darwin/arm64, windows/amd64 | CI |
| AC4 | `newton doctor` reports *every* dependency (§17): build, config, database, schema, pragmas, blobs, tools, fonts, index, keys, disk — each with `pass/warn/fail/skip` | `doctor --json` snapshot test |
| AC5 | `newton doctor --offline --json` exits **0** on a machine with no FFmpeg, with `tools: warn` | integration test with `PATH` stripped |
| AC6 | `newton doctor` exits 1 on a corrupted DB and names the check | test with a truncated/replaced DB file |
| AC7 | `newton init demo --fps 30 --size 1920x1080` creates exactly one `project` row and prints `project demo created (prj_…)` | CLI test |
| AC8 | `newton init demo` twice exits **3** with `code=conflict` and a hint | CLI test |
| AC9 | `newton init` writes `.newton/config.toml` containing `[project] id`; `newton config path` / `show` resolve it without `--project` | CLI test |
| AC10 | `fps` accepts `30`, `30/1`, `30000/1001`, `29.97`; stores a reduced fraction; `29.97` is **not** `30/1` | domain test + DB read-back |
| AC11 | `newton config show` fails with exit 3 and one message per bad key, naming file and key | config test |
| AC12 | An unknown config key is rejected with exit 3 and the key path | config test |
| AC13 | Precedence is observable: the same key set in user, project, env and flag resolves to the flag, and `--explain` names the source | config test |
| AC14 | `NEWTON_HOME` fully isolates state; no test or command touches the real `~/.newton` | test with temp home + assertion on paths |
| AC15 | Opening a library applies `0001_init.sql` in one transaction; `schema_version` has exactly one row; re-running is a no-op | store test |
| AC16 | A database migrated by a *newer* binary is refused with exit 3 and a clear hint | store test |
| AC17 | `TestTxDoesNotSelfDeadlock` and `TestWithTxNestedReusesTx` pass; `WithTx` rolls back on error and on panic | store test |
| AC18 | Blob `Put` of the same bytes twice yields one file and one ref; `Open` of a truncated blob fails | store test |
| AC19 | `domain` imports stdlib only; `iface/cli` does not import `store/*`; an injected violation fails `arch_test` | arch test + manual negative check in S9 |
| AC20 | Exit codes 0/1/2/3/5 are reachable and tested; 4 is defined and documented as unused | exit-code table test |
| AC21 | No network access, no FFmpeg invocation, no LLM call anywhere in Phase 0 code | code review + `go list -deps` showing no `net/http` in `app`/`store` |
| AC22 | Dependencies are exactly the four named above (`go mod tidy` produces no extras) | `go.mod` review + `go mod graph` |

---

## 14. Phase 0 risks

| Risk | Mitigation |
|---|---|
| A2/A5/A14 guessed wrong → rework in S3/S5 | Resolve §2 before S3; they are the only blocking ambiguities |
| `modernc.org/sqlite` DSN pragma syntax drifts between versions | Pin v1.63.0 in `go.mod`; `sqlite_test.go` asserts the *effective* pragma values after open, not the DSN string |
| Windows rename semantics silently break dedupe | Explicit `cas_test.go` case; `Put` compares size on existing target |
| Deadlock rule is honoured in Phase 0 and forgotten in Phase 1 | `WithTx` is the only exported entry point, and the test is in the repo, not in a document |
| Doctor becomes a god-function that reimplements checks | Each check is a small function returning `app.Check`; `maintain.go` only assembles and sorts |
| Strict config + phased implementation blocks forward configs | A5: full struct now |
| `internal/arch_test.go` shells out to `go list` and is slow/flaky on Windows | Cache `go list` output per run with `sync.Once`; skip with a loud `t.Skip` when the `go` binary is unavailable (CI always has it) |
