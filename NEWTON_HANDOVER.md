# Newton — Handover Document

**Audience:** the engineer taking over this repository.
**Written:** 2026-12-04, at the end of the Phase 1 implementation session.
**Status in one line:** Phase 0 is complete, tested and green. Phase 1 (reference video ingestion and analysis) is **partially implemented**: the domain model, ports, media adapters, deterministic analysis, storage repositories, embedding and vector index, and the ASR client are written and build cleanly — but the **application orchestration (import/analyze pipeline), search use case, and CLI commands are not written**, so no `newton ref`/`newton search` command exists yet.

Read this whole document before touching code. It records not just what exists, but *why*, and which decisions are load-bearing.

---

## 1. What Newton is

Newton is a **local-first, agent-agnostic motion-design system**. Its differentiator is that it *learns from reference videos* instead of guessing: it ingests a reference clip, splits it into shots, and measures deterministic facts about each shot (motion, palette, framing, transitions, text, audio context). Those facts, plus an optional transcript, become a queryable library. Later phases turn retrieved references into original motion recipes, storyboards, and rendered video.

The product is one binary (`newton`) with three surfaces over the same core:

1. **CLI** — the canonical human/script surface.
2. **MCP** — the canonical machine/agent surface (Phase 5).
3. **TUI** — a terminal UI (Phase 5).

Key design stances (do not drift from these without a written decision):

- **SQLite is the system of record**; all indexes are derived and rebuildable.
- **Pure-Go SQLite** (`modernc.org/sqlite`), **no CGO anywhere**, including tests and CI.
- **FFmpeg/FFprobe are external optional tools**, invoked via argv lists (never a shell), with typed "tool missing" errors and install hints.
- **Deterministic processing is separate from LLM analysis.** Phase 1 uses *no LLM*. A transcript may come from a hosted ASR endpoint, but every scene-level fact (motion, framing, palette, transitions, text presence, loudness) is arithmetic in Go.
- **Never execute model-generated commands or code.** Nothing in this repo does, and nothing should.
- **Ports at every external boundary**; transports are thin; `app` orchestrates.
- **Soft delete is banned.** Deletes cascade explicitly; derived indexes are updated as part of the same operation.
- **No wall clock in domain logic.** Time comes from `ports.Clock`; media time is PTS-derived, never `frame / fps`.

Product phases (from `NEWTON_ARCHITECTURE.md` §17):

| Phase | Scope | State |
|---|---|---|
| 0 | Skeleton, config, SQLite store, blob CAS, doctor, import matrix | **Done, tested, pushed** |
| 1 | Reference ingestion: probe, proxy, shots, keyframes, motion, palette, ASR/transcript, scene analysis, vector index, search, CLI | **Partial — see §6** |
| 2 | LLM registry, providers, vision captions, embeddings, key management | Not started |
| 3 | Motion model, composition, canvas raster backend | Not started |
| 4 | Direction, storyboard, production pipeline | Not started |
| 5 | Evaluation, refinement, MCP, TUI | Not started |
| 6 | Hardening, library growth | Not started |

> The `NEWTON_PHASE_0_PLAN.md` references in code comments point at the Phase 0 plan document. There is **no** Phase 1 plan document; Phase 1 scope is defined by the task brief and `NEWTON_ARCHITECTURE.md` §7–§8.

---

## 2. Documents in the repo, in reading order

| File | What it is | Authority |
|---|---|---|
| `NEWTON_ARCHITECTURE.md` | The founding architecture (2243 lines): ADRs, module tree, schema, ports, ingestion stage graph, retrieval, phases | **Source of truth.** Contradicting it requires an explicit decision record |
| `NEWTON_PHASE_0_PLAN.md` | The executable Phase 0 plan (decisions A1–A22, acceptance criteria) | Historical for Phase 0; still explains many comments |
| `NEWTON_AZERU_AUDIT.md` | Audit of the predecessor project (Azeru) — every "do not repeat this" in the architecture traces here | Context |
| `NEWTON_ARCHITECTURE_REVIEW.md` | Review notes on the architecture | Context |
| `NEWTON_SPIKE_*.md` | Spike results: rendering backends, vector index measurements, decisions | Context, and the source of the measured numbers in ADR-003 |
| `NEWTON_HANDOVER.md` | This document | Current state |

---

## 3. Environment and how to build

- **OS:** Windows 11, but all commands in this doc use **Git Bash** (bash syntax). The repo is developed on Windows and CI runs Linux + macOS + Windows.
- **Go:** 1.27.x. `go.mod` module path is `newton`.
- **FFmpeg/FFprobe:** on the dev machine, FFmpeg **9.0.2** (Gyan full build) is on `PATH`. FFmpeg ≥ 6.0 is required for `scdet` + `-fps_mode`; ≥ 4.3 for `scdet`.
- **CGO:** always disabled for product builds: `CGO_ENABLED=0 go build ./...`.
- **Dependencies:** three direct modules only — `github.com/BurntSushi/toml`, `github.com/spf13/cobra`, `modernc.org/sqlite`. **Do not add a fourth without a concrete need**; the architecture explicitly rejects GORM, Chroma clients, and vector libraries.

Verification gate (run all four; this is what CI does):

```bash
gofmt -l internal cmd            # must print nothing
CGO_ENABLED=0 go build ./...
go vet ./...
go test -count=1 ./...
```

Notes and gotchas:

- **Long commands time out in the tool harness.** Run `go test ./... > /tmp/log 2>&1; echo "exit=$?" >> /tmp/log` in the background and poll the file. A cold build of `modernc.org/sqlite` takes ~1–2 minutes on this machine; warm builds are seconds.
- Test suite is slow (~60–90 s total): `store/sqlite` ~17 s (includes a deliberate 2 s deadlock test), `app` ~28 s, `internal` (import matrix) ~29 s because it runs `go list`.
- `spikes/` contains unformatted, unchecked-in-Git-ignored outputs and is **not** part of the module's quality gate. `gofmt -l internal cmd` is the correct format check.
- `.gitignore` excludes build outputs, `.freebuff/`, and `spikes/*/bin/`, `spikes/*/out/`. The 150 MB `spikes/vector/out/full/vectors.db` and the spike `.exe`s are intentionally not in Git (GitHub rejects >100 MB files).

---

## 4. Repository map (what each package owns)

```
cmd/newton/            main(): signal-aware context, os.Exit(cli.Execute(...)). No logic.
internal/domain/       Pure value types and invariants. STDLIB ONLY (enforced).
  ids.go               ProjectID, ReferenceID (prefix + canonical ULID, strict parsers)
  time.go              Millis, Frame, Rate (rational), TimeRange, FrameRange
  project.go           Project, Theme/tokens, statuses, validation
  reference.go         NEW in Phase 1: Reference, MediaInfo, Rights, Segment, Cut,
                       Keyframe, observation payloads (palette/motion/energy/cut/
                       composition/transcript/audio), SceneAnalysis, tags
  blob.go, errors.go   BlobRef; typed Error{Code,Message,Detail,Hint,cause} + sentinels
internal/ports/        Interfaces only (domain + stdlib). Consumer-shaped.
  blob.go              BlobStore (Put/Open/Path/GC)
  clock.go             Clock
  media.go             NEW: Prober, Transcriber, TranscribeOptions
  index.go             NEW: Embedder, EmbedderIdentity, VectorIndex, VectorItem/Query/Hit/Stats
  fakes/, porttest/    Fake blob store, shared port contract suite
internal/config/       Layered TOML+env+flag config with provenance (Sources/Explain),
                       strict unknown-key rejection, per-layer type checks, validation.
                       Phase 1 added the [asr] section (base_url, model, api_key_env,
                       language, timeout_ms) — all optional; disabled by default.
internal/obs/          slog setup (stderr), context fields, secret redaction.
internal/store/blob/   Content-addressed store: <root>/ab/cd/<sha256>, temp+fsync+rename,
                       dedupe, size validation, GC + Stats.
internal/store/sqlite/ The store. Read pool (NumCPU conns) + single writer, WAL,
                       busy_timeout=5000, foreign_keys=1, synchronous=NORMAL,
                       _txlock=immediate. WithTx is the only tx entry (reentrant
                       via context). Migrations embedded, forward-only, one tx per file.
  schema/0001_init.sql Full v1 base schema (all phases), plus project name unique index.
  schema/0002_reference_media.sql  NEW: reference.media_json + reference(project_id, created_at).
  project_repo.go      Projects CRUD (NOCASE name lookup, conflict mapping).
  reference_repo.go    NEW: references CRUD, GetBySHA (idempotency), UpdateMedia, status.
  segment_repo.go      NEW: ReplaceForReference (delete+insert in one tx), list/get/count.
  observation_repo.go  NEW: upsert on (segment,kind,extractor,version), list by segment/
                       reference.
  embedding_repo.go    NEW: float32-LE BLOBs, upsert/load/delete by identity, count.
  job_repo.go          NEW: ingest job (`ingest:<refID>`) + stage_run checkpoints with
                       typed artifact JSON (blobs + data + error).
  diagnostics.go       Doctor data: integrity, table counts, pragmas, LiveBlobRefs
                       (now includes artifacts recorded in stage_run).
internal/media/ffprobe/  NEW: typed MediaInfo from `ffprobe -print_format json`.
                         Prefers avg_frame_rate, marks VFR, rotation from DisplayMatrix
                         or legacy tag, start_time, audio stream, cover-art rejection.
internal/media/ffmpeg/   NEW: Runner (argv only, semaphore min(NumCPU,4), stderr tail),
                         Proxy (720p H.264 CFR, no audio), DetectCuts (scdet +
                         metadata=print file, PTS times), ExtractJPEG (accurate seek),
                         StreamGray (rawvideo pipe for motion), ExtractWAV (16 kHz mono),
                         Loudness (volumedetect).
internal/analysis/       NEW: deterministic pixel arithmetic.
                         motion.go      block-matching global motion, zoom/rot from
                                        half-plane divergence, energy, jitter, rules →
                                        static/pan/tilt/zoom/handheld/whip + confidence.
                         palette.go     OKLab k-means (deterministic quantile init),
                                        weights, luminance, accent, dark flag.
                         composition.go luma grid, subject centroid/area, symmetry,
                                        shot-size heuristic, text-overlay boxes.
                         scene.go       cut classification (cut vs dissolve), shots,
                                        motion slicing per shot, audio/transcript
                                        overlap, SceneAnalysis assembly + tags.
internal/embed/          NEW: Hash — deterministic feature-hashing text embedder
                         (words + trigrams, FNV-1a, 256 dims, L2-normalised,
                         identity newton-hash/1). Explicitly lexical, not semantic;
                         the upgrade path is Phase 2 hosted embedders.
internal/index/vec/      NEW: Exact — in-process cosine scan over `embedding` rows.
                         Ensure loads the matrix; Upsert writes rows then reloads;
                         Query honours IDs (nil = all, empty = none) + OwnerKind;
                         Stats reports resident bytes. vec0 backend not implemented.
internal/asr/openaicompat/ NEW: OpenAI-compatible /audio/transcriptions client
                         (multipart, verbose_json, segment times → ms, typed HTTP
                         error mapping, key never logged, context-cancellable).
internal/app/            Use cases. Phase 0: init, open/list projects, doctor.
                         Phase 1 orchestration NOT WRITTEN (see §6).
internal/iface/cli/      Cobra tree: version, init, doctor, config.
                         Phase 1 commands (ref add/list/show, search, analyze) NOT WRITTEN.
internal/arch_test.go    Import-matrix enforcement (new rows added for asr/embed/index;
                         index may read store; analysis may read media).
docs/wip/                Draft, non-compiling orchestration code kept for reference (§6.4).
.github/workflows/ci.yml 3-OS gofmt/vet/test/build + doctor smoke + Linux -race job.
```

---

## 5. Phase 0 in practice (patterns you must follow)

These are already-tested conventions. Reuse them rather than inventing new ones.

### 5.1 Layering
`domain` (stdlib only) ← `ports` ← adapters (`store`, `media`, `index`, `embed`, `asr`, `analysis`) ← `app` ← `iface` ← `cmd`. `internal/arch_test.go` parses `go list -deps` and fails `go test ./...` on a violation or an unclassified package. **Adding a package requires adding a row to the matrix.**

### 5.2 Errors
Every error crossing a surface is `*domain.Error` created with `domain.E(code, format, args...)`, optionally `.WithDetail(...)`, `.WithHint(...)`, `.WithCause(err)`. Codes: validation, capability, config, conflict, not_found, tool_missing, rate_limited, transient, canceled, internal. `errors.Is` compares by code. The CLI maps codes to exit codes: 0 ok, 1 error/not_found/canceled/transient, 2 usage, 3 validation/config/conflict, 5 tool_missing (4 reserved for approval gates). Untyped errors exit 2.

### 5.3 Store rules (do not violate)
- Open transactions **only** through `db.WithTx(ctx, func(ctx, *sql.Tx) error)`. It is reentrant: if `ctx` already carries a tx, the inner call reuses it. Repositories take an `execer` via `readExec`/`writeExec` and never touch `*sql.DB` inside a tx — this is what prevents the single-writer self-deadlock that `TestTxDoesNotSelfDeadlock` guards.
- **No external call (FFmpeg, HTTP, model) inside a transaction.** Hold the write lock for milliseconds, never for a network round trip.
- Row structs are separate from domain structs; mapping is explicit (`scanX`/`encodeX`). Domain carries no struct tags; JSON shapes live in the repo (e.g. `themeDoc`, `referenceMediaDoc`).
- SQLite errors are translated at the repo boundary (`isUniqueViolation` → `CodeConflict`); callers never see driver strings.
- CLI/database `NULL` handling stays in the store package (`nullString`, `nullInt64`, `stringPtr`, `int64Ptr`).

### 5.4 Blob store
Content-addressed by SHA-256; `Put` is idempotent and streams; `Open` validates size; `Path` exists because FFmpeg needs a path. **Liveness for GC is derived from the database**, never refcounted. In Phase 1 this was extended: `LiveBlobRefs` now merges `reference.sha256` with every blob recorded in `stage_run.artifact_json.blobs`. If you add a new artifact type, **record its blob in the stage artifact**, or GC will eventually delete it.

### 5.5 Config
Layers (lowest→highest): defaults → user file → project file → `NEWTON_*` env → `--project`. Unknown keys are rejected (`undecoded`), types are checked per layer with the file name, and every resolved leaf is tracked in `Sources` for `config show --explain`. Env mapping is by exact name derived from `fieldKinds` (`NEWTON_ASR_BASE_URL`). Adding a key = add the struct field, add it to `defaultLayer()`, add to `fieldKinds`, add the table to `tableNames` if new, and validate it.

### 5.6 CLI conventions
`Execute(ctx, args, stdout, stderr, BuildInfo) int` with a fresh `appCLI` per call. stdout is data (JSON envelope `{"ok":true,"data":{…}}` / `{"ok":false,"error":{…}}`), stderr is progress and logs. `--json` switches the envelope; `--quiet` suppresses human output but not JSON. Exit codes are mapped in `exit.go` only.

---

## 6. Phase 1: what is done, what is not

### 6.1 Done (code exists, builds, `go vet` clean)

| Area | Package | Notes |
|---|---|---|
| Domain model | `domain/reference.go`, `domain/ids.go` | `Reference`, `MediaInfo`, `Rights`, `Segment`, `Cut`, `Keyframe`, all observation payloads, `SceneAnalysis` + tags, `ReferenceID`/`SegmentID` derivation |
| Ports | `ports/media.go`, `ports/index.go` | `Prober`, `Transcriber`, `Embedder`, `VectorIndex` |
| Probing | `media/ffprobe` | FFprobe JSON → typed `MediaInfo`; VFR detection; rotation; audio; tool-missing error |
| Media ops | `media/ffmpeg` | proxy, `scdet` cuts with PTS times, JPEG keyframes, raw grey stream, WAV, loudness |
| Deterministic analysis | `analysis` | motion estimation + classification, OKLab palette, composition, text boxes, cut classification, shots, transcript slicing, scene assembly |
| Persistence | `store/sqlite/{reference,segment,observation,embedding,job}_repo.go`, schema 0002 | CRUD, idempotent segment replacement, observation upsert, float32 embedding BLOBs, stage checkpoints |
| Embedding | `embed` | deterministic hash embedder |
| Vector index | `index/vec` | exact cosine scan honouring id sets |
| ASR | `asr/openaicompat` | OpenAI-compatible transcription client |
| Config | `config` | optional `[asr]` section, validated |

Tests added this session: `internal/analysis/analysis_test.go` (motion pan/static/reject, palette, composition, text overlays, cut classification, shots, audio summary, scene assembly). Two existing tests were updated for intentional changes: config default-key count 10 → 15 (new `[asr]` leaves), and `schema_version` rows now equal the migration count (2) rather than 1.

### 6.2 NOT done — the actual remaining work

1. **`internal/app` orchestration** (the big one):
   - `ImportReference(ctx, ImportRequest)` — resolve project, stream file into blob store (hash), look up `(project, sha256)` for idempotency, create the reference row, run the pipeline, set `ready`/`degraded`/`failed`.
   - The pipeline itself: probe → proxy → shot detect → segments → keyframes (3/shot, JPEG 320w, blobs recorded) → motion (grey stream @ ~8 fps, 160×90) → palette/composition/text from the middle keyframe → audio loudness + WAV → optional speech → scene assembly + observations → embeddings + index upsert.
   - Stage checkpointing in `job`/`stage_run` with `ingest:<refID>` as the deterministic job id; `StageStatus` reporting; `--stage` repair path for `speech`/`index`.
   - `GetReference`, `ListReferences`, `DeleteReference` read models (scene decodes, transcript, stage statuses, keyframe list).
2. **`internal/app` search** — symbolic filters over `composition` observations (duration, motion, text, speech, dark palette) resolved to an id set, exact vector query with that id set, RRF fusion, citation assembly (`ref:<id>#<start>-<end>/<segment>`), ordered hits.
3. **`internal/iface/cli`** — `newton ref add <path> [--license --attribution --source --reanalyze --no-speech --level]`, `newton ref list`, `newton ref show <id>`, `newton ref rm <id>`, `newton analyze <ref> [--stage]`, `newton search "<q>" [--k --min-duration --max-duration --motion --dark --text --speech]`. JSON + human output, existing exit-code mapping.
4. **Tests for the new adapters** — only `analysis` has tests today. The highest-value missing ones:
   - `ffprobe.Parse` table tests (VFR, rotation, no video stream, N/A fields) — pure, no binary.
   - `ffmpeg.parseScdet`/`normalizeCuts` unit tests; one integration test guarded by `exec.LookPath` that generates a clip with `ffmpeg -f lavfi` and asserts ≥2 shots, non-empty proxy/JPEG/WAV, and PTS-ordered cuts.
   - `store/sqlite` repo round-trips: reference create/get-by-sha/conflict, segment replacement, observation upsert idempotence, embedding load/filter, stage checkpoint resume, `media_json` round-trip through migration 0002.
   - `embed` determinism/normalisation/similarity ordering.
   - `index/vec` with a real temp DB: Ensure/Upsert/Query/`IDs=nil` vs empty-`IDs`/OwnerKind filter/Delete/Stats.
   - `asr/openaicompat` with `httptest`: success mapping, 401→config, 429→rate_limited, 5xx→transient, missing base URL→config, cancellation.
5. **Doctor update** — `CheckIndex` still says "the vector index is built in Phase 1"; it should report the exact backend's row count/bytes and the embedder identity, and `checkTools` can now report the FFmpeg build string.
6. **Docs** — `README.md` (none exists) and CLI help text still describe Phase 0 ("Analysis and rendering arrive in later phases"). Update when the commands land.

### 6.3 What was deliberately *not* attempted
- No `vec0` adapter (config accepts it, `Exact` is the only implementation).
- No FTS5 `search_doc` table/index (Phase 1 brief required vector retrieval; FTS is architecture §8 but not required here).
- No job queue/worker/lease (`pipeline`, `jobs` packages): ingestion runs synchronously inside the command, which is acceptable for a CLI and defers durable jobs to Phase 5.
- No OCR (text stage detects presence/boxes only).
- No scene clustering (photon-hash), no beat detection, no motion-series persistence (per-shot aggregates only; the series stays in stage artifacts).
- No `--analysis-level deep` differentiation beyond structural (skip speech) vs standard.

### 6.4 The draft orchestration file
`docs/wip/phase1-app-reference-draft.go.txt` is a **non-compiling draft** of the import/analyze orchestration that was being written when the session ended. It has the intended shapes (`ImportRequest`, `ImportResult`, `StageStatus`, `ReferenceDetail`), the idempotency flow, stage-status mapping, and helper functions. It references types that do not exist yet (`AnalyzeOptions`, `StageKeyframes`, `analyzeReference`, a cached `s.index` field). **Treat it as a design sketch, not code to copy blindly.** Its doc comments are the clearest statement of the intended pipeline order.

---

## 7. Design decisions made in this session (and why)

1. **`media_json` in a migration rather than new columns.** Probe output that is never a predicate (rotation, start PTS, VFR flag, codecs, channels, bit rate) lives in one JSON column; duration/fps/dimensions stay as queryable columns. Adding a column per codec would grow the row without enabling a query. Migration `0002` also adds `reference(project_id, created_at)` for listing.
2. **Stage checkpoints use `job` + `stage_run` with a deterministic job id (`ingest:<refID>`).** The v1 schema has no "stage belongs to reference" link; reusing the deterministic job id gives resume and visibility without a schema deviation. `stage_run.artifact_json` is a typed `StageArtifact{blobs, data, error}`.
3. **Artifact blobs are recorded in stage artifacts so GC stays derived.** `LiveBlobRefs` merges source blobs with artifact blobs. If you add artifacts elsewhere, extend liveness or you will lose files.
4. **Observation upserts key on `(segment, kind, extractor, extractor_version)`.** Re-running analysis replaces its own rows; a new extractor version coexists with the old one instead of overwriting history.
5. **Segment IDs are derived** (`seg_` + first 12 bytes of `sha256(refID|kind|ordinal)`), so re-analysis produces the same ids and citations stay stable.
6. **Shot detection reads `lavfi.scd.time` from a metadata file, never `frame/fps`.** This is the VFR requirement: on a VFR source a frame index is not a timestamp. The metadata file is written in a temp working directory (`cmd.Dir`) so no Windows path is ever embedded in an FFmpeg filter string.
7. **Proxy is CFR by construction** with `-fps_mode cfr` (not deprecated `-vsync`) and no audio. Analysis timestamps are content-relative (start PTS normalised to 0); `MediaInfo.SeekTime` exists for seeking the original with its `start_time` offset.
8. **Motion estimation is block matching, not phase correlation/optical flow.** Architecture §7.3 suggests phase correlation; a small integer search over a 160×90 grey stream is simpler, dependency-free, deterministic, and fast enough. Thresholds are normalised to frame size. Zoom/rotation come from half-plane divergence. It is honest about being a heuristic (`confidence`, rules-first).
9. **Palette is OKLab k-means with quantile initialisation** — deterministic, no RNG, so golden tests are possible. No accent is invented for a chromatic-less frame.
10. **The Phase 1 embedder is a deterministic hash embedder, explicitly lexical.** The Phase 1 brief requires the `VectorIndex` port and exact scan, not a hosted embedding model. Its identity (`newton-hash/1`, 256 dims) is recorded per row, so Phase 2 hosted embeddings coexist rather than mix.
11. **`VectorQuery.IDs == nil` means all rows; empty non-nil means none.** The exact adapter never parses predicates. This is the port contract from architecture §6 and must not be "optimised" into a filter.
12. **ASR is optional and configuration-gated.** No `[asr] base_url` → stage `skipped`, reference stays `ready`; a configured endpoint that fails with auth → `CodeConfig`; 429/5xx → retryable codes. Ingestion must never fail because a transcript is unavailable.
13. **`-ss` after `-i` for keyframes** (accurate seek, slightly slower) because timestamps are the contract.
14. **`ports.Transcriber.Transcribe` takes an `io.Reader`**, not a path: the ASR adapter should not know the filesystem, and the caller (app) owns the WAV file/blob.

---

## 8. Where to start (suggested order)

1. `go test ./...` and confirm green; run `gofmt -l internal cmd`, `go vet ./...`, `CGO_ENABLED=0 go build ./...`.
2. Read `NEWTON_ARCHITECTURE.md` §7–§8, then `docs/wip/phase1-app-reference-draft.go.txt`, then this section.
3. Add the missing adapter tests listed in §6.2.4 **before** writing orchestration: they are cheap and they pin the behaviour the pipeline will rely on (especially `ffprobe.Parse`, `parseScdet`, repos, exact index).
4. Implement `app.ImportReference` + the pipeline (draft file), then `GetReference`/`List`, then `search`, then the CLI. Add `--no-speech` and `--reanalyze` from day one; idempotency and degradation are explicit requirements.
5. Finish with an end-to-end manual check against a real clip, e.g.:
   - `ffmpeg -f lavfi -i testsrc2=d=6:s=320x180:r=30 -pix_fmt yuv420p /tmp/clip.mp4`
   - `newton init demo && newton ref add /tmp/clip.mp4 --license own-work`
   - `newton ref list`, `newton ref show <id>`, `newton search "pan, under 2s" --dark`
   - re-run `ref add` on the same file → must be a no-op returning the existing reference.
6. Update doctor's index/tools checks and the CLI long help (they still describe Phase 0).

### Acceptance criteria for Phase 1 (from the brief + architecture §17)
- `newton ref add clip.mp4` produces shots with source timestamps and persisted observations.
- Missing FFmpeg/FFprobe produces a typed `tool_missing` error with exit 5, never a panic.
- Re-adding identical bytes is a no-op; re-analysis keeps the reference id and citations.
- VFR timestamps are PTS-derived (test with a `-fps_mode vfr` synthetic clip if possible).
- Scene analysis includes timing, composition, motion, transition, text and audio context in one versioned payload.
- Search returns hits with citations and honours filters before ranking.
- Exact vector backend is the configured default and is loaded from `embedding` only.
- `gofmt`, `go vet`, `go test ./...`, `CGO_ENABLED=0 go build ./...` all pass in CI on three OSes.

---

## 9. Known risks, debts and sharp edges

- **The Phase 1 adapters are untested except `analysis`.** Treat them as "compiles and is designed carefully", not "proven". The suite currently proves Phase 0 behaviour plus the deterministic analysis package.
- **Motion thresholds** (`staticEnergy`, `panShift`, `whipSpeed`, `handheldJitter`) are reasoned, not calibrated against a corpus. Expect to tune them with real references; the golden-retrieval idea in architecture §8.4 is the right harness.
- **`scdet` threshold** defaults to 12 (config `analysis.scdet_threshold`, documented useful range 8–14). Dissolve/whip classification is a heuristic over candidate grouping (≤250 ms) and score, not a luma/edge continuity check; architecture §7.2 describes the richer classifier as future work.
- **Loudness is per reference, not per shot** (`volumedetect` once). Per-shot energy would need one FFmpeg run per shot; the audio payload documents that speech is sliced per shot while loudness is global.
- **ASR response assumptions:** multipart field `file`, `response_format=verbose_json`, optional `timestamp_granularities[]`, `segments[].start/end` in seconds. Servers that only return `text` still work (segments empty), but then no per-shot speech slicing exists.
- **`exact.Ensure` reloads the whole matrix on every call**, and `vectorIndex()` was intended to be called once per command. Do not call it per hit. At 20k × 256 it is small; at 768 dims it is ~60 MB (architecture measured ~92 ms load).
- **Windows specifics:** `cmd.Dir` is used for the scdet metadata file; paths with spaces are fine because argv is a list. Tests use `t.TempDir()` and disable `NEWTON_*` env vars.
- **Schema 0002 is additive** (`ALTER TABLE ... ADD COLUMN`), which SQLite supports on existing databases; forward-only migrations remain mandatory.
- **No git tags / releases.** One branch: `main`.
- **The repo has no README.** `newton --help` is the current entry point.

---

## 10. Session log (what changed in this handover)

- Implemented Phase 1 adapters (domain/ports/media/analysis/store/embed/index/asr/config) as listed in §6.1.
- Attempted `app.ImportReference`; the draft is preserved in `docs/wip/` because it depends on orchestration that was not finished. It was moved out of the build so `main` stays green.
- Fixed intentional test breakage caused by the new `[asr]` config keys and the second migration.
- Verified: `gofmt -l internal cmd` clean, `CGO_ENABLED=0 go build ./...` ok, `go vet ./...` ok, `go test -count=1 ./...` ok (see the commit message for the exact run).
- Pushed to `https://github.com/Azeru548/newton-motion.git` on `main` (no upstream branch existed before this project's first push).

Everything not listed in §6.1 is still Phase 0 behaviour. Do not assume a command exists because the architecture describes it.
