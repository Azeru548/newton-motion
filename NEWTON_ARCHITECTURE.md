# NEWTON — Foundational Architecture

**Status:** Design document. Nothing implemented, nothing scaffolded, no dependencies installed.
**Revision 2 (2026-11-27):** ADR-003 replaced and eight sections amended from measured spike results.
See `NEWTON_SPIKE_RENDERING.md`, `NEWTON_SPIKE_VECTOR.md`, `NEWTON_SPIKE_DECISIONS.md` and
`NEWTON_ARCHITECTURE_REVIEW.md` for the evidence and the changelog.
**Supersedes:** the architecture sketch in `NEWTON_AZERU_AUDIT.md` §4 (that sketch is refined and
partly corrected here; where this document disagrees with the audit, this document wins and says why).
**Target:** Go 1.27, single binary, local-first, solo-maintainable.
**Verification note:** library facts below (MCP SDK version, `modernc.org/sqlite` and its `vec`
extension, `tdewolff/canvas`, FFmpeg filter availability) were checked against current sources and
against running spike code on 2026-11-27, not recalled. Anything I could not verify is marked
**[unverified]** and appears in §19. Performance figures marked *(measured)* come from the two spike
modules under `spikes/` on one Windows machine (4 logical cores); they are ratios, not promises.

---

## 0. How to read this

Newton is a **motion compiler**, not a chatbot with video plugins. That single sentence determines
most of what follows:

| Compiler concept | Newton equivalent |
|---|---|
| Grammar / type system | `domain` — typed recipes, storyboards, scene graphs, validated against the brief |
| Front end | Creative direction + storyboard generation (LLM-assisted, schema-constrained) |
| IR | `Storyboard` → `SceneGraph` (time-parameterised, human-approvable, diffable) |
| Back end | `FramePlan` display lists → raster → FFmpeg encode |
| Test suite | Structural + perceptual + semantic evaluation with a bounded refinement loop |
| Standard library | Recipe library + reference knowledge base |

The consequences are architectural, not rhetorical:

1. **LLMs never touch pixels, FFmpeg arguments, or free-form prose that is later parsed.** They emit
   typed IR that is validated before it can affect a render.
2. **The render path is deterministic and LLM-free**, so a render is reproducible from a manifest and
   an evaluation finding is actionable (it points at a parameter, not a vibe).
3. **Knowledge is structured first**, so retrieval is a filtered SQL query with an embedding as a
   tiebreaker — not "semantic search and hope".

This is the direct inverse of Azeru, whose entire pipeline was `handler → concrete clients → string
concatenation`. See the audit for why that shape must not be inherited.

---

## 1. Design drivers

### 1.1 Forces

| # | Force | Architectural consequence |
|---|---|---|
| F1 | Solo developer, long horizon | One binary, one database, no service mesh, no plugin ABI, boring dependencies |
| F2 | Reference-driven quality | Ingested references must become *retrievable, symbolic, reusable* artifacts, not captions |
| F3 | Weak/cheap LLMs must still produce good video | Deterministic scaffolding: typed outputs, validators, repair loops, recipe library, template fallbacks |
| F4 | Video is expensive to analyse and render | Content-addressed stage caching, proxy media, per-beat invalidation, resumability |
| F5 | "Iterative refinement" must be real | Render manifests + frame-level diffing + typed patches; never "ask the model to try again" |
| F6 | Agents are the primary user | Async job model, stable tool schemas, machine-readable output, approval as a first-class state |
| F7 | Provider landscape churns monthly | One narrow provider port; OpenAI-compatible adapter covers most of the market |
| F8 | Reproducibility is a product feature | Integer frames, pinned fonts, seeded RNG, recorded tool versions |
| F9 | Distribution matters | `CGO_ENABLED=0`, pure-Go SQLite with FTS5 and exact vector search in-process |
| F10 | The library is the moat | Recipes and reference analyses accumulate across projects → one shared database, not per-project files |

F7 and F9 are in tension with F4: the cheapest path to good video analysis is a hosted multimodal
model. Resolution: **analysis adapters are optional; the symbolic pipeline must work with local tools
alone**, and hosted models improve it rather than enable it.

### 1.2 Non-goals for v1

- Multi-user, collaborative, or hosted/SaaS operation.
- Real-time / interactive-timeline editing (the storyboard is declarative, edited as data).
- A general NLE. Newton produces launch videos; it is not Premiere.
- Arbitrary 3D, particle systems, or shader authoring. (Escalation path in §19-U9.)
- Live-streaming or audio-only podcast production.
- Fine-tuning models.

### 1.3 What "agent-agnostic" means concretely

Three mechanisms, in order of importance:

1. **MCP** (stdio + streamable HTTP) — the canonical machine interface. Official Go SDK v1.8.0, Tier 1,
   supports tools/resources/prompts, progress notifications, elicitation, pagination.
2. **CLI with `--json`** — every capability reachable as a shell command with stable exit codes and
   JSON output, because most coding agents have a shell before they have an MCP client.
3. **Exported tool schema** — `newton schema tools --json` emits JSON Schema for every capability, so
   an agent runtime without MCP can still be driven from a generated prompt.

The TUI is a *human* surface over the same application services, not a fourth protocol.

---

## 2. Architecture at a glance

### 2.1 Planes

```
┌──────────────────────────────────────────────────────────────────────────────────┐
│ SURFACES (thin, no business logic)                                               │
│   newton CLI          newton tui            newton mcp (stdio|http)              │
└──────────────────────────────────┬───────────────────────────────────────────────┘
                                   │  app.Service methods (ctx-first, typed errors)
┌──────────────────────────────────▼───────────────────────────────────────────────┐
│ APPLICATION CORE                                                                 │
│   app      brief · reference · analyze · search · recipe · direct · storyboard    │
│            · approve · compose · render · evaluate                               │
│   pipeline stage graph, checkpoints, fan-out/fan-in, artifact lineage             │
│   jobs     durable queue, leases, bounded workers, cancellation, progress         │
└───────┬──────────────────────┬──────────────────────┬────────────────────────────┘
        │                      │                      │
┌───────▼────────┐   ┌─────────▼─────────┐   ┌────────▼─────────┐
│ KNOWLEDGE      │   │ CREATIVE          │   │ PRODUCTION       │
│ query planning │   │ direction         │   │ compose (pure)   │
│ FTS+vec fusion │   │ storyboard        │   │ render (frames)  │
│ context assembly│  │ validators        │   │ encode + manifest│
└───────┬────────┘   └─────────┬─────────┘   └────────┬─────────┘
        │                      │                      │
┌───────▼──────────────────────▼──────────────────────▼────────────────────────────┐
│ ADAPTERS (all behind ports)                                                       │
│   llm (openai-compat · anthropic · google · local)   embed                            │
│   analysis (ffmpeg · ffprobe · whisper-http · ocr)   raster (canvas · chrome)         │
│   index (fts5 · exact vec · optional vec0)           blob (content-addressed FS)      │
└───────┬───────────────────────────────────────────────────────────────────────────┘
┌───────▼───────────────────────────────────────────────────────────────────────────┐
│ STORAGE                                                                           │
│   SQLite (system of record)  +  blob CAS  +  rebuildable FTS5 + vector matrix view  │
└───────────────────────────────────────────────────────────────────────────────────┘
```

Three planes, three cost profiles, three failure modes:

- **Knowledge plane** — CPU/GPU-bound, idempotent, no LLM required, runs for minutes.
- **Creative plane** — LLM-bound, interactive latency, produces typed artifacts for approval.
- **Production plane** — deterministic, seconds-to-minutes, no network.

Keeping them as *packages* (not services) preserves the failure isolation while keeping deployment to
one file. This is the central "no microservices" decision and it is revisited in ADR-001.

### 2.2 Layer rule

```
domain  ←  ports  ←  app  ←  iface
                ↑      ↑
            adapters  pipeline/jobs
```

Allowed imports, enforced in CI (§4.4):

| Package | May import |
|---|---|
| `internal/domain` | stdlib only |
| `internal/ports` | `domain` |
| `internal/store/*`, `internal/index/*`, `internal/llm/*`, `internal/embed`, `internal/media`, `internal/analysis`, `internal/raster` | `domain`, `ports` (+ their own internals) |
| `internal/knowledge`, `internal/compose`, `internal/eval` | `domain`, `ports` |
| `internal/app`, `internal/pipeline`, `internal/jobs` | `domain`, `ports`, `store`, `knowledge`, `compose`, `eval`, `llm`, `analysis`, `media`, `render` |
| `internal/iface/*` | `app`, `config` |
| `cmd/*` | everything above; wires only |

The audit's tree put `core/{reference,timeline,shot,motion,story,render,evaluation}` as six packages.
**Corrected:** one `domain` package. Those types reference each other in a chain (a `Storyboard` holds
`Beat`s that hold `MotionRecipe`s that hold `Primitive`s addressed on a `TimeRange`), so splitting them
produces either import cycles or a fake linear dependency graph that mirrors implementation order
rather than meaning. Split when a group exceeds ~1,000 LOC or needs independent versioning — which
`domain/motion` plausibly will.

### 2.3 Two clocks

The single most common source of "frame 1432 is wrong" bugs is mixing float seconds with frame
indices. Newton forbids it structurally:

- `domain.Millis` (int64) — source-media time, half-open intervals `[start,end)`.
- `domain.Frame` (int64) — output time, integer frame index.
- `domain.Rate{Num,Den}` — rational frame rate; conversion happens **only** in `compose`.

No `float64` seconds anywhere in domain, persistence, or render. Evaluation converts to seconds only
for display. (Azeru's analogue: page numbers computed then discarded; here the structural coordinate
is a type, not a convention.)

### 2.4 Runtime topology

One process, three entry points, **no daemon by default**:

```
newton <verb> …        # short-lived process; long work continues only if a job is queued
newton mcp             # long-lived stdio server (agent-spawned)
newton tui             # long-lived interactive process
newton worker --jobs   # optional: background drain of the queue
```

Coordination is via SQLite, not IPC: a job row is the shared state, progress is polled, cancellation is
a column plus a context. A second process attaching to the same project is therefore free
(`newton watch <job>` from another terminal just reads the DB). This avoids a socket, a port, a
lifecycle, and an auth problem — while keeping every heavy operation resumable.

One consequence of the RAM-resident vector index (ADR-003) meets this topology: a short-lived CLI
invocation pays the matrix load, while `mcp`/`tui`/`worker` amortise it over a session. At 20k rows that
is ~92 ms and irrelevant *(measured)*; at 500k it is ~1.5 GB and seconds, so the loader is lazy (only a
vector query triggers it) and `newton search` without a semantic component never pays it at all. If that
stops being true, the pressure is on U4, not on adding a daemon.

---

## 3. Decision records

Each decision states the reasoning and the alternatives that were rejected. Decisions marked
**provisional** are revisited in §19.

### ADR-001 — One binary, three surfaces, no long-running daemon (provisional)

**Decision.** Surfaces are `cmd/newton` (CLI + `tui` + `mcp` subcommand + hidden `worker`). No HTTP
server in v1 except MCP's optional streamable transport.

**Why.** Creative work is local and single-user. A daemon buys multi-client concurrency Newton does not
need, and costs process lifecycle management, port conflicts, stale-version skew between client and
server, and an entirely new security surface (a local HTTP port that runs FFmpeg on model-generated
input is a real risk). SQLite already gives durable, cross-process job state.

**Alternatives.** (a) Local HTTP/JSON API with a thin CLI — rejected: doubles the surface area, and the
MCP SDK's streamable transport already provides HTTP when a client insists. (b) gRPC — rejected:
codegen and schema churn for zero benefit in a single-process design. (c) In-process Go SDK plus a
separate CLI that shells into it — rejected: two code paths for the same capability.

**Consequences.** `newton render` may need a running `newton worker` for very long jobs, or it blocks
the terminal by default and prints progress (chosen). Adding a Studio web UI later requires an
`iface/httpapi` package — anticipated by the layout, not built now.

### ADR-002 — SQLite is the system of record; all indexes are derived and rebuildable

**Decision.** One database file per machine (the *library*), with `project_id` on project-scoped tables.
FTS5 tables are caches and the vector matrix is a rebuildable in-memory view: `newton index rebuild`
reconstructs both from `observation`, `segment` and `embedding` rows without network access.

**Why.** The recipe library and reference analyses compound across projects (F10); per-project files
would partition the asset that makes Newton good. A single DB also lets one query join a project's
storyboard against a cross-project recipe corpus.

**Alternatives.** (a) Per-project DB + a separate library DB — rejected for v1: cross-database joins
disappear, transactions cannot span both, and "which DB owns this row" becomes a permanent tax.
(b) Postgres — rejected: violates single-binary distribution and buys concurrency Newton does not
need. (c) Files on disk as the source of truth (a "project directory" format) — rejected: queryable
state is the point; export/import can be added later without changing the model.

**Consequences.** Project export is a feature (`newton export --project` → DB subset + referenced
blobs), not an incidental property. Concurrent use of the same DB by two processes is safe (WAL,
single writer, §14.2) but not concurrent *editing* of the same project; a project lease row prevents
it explicitly.

### ADR-003 — Pure-Go SQLite as the store; exact in-process vector search by default

*(Replaced in revision 2. The original decision kept `sqlite-vec` as the default retrieval path; the
spike measured it against the architecture's own gate and it failed by 2.4×. See
`NEWTON_SPIKE_VECTOR.md` and `NEWTON_SPIKE_DECISIONS.md` §3.)*

**Decision.** `modernc.org/sqlite` (v1.63.0) is the only database dependency, built with
`CGO_ENABLED=0`. FTS5 and JSON1 are used as shipped (no build tags). `embedding.vector` holds the
authoritative float32 vectors as BLOBs. `ports.VectorIndex` is implemented by an in-process exact
scanner that loads the matrix once at open (92 ms / 20k rows *(measured)*), applies SQL-derived id
masks for filters, and scans with `[k]` top-k selection. `modernc.org/sqlite/vec` is retained as an
**optional** adapter behind the same port, not as the default.

**Why.** Measured at the architecture's own gate (20k × 768, k=20, p95 ≤ 100 ms): `vec0` 241.9 ms,
exact 43.0 ms, exact + 4 workers 33.2 ms, hybrid FTS + exact 70.4 ms. `vec0` also costs 2.47 ms/row on
insert (69 % of total ingest), 27.3 s to rebuild, and ~61 MB of duplicate vector storage at this scale.
Exact search is simpler, has 100 % recall by definition, and has no extension surface.

**Alternatives rejected.**
- `vec0` via `modernc.org/sqlite/vec` as the default: correct and CGO-free, but the slowest component
  measured (241.9 ms p95, 5.6× the exact scan) and it duplicates the vector payload inside the same
  file. Kept as an optional adapter for machines that cannot hold the matrix resident.
- `mattn/go-sqlite3` + `sqlite-vec` C extension: fastest C path, but requires CGO, a toolchain on every
  dev machine, and `-tags sqlite_fts5` on every command; kills `go install …@latest` and static builds.
  This is what Azeru got wrong in the opposite direction (pure-Go driver, CGO Dockerfile).
- `asg017/sqlite-vec-go-bindings/ncruces` + `ncruces/go-sqlite3` (WASM): the commonly recommended
  CGO-free path, but the shipped binding pins an incompatible ncruces build and fails at runtime
  (multiple independent reports, 2026). Not viable; do not spend a week rediscovering this.
- External vector DB (Chroma/Qdrant/pgvector): a second runtime for data that fits in one file, plus
  transactional coupling loss. Available later behind the port, not as the default. Revisit only under
  the U4 trigger.

**Consequences.** The vector index is RAM-resident: ~61 MB per 20k × 768 embeddings, ~1.5 GB at 500k.
That is the new scaling trigger (§19-U4). Because vectors are already the authoritative BLOB, there is
no dual write: one copy in `embedding`, one derived view in memory, `Rebuild` = reload. The
`VectorIndex` port keeps `Filter` first-class, so the exact adapter receives an id set resolved by SQL
rather than re-implementing predicates (§6). `vec0`, if enabled, remains a *derived* table created by
its adapter on demand; the default schema does not contain one (§5.3).

**Revisit when** a real library exceeds the memory budget, or when `vec0`/an ANN demonstrably beats the
exact scan at that size — with a fresh benchmark, not an estimate.

### ADR-004 — Ports at every external boundary; transports are thin

**Decision.** Interfaces live in `internal/ports`, are defined by *the consumer* (application core),
not by the adapters, and are small. No adapter type name appears in `app`, `knowledge`, `compose`, or
`pipeline` signatures.

**Why.** Azeru's `Handler` (one struct holding config, DB, LLM, embedder, vector store, PDF service)
and its concrete constructors made every capability untestable without live services and turned the
transport into the orchestrator. The port boundary is also what makes "BYOK + multiple agents + local
models" a configuration problem instead of a rewrite.

**Alternatives.** (a) Concrete types + `nil` checks, as Azeru did — rejected: silent degradation was a
direct consequence. (b) A dependency-injection container — rejected: explicit wiring in `cmd/newton`
is ~200 lines and readable; reflection-based DI is a debugging tax. (c) Define interfaces in the
adapter package (`llm.Provider`) and import from `app` — rejected: that inverts the dependency and
lets adapter concerns leak upward.

**Consequences.** `app.Service` takes a `Deps` struct of ports; tests construct it with fakes. Each
port has at least one fake in `internal/<pkg>/fakes` used by higher-level tests, and contract tests
run the same suite against real adapters.

### ADR-005 — Symbolic-first knowledge representation; LLMs emit typed IR only

**Decision.** Every reference is decomposed into `Segment`s and typed `Observation`s (cut type, camera
motion, motion energy, palette, text overlay, beat, transcript, composition notes). Embeddings are a
secondary index over *text derived from those observations plus captions*. Recipes are extracted from
observations as parameterised data.

**Why.** Three reasons: (1) filters are exact, cheap and explainable, and Newton's queries are
filter-first ("shots 200–600 ms, scale-up, overshoot, dark palette"); (2) motion recipes can be
*derived* from numeric observations but cannot be reliably derived from a caption; (3) weak LLMs
(force F3) do far better choosing among structured candidates than generating prose that a later stage
must interpret.

**Alternatives.** (a) Pure embeddings over frames ("video RAG") — rejected: no temporal algebra, no
explainability, no path to recipes, and it makes the cheap-model story worse. (b) Human-authored
analysis — rejected: does not scale and is not the product. (c) Native video LLM as the primary
analyser — rejected as primary, retained as an *observation source* (§7.5): it is non-deterministic,
expensive, and its output is not queryable.

**Consequences.** Newton must invest in extractors (the expensive part), and observation schemas are a
public surface with the same compatibility discipline as the DB. This is the main engineering bet in
the system.

### ADR-006 — Deterministic compile and render; no wall clock, no global RNG, no system fonts

**Decision.** `compose` is a pure function `(SceneGraph, Frame, RenderEnv) → FramePlan`. Randomness
comes from a seeded `rand.Rand` derived from the manifest hash. Fonts are embedded and versioned.
Tool versions (FFmpeg build string, raster backend, model revisions) are recorded in the manifest.

**Why.** "Visual quality evaluation and iterative refinement" is meaningless if two renders of the same
storyboard differ; you cannot attribute a diff to a change. Reproducibility is also what makes
per-beat invalidation safe (re-render one beat, trust the rest).

**Alternatives.** (a) Accept nondeterminism, evaluate statistically — rejected: refinement loops
oscillate and regressions are invisible. (b) Record full frame hashes only — insufficient: you need to
know *which input* changed, hence per-input hashes and per-beat frame ranges.

**Consequences.** Some effects are harder (anything time-based, particle physics, blur with random
sampling). Allowed, but they must take their randomness from the injected source. GPU raster (if ever
added) must be proven bit-identical or excluded from the reproducibility guarantee.

**Evidence status (revision 2).** Both raster backends produced byte-identical frames across separate
processes on Windows *(measured)*: canvas hash `834f66b5…`, Chrome hash `eeb07ade…`. This is the first
hard evidence for the ADR, and it is narrower than the decision:

- The claim is **per platform**. Font rasterisation, Chrome compositing and SQLite WAL behaviour differ
  on macOS and Linux, so determinism is a CI test on every supported OS (§15.2), never an assumption.
- Chrome's determinism depends on a pinned binary, pinned launch flags, no font fallback and no
  `--enable-features` drift; those are recorded in the manifest (§11.3) like any other input.
- Canvas has no moving parts beyond the pinned module version and embedded fonts, which is one reason
  it stays the default backend (§19-U1).

### ADR-007 — Declarative, resumable stage pipelines

**Decision.** Every multi-step operation (ingest, analyse, produce) is a *pipeline definition*: an
ordered/DAG list of named stages, each with typed input/output artifact references, a cache key
(inputs + extractor version + params), and a checkpoint row. Re-running skips stages whose key is
unchanged.

**Why.** Azeru's `go func() { processPDF() }()` is the cautionary case: no queue, no retry, no
resume, documents stuck in `processing` after a restart, unbounded concurrency. Video analysis makes
those failure modes routine rather than exceptional (F4).

**Alternatives.** (a) Temporal/Cadence — rejected: a server for a local tool. (b) In-memory goroutine
graph — rejected: not resumable. (c) A Makefile-style external orchestrator — rejected: loses typed
handoffs and progress reporting, and makes the pipeline invisible to MCP clients.

**Consequences.** Stage boundaries must be chosen deliberately (§7.2); too fine means process overhead
and many tiny artifacts, too coarse means no cache reuse. Guideline: one stage = one external tool
invocation or one model call family.

### ADR-008 — FFmpeg is the media back end, never the composition engine

**Decision.** `internal/media/ffmpeg` is the only package that calls `os/exec` for media. Invocations
are argv slices (`exec.CommandContext`), never shell strings. Startup runs a capability probe (version,
encoders, filters, hardware accel) and records the build string. Composition happens in `compose`;
FFmpeg receives frames or does mechanical work (decode, transcode, mux, loudness).

**Why.** Filter graphs cannot express motion design with any maintainability, cannot be diffed, and
cannot be evaluated frame-by-frame mid-effect. But FFmpeg is unbeatable at codecs, containers, and
audio. The split is exactly "creative vs mechanical".

**Alternatives.** (a) `ffmpeg-go`-style DSL — rejected: it is string building with extra steps and
loses argv safety. (b) Bindings to libav* (CGO) — rejected under F9; revisit only if frame-accurate
decode performance becomes the bottleneck. (c) GStreamer — rejected: heavier, less predictable
offsets, worse docs for this use case.

**Consequences.** Newton owns frame scheduling, easing, text layout and compositing — more code than
"just use filter_complex", but that code is the product. FFmpeg minor-version differences are contained
by the capability probe and the recorded build string.

### ADR-009 — The recipe DSL is data (JSON), validated and versioned — not code

**Decision.** `MotionRecipe` is a JSON document (versioned schema) of parameterised steps over a small
primitive set, with slot declarations and semantic roles. It is compiled by `compose`, never executed
as Go/JS.

**Why.** Data can be validated before it is trusted (`jsonschema`), diffed, versioned, stored,
retrieved, ranked by usage, and generated by weak models with schema-constrained decoding. Code
(generated Go/JS) would be an arbitrary-code-execution surface, unreviewable in an approval step, and
impossible to retarget automatically.

**Alternatives.** (a) Generated Lottie JSON — attractive (existing ecosystem, players), but its
feature set is animation-specific and its authoring semantics (After Effects export) are not
parameterised for retargeting; evaluated as an *import/export* format later (§19-U9). (b) A JS
expression language — rejected: determinism, sandboxing, and reviewability. (c) Hard-coded Go
templates — rejected: not data, cannot be extracted from references, cannot be edited by an agent.

**Consequences.** The primitive set becomes a product surface: every new visual capability is a new
primitive or a new composition rule, and adding primitives invalidates recipe-version compatibility
policy (§9.5).

### ADR-010 — Capability-shaped LLM port, three adapters, BYOK with explicit resolution

**Decision.** One `ports.LLM` with `Complete(ctx, Request) (Response, error)`, optional `Streamer`, and a
`Capabilities` descriptor. Adapters: OpenAI-compatible (covers OpenAI, Groq, Together, OpenRouter,
DeepSeek, vLLM, llama.cpp, LM Studio, Ollama's OpenAI endpoint), Anthropic, Google. Keys resolve by a
documented precedence, live in the OS keyring when possible, and are redacted from all output.

**Why.** Azeru hardcoded one provider and built the client per request. The market has converged on
OpenAI-compatible JSON, so *one* adapter covers most providers — but Anthropic and Google have
materially different structured-output and vision semantics that a lowest-common-denominator adapter
would lose.

**Alternatives.** (a) Import provider SDKs (`openai-go`, `anthropic-sdk-go`, `ollama/ollama`) —
rejected for v1: dependency weight and version churn for four HTTP endpoints, as Azeru demonstrated by
pulling the whole Ollama module for two calls. (b) A universal abstraction that hides capability
differences — rejected: it produces silent quality loss when a model lacks structured output.
(c) Local-only (llama.cpp) — rejected: quality ceiling too low for direction.

**Consequences.** Capability negotiation is explicit; unsupported features fail loudly with a typed
error, never by silently degrading (the exact failure the audit found in the Chroma `nil`-as-disabled
pattern).

### ADR-011 — All heavy work is a durable job; agents never block on a tool call

**Decision.** Anything longer than ~2 seconds is enqueued (`job` row), returns a job ID, and is polled
or subscribed to. MCP tools return `{job_id, state}` immediately and emit progress notifications; CLI
prints progress and blocks unless `--async`.

**Why.** Coding agents time out on long tool calls (typically 30–120 s), and video analysis takes
minutes. A synchronous MCP tool that analyses a 3-minute clip is unusable regardless of how good the
pipeline is. Job state in SQLite also gives cancellation, resumption and multi-client observation for
free.

**Alternatives.** (a) Synchronous tools with streaming progress — rejected: still hits client timeouts
and cannot survive an agent restart. (b) A separate queue service — rejected under ADR-001.

**Consequences.** Every capability needs a state machine and a status tool; the CLI's happy path hides
it, but the API does not. Idempotency keys are mandatory so a retried tool call does not double-ingest.

### ADR-012 — MCP is the canonical machine contract; the CLI is the canonical human contract

**Decision.** The same `app` methods back both, but the *shapes* differ: MCP tools are coarse,
job-oriented and JSON-native; CLI commands are noun-verb, stream progress, and support `--json`.

**Why.** Azeru's only interface was HTTP endpoints whose bodies were GORM structs — an API shaped by
persistence. Newton's contract should be shaped by capability: `storyboard.patch` with a JSON Patch is
right for both, but `reference.add` is a path for the CLI and a resource URI for MCP.

**Alternatives.** (a) Auto-generate MCP tools from CLI flags — rejected: flags are not a schema and
produce unusable tool descriptions. (b) One universal RPC and three code generators — rejected as
premature.

**Consequences.** Tool schemas are versioned and snapshot-tested (§15.3); renaming a tool is a breaking
change for agents, so a deprecation window is required even pre-1.0.

---

## 4. Module and package boundaries

### 4.1 Tree

```
newton/
├── cmd/
│   └── newton/                 # single binary: root cmd, subcommands, wired Deps
├── internal/
│   ├── domain/                 # pure. no imports beyond stdlib
│   │   ├── ids.go              # typed IDs, ULID generation
│   │   ├── time.go             # Millis, Frame, Rate, TimeRange, FrameRange
│   │   ├── project.go          # Project, Theme, DesignTokens
│   │   ├── reference.go        # Reference, MediaInfo, Rights, Asset
│   │   ├── segment.go          # Segment tree, interval algebra
│   │   ├── observation.go      # Observation + typed payloads (discriminated union)
│   │   ├── motion.go           # Primitive, SceneGraph, Node, Property, Easing
│   │   ├── recipe.go           # MotionRecipe, Slot, Step, validation
│   │   ├── story.go            # Brief, Beat, Storyboard, Approval, Direction
│   │   ├── render.go           # RenderSpec, RenderManifest, FramePlan, DrawOp
│   │   └── evaluation.go       # Criterion, Score, Finding, Patch
│   ├── ports/                  # interfaces only. imports: domain + stdlib
│   │   ├── llm.go  embed.go  index.go  media.go  render.go  transcriber.go
│   │   ├── store.go  blob.go  clock.go  keyring.go  notifier.go
│   ├── app/                    # use cases. one file per capability
│   │   ├── service.go          # Deps struct, constructor, shared helpers
│   │   ├── brief.go  reference.go  analyze.go  search.go
│   │   ├── recipe.go  direct.go  storyboard.go  approve.go
│   │   ├── compose.go  render.go  evaluate.go  maintain.go
│   ├── pipeline/
│   │   ├── stage.go  graph.go  checkpoint.go  progress.go  registry.go
│   ├── jobs/
│   │   ├── queue.go  worker.go  lease.go  cancel.go
│   ├── store/
│   │   ├── sqlite/             # driver setup, PRAGMAs, migrations, tx helper
│   │   │   ├── migrator.go  schema_*.sql (embedded)  tx.go
│   │   │   ├── project_repo.go  reference_repo.go  segment_repo.go
│   │   │   ├── observation_repo.go  recipe_repo.go  story_repo.go
│   │   │   └── render_repo.go  job_repo.go  eval_repo.go  embedding_repo.go
│   │   └── blob/               # content-addressed FS store + refcount GC
│   ├── index/
│   │   ├── fts/                # FTS5 adapter (explicit writes, no triggers)
│   │   └── vec/                # exact in-process index (default); vec0 optional
│   ├── analysis/
│   │   ├── probe.go  shot.go  keyframe.go  motion.go  palette.go
│   │   ├── audio.go  speech.go  textoverlay.go  vision.go
│   │   └── pipeline.go         # declares the reference-analysis stage graph
│   ├── knowledge/
│   │   ├── query.go            # QuerySpec, planning, validation
│   │   ├── fusion.go           # RRF, dedupe, diversity
│   │   ├── assemble.go         # token budget, ordering, citations
│   │   └── rerank.go           # optional LLM rerank, budget-gated
│   ├── llm/
│   │   ├── registry.go         # role → provider/model resolution, budgets, retry
│   │   ├── schema.go           # structured-output request + validate + repair
│   │   ├── openaicompat/  anthropic/  google/
│   ├── embed/                  # text/image embedders, batching, cache, versioning
│   ├── media/
│   │   ├── ffmpeg/             # argv builders, progress parse, capability probe
│   │   ├── ffprobe/            # typed MediaInfo
│   │   ├── frames/             # frame extraction, naming, sprite sheets
│   │   └── audio/              # PCM decode, loudness, onsets
│   ├── compose/
│   │   ├── compile.go          # Storyboard → SceneGraph (pure)
│   │   ├── evaluate.go         # SceneGraph + Frame → FramePlan (pure)
│   │   ├── primitives.go       # primitive → DrawOp implementations
│   │   ├── text.go             # layout, wrapping, fitting, safe areas
│   │   ├── easing.go           # cubic-bezier, spring, steps
│   │   └── validate.go         # contrast, reading speed, overflow, overlap
│   ├── raster/                 # Renderer adapters: canvas (default), chrome (optional), png, raw
│   ├── render/
│   │   ├── plan.go  executor.go  encode.go  manifest.go  invalidate.go
│   ├── eval/
│   │   ├── structural.go  perceptual.go  semantic.go  loop.go  report.go
│   ├── config/                 # layered load, validate, secrets, redaction
│   ├── obs/                    # slog setup, IDs, redaction, timings
│   └── iface/
│       ├── cli/                # command tree, output formatting, exit codes
│       ├── tui/                # bubbletea models over app
│       └── mcp/                # tool/resource/prompt registration
├── docs/
│   ├── agents/AGENTS.md        # shipped agent contract (workflow rules)
│   ├── recipes.md              # primitive + slot reference for authors/models
│   └── architecture.md         # this document
├── assets/fonts/               # OFL fonts, embedded via go:embed, hashed
└── testdata/                   # generated fixtures (no binaries committed)
```

### 4.2 Where does X belong?

| Concern | Package | Rule of thumb |
|---|---|---|
| "Is this storyboard valid?" | `domain` + `compose.validate` | invariants that need no I/O |
| "Analyse this video" | `analysis` (stages) + `app.Analyze` (orchestration) | extractors know FFmpeg; app knows order |
| "Which shots match this query?" | `knowledge` | plans, fuses, assembles; never calls FFmpeg |
| "Draw this frame" | `compose` (decide) + `raster` (paint) | decide vs paint never mix |
| "Encode these frames" | `render` + `media/ffmpeg` | render schedules, media executes |
| "Was the render good?" | `eval` | reads artifacts + findings, may call LLM |
| "Remember this" | `store/sqlite` | no business logic in repositories |
| "Ask the model" | `app` via `ports.LLM` | only `llm` + `llm/schema` talk HTTP |
| "Show progress" | `pipeline` emits, `jobs` persists, `iface` renders | one event type, three consumers |

### 4.3 Deliberate omissions

- No `models` package. Domain types are not persistence rows; repos map explicitly (§5.2).
- No `utils`/`common`/`helpers`. If a helper has no home, it belongs to its consumer.
- No `services` package. It is the destination every unrelated thing drifts to; Azeru proves it.
- No `interfaces` package at root. Ports are `ports`; MCP is `iface/mcp`.

### 4.4 Enforcement

`go vet` plus a small import-graph test (`internal/arch_test.go`) that parses `go list -deps` and
asserts the matrix in §2.2. Cheaper than `depguard`, no extra tool, and it fails in `go test ./...`
which is already the CI gate. `domain` additionally asserts (via `go list -f '{{.Imports}}'`) that its
imports are stdlib-only, which is what keeps the core free of accidental coupling.

---

## 5. Domain model and persistence

### 5.1 Aggregates

```
Project ──┬── CreativeBrief
          ├── Theme (design tokens)          ── DesignTokens: palette, type scale, grid, motion defaults
          ├── Reference* ── Segment* (tree) ── Observation*
          │                    └── Embedding*
          ├── Storyboard* ── Beat* ── RecipeRef
          │        └── Approval
          ├── Recipe*  (may be project-scoped or library-global)
          ├── Render* ── RenderManifest ── Artifact*
          └── Evaluation* ── Finding* ── Patch*
```

`Reference` carries `Rights` (licence, attribution, source URL, terms note). A system whose entire
method is "learn from other people's videos" must track provenance as data, not as a README
paragraph — this is a compliance requirement, not a nicety.

### 5.2 Why domain ≠ rows

Azeru used GORM structs as both schema and HTTP DTO, which leaked `deleted_at`, blobs and internal
status strings to clients, and made `gorm.DeletedAt` silently corrupt the FTS index. Newton keeps
three separate representations: domain structs (invariants, no tags), row structs (columns), and API
DTOs (JSON, stable names). Mapping is explicit and boring, which is the point.

**Driver and query style.** `database/sql` with `modernc.org/sqlite`, hand-written SQL, typed repo
methods, `sql.Null*`/pointer scanning in one place per repo. No GORM: its implicit soft-delete and
callback behaviour caused two of the audit's bugs, and Newton's queries are filter-heavy
(`WHERE start_ms < ? AND end_ms > ?`), which is exactly where an ORM obscures the plan. If query count
explodes, `sqlc` can be added later without changing the package boundary.

**Soft delete is banned.** Deletion is explicit: rows are removed (or archived with a status), and the
derived indexes are updated in the same transaction. An index that can silently disagree with its
source is worse than no index.

### 5.3 Schema (v1, abridged to the load-bearing tables)

```sql
PRAGMA journal_mode = WAL;
PRAGMA synchronous  = NORMAL;
PRAGMA foreign_keys = ON;
PRAGMA busy_timeout = 5000;

CREATE TABLE schema_version (version INTEGER NOT NULL, applied_at INTEGER NOT NULL);

CREATE TABLE project (
  id          TEXT PRIMARY KEY,
  name        TEXT NOT NULL,
  fps_num     INTEGER NOT NULL,          -- usually 30/1 or 30000/1001
  fps_den     INTEGER NOT NULL,
  width       INTEGER NOT NULL,
  height      INTEGER NOT NULL,
  tokens_json TEXT NOT NULL,             -- Theme/design tokens
  brief_json  TEXT,                      -- CreativeBrief
  status      TEXT NOT NULL,             -- draft|directing|approved|producing|done|failed
  lease_owner TEXT, lease_until INTEGER,
  created_at  INTEGER NOT NULL,
  updated_at  INTEGER NOT NULL
);

CREATE TABLE reference (
  id          TEXT PRIMARY KEY,
  project_id  TEXT REFERENCES project(id) ON DELETE CASCADE,  -- NULL = library-global
  kind        TEXT NOT NULL,             -- video|image|audio|text|url
  source_uri  TEXT,
  sha256      TEXT NOT NULL,
  bytes       INTEGER NOT NULL,
  duration_ms INTEGER,                   -- NULL for stills
  fps_num     INTEGER, fps_den INTEGER,
  width       INTEGER, height INTEGER,
  status      TEXT NOT NULL,             -- registered|probing|analyzing|ready|failed|rejected
  rights_json TEXT NOT NULL,
  created_at  INTEGER NOT NULL,
  UNIQUE (project_id, sha256)
);

CREATE TABLE segment (
  id           TEXT PRIMARY KEY,
  reference_id TEXT NOT NULL REFERENCES reference(id) ON DELETE CASCADE,
  parent_id    TEXT REFERENCES segment(id) ON DELETE CASCADE,
  kind         TEXT NOT NULL,            -- root|scene|shot|subshot|speech|silence
  ordinal      INTEGER NOT NULL,         -- editorial order, independent of time
  start_ms     INTEGER NOT NULL,
  end_ms       INTEGER NOT NULL,
  CHECK (end_ms > start_ms)
);
CREATE INDEX segment_ref_time   ON segment(reference_id, start_ms, end_ms);
CREATE INDEX segment_parent_ord ON segment(parent_id, ordinal);

CREATE TABLE observation (
  id                INTEGER PRIMARY KEY,
  segment_id        TEXT NOT NULL REFERENCES segment(id) ON DELETE CASCADE,
  kind              TEXT NOT NULL,       -- cut|camera_motion|motion_energy|palette|
                                         -- text_overlay|beat|transcript|caption|composition
  schema_version    INTEGER NOT NULL,
  payload_json      TEXT NOT NULL,
  confidence        REAL NOT NULL,
  extractor         TEXT NOT NULL,       -- "shot", "palette", "vision.caption"
  extractor_version TEXT NOT NULL,
  created_at        INTEGER NOT NULL,
  UNIQUE (segment_id, kind, extractor, extractor_version)
);
CREATE INDEX observation_lookup ON observation(segment_id, kind);

CREATE TABLE embedding (
  id           INTEGER PRIMARY KEY,
  owner_kind   TEXT NOT NULL,            -- segment|recipe|beat|reference
  owner_id     TEXT NOT NULL,
  modality     TEXT NOT NULL,            -- text|image
  model        TEXT NOT NULL,
  revision     TEXT NOT NULL,
  dim          INTEGER NOT NULL,
  vector       BLOB NOT NULL,            -- float32 LE, authoritative
  created_at   INTEGER NOT NULL,
  UNIQUE (owner_kind, owner_id, modality, model, revision)
);

CREATE TABLE recipe (
  id            TEXT PRIMARY KEY,
  project_id    TEXT REFERENCES project(id) ON DELETE CASCADE,  -- NULL = shared library
  name          TEXT NOT NULL,
  intent_tags   TEXT NOT NULL,           -- JSON array: reveal|emphasis|transition|…
  schema_version INTEGER NOT NULL,
  document_json TEXT NOT NULL,          -- validated MotionRecipe
  duration_ms   INTEGER NOT NULL,        -- nominal, after slot resolution defaults
  provenance_json TEXT,                  -- reference/segment ids it was abstracted from
  usage_count   INTEGER NOT NULL DEFAULT 0,
  origin        TEXT NOT NULL,           -- extracted|authored|imported
  created_at    INTEGER NOT NULL
);

CREATE TABLE storyboard (
  id           TEXT PRIMARY KEY,
  project_id   TEXT NOT NULL REFERENCES project(id) ON DELETE CASCADE,
  revision     INTEGER NOT NULL,
  document_json TEXT NOT NULL,
  content_hash TEXT NOT NULL,            -- hash of document_json, binds approvals
  status       TEXT NOT NULL,            -- draft|approved|superseded
  created_at   INTEGER NOT NULL,
  UNIQUE (project_id, revision)
);

CREATE TABLE approval (
  id            INTEGER PRIMARY KEY,
  storyboard_id TEXT NOT NULL REFERENCES storyboard(id) ON DELETE CASCADE,
  content_hash  TEXT NOT NULL,
  actor         TEXT NOT NULL,           -- human:<id> | agent:<name>
  decision      TEXT NOT NULL,           -- approved|rejected
  notes         TEXT,
  created_at    INTEGER NOT NULL
);

CREATE TABLE render (
  id            TEXT PRIMARY KEY,
  project_id    TEXT NOT NULL REFERENCES project(id) ON DELETE CASCADE,
  storyboard_id TEXT NOT NULL REFERENCES storyboard(id),
  state         TEXT NOT NULL,
  manifest_json TEXT,                    -- written on success
  output_path   TEXT,
  created_at    INTEGER NOT NULL,
  finished_at   INTEGER
);

CREATE TABLE job (
  id            TEXT PRIMARY KEY,
  kind          TEXT NOT NULL,
  project_id    TEXT,
  payload_json  TEXT NOT NULL,
  idempotency_key TEXT UNIQUE,
  state         TEXT NOT NULL,           -- queued|running|succeeded|failed|canceled
  priority      INTEGER NOT NULL DEFAULT 0,
  attempts      INTEGER NOT NULL DEFAULT 0,
  lease_owner   TEXT, lease_until INTEGER,
  progress      REAL NOT NULL DEFAULT 0,
  message       TEXT,
  error_json    TEXT,
  created_at    INTEGER NOT NULL,
  updated_at    INTEGER NOT NULL
);
CREATE INDEX job_ready ON job(state, priority DESC, created_at);

CREATE TABLE stage_run (
  job_id       TEXT NOT NULL REFERENCES job(id) ON DELETE CASCADE,
  stage        TEXT NOT NULL,
  cache_key    TEXT NOT NULL,
  state        TEXT NOT NULL,
  artifact_json TEXT,                    -- typed outputs: paths, hashes, stats
  started_at   INTEGER, finished_at INTEGER,
  PRIMARY KEY (job_id, stage)
);
```

**Derived tables** (created by `index`, dropped and rebuilt freely):

```sql
-- FTS5: a plain (not external-content) table, written only by the index adapter.
-- Deliberate: no triggers. Azeru's external-content + trigger design went stale on
-- soft delete and on ignored DDL errors; explicit in-transaction writes cannot.
CREATE VIRTUAL TABLE search_doc USING fts5(
  body,
  owner_kind UNINDEXED,
  owner_id   UNINDEXED,
  tags       UNINDEXED,
  tokenize = 'unicode61 remove_diacritics 2'
);
-- rowid is assigned by index.search_id, which maps back to (owner_kind, owner_id).
```

The `search_id`/`owner` mapping lives in a small table so FTS `delete` by rowid is exact.

**There is no `vec0` table in the default schema.** Vector search reads `embedding.vector` directly:
the exact adapter loads the matrix once per process and filters by SQL-derived id masks (§6, §8.1).
A `vec_d{dim}` virtual table exists only when the optional `vec0` adapter is explicitly enabled
(`[index] vector_backend = "vec0"`); it is then created by that adapter — one table per (dimension,
metric), on demand — and dropped and rebuilt freely like any other derived structure. Keeping it out of
the base schema is deliberate: the default path must not pay 2.47 ms/row of insert tax *(measured)* or
~61 MB of duplicated vectors for an index the exact scan beats.

### 5.4 Artifact storage

SQLite holds metadata and vectors, never media. Artifacts live in a content-addressed store:

```
~/.newton/
├── newton.db
├── config.toml
├── blobs/ab/cd/abcdef…        # sha256-sharded; immutable, refcounted
├── models/                    # optional local model weights (whisper, embedders)
└── cache/
<project out>/                 # default: ./out/<project>/
├── render-<id>.mp4
├── manifest.json
└── frames/ (only with --keep-frames)
```

Rationale: dedupes identical references and re-renders, makes GC a refcount sweep, keeps the DB small
enough for `VACUUM` and backup to stay fast, and avoids the Azeru pattern of keeping media bytes in rows
that are also scanned.

The one deliberate exception is `embedding.vector`: it is the system of record for vectors, not a cache,
so it stays in the row as a `float32` BLOB. It is decoded once, at index open, and every query after
that is an in-memory scan — the table is never read per query. Cost of that load is ~92 ms per 20k rows
at 768 dims *(measured)*, paid once per process; the resident matrix is ~61 MB at the same size (§19-U4).

### 5.5 Versioning and migration policy

- Migrations are embedded SQL files, applied in order in a transaction, recorded in `schema_version`.
  Forward-only; a downgrade is a restore from backup, documented as such.
- Observation `payload_json` and recipe `document_json` carry `schema_version`. Decoders are registered
  per version; old versions are read through an upgrade function, never silently reinterpreted.
- `newton doctor` reports schema version, orphaned blobs, stale derived indexes, and index/source
  divergence counts.

---

## 6. Ports

Interfaces are consumer-shaped and small. Full signatures below are the contract; comments state what
an adapter must guarantee.

```go
// ---------- LLM ----------
type LLM interface {
    Capabilities() LLMCaps
    Complete(ctx context.Context, req CompletionRequest) (CompletionResponse, error)
}

type LLMCaps struct {
    StructuredOutput bool   // native JSON-schema constrained decoding
    ToolCalling      bool
    Vision           bool
    VideoInput       bool
    MaxContextTokens int
    MaxImages        int
}

type CompletionRequest struct {
    Model       string          // resolved by llm.Registry, not by callers
    System      string
    Messages    []Message
    Tools       []ToolSpec
    Schema      *JSONSchema     // non-nil ⇒ structured output required
    Temperature float64
    MaxTokens   int
    Seed        *int64
    Stop        []string
    // Budget is enforced by the registry, not the adapter.
}

type CompletionResponse struct {
    Text      string
    ToolCalls []ToolCall
    Usage     Usage            // prompt/completion/cached tokens, cost estimate
    Model     string           // echoed, recorded in artifacts
    StopReason string
}

// ---------- Embeddings ----------
type Embedder interface {
    Identity() EmbedderIdentity            // model, revision, dim, modality, normalisation
    Embed(ctx context.Context, batch [][]Content) ([][]float32, error)
}
// Adapter contract: batch up to N, retry with backoff, never reorder, return len(batch)
// vectors or an error; cache by content hash; callers assume normalised output.

// ---------- Indexes (derived, rebuildable) ----------
type SearchIndex interface {
    Upsert(ctx context.Context, docs []Doc) error
    Delete(ctx context.Context, ids []IndexID) error
    Search(ctx context.Context, q TextQuery) ([]Hit, error)
    Rebuild(ctx context.Context, src DocSource) (Stats, error)
}

type VectorIndex interface {
    Ensure(ctx context.Context, identity EmbedderIdentity) error
    Upsert(ctx context.Context, items []VectorItem) error
    Delete(ctx context.Context, ids []IndexID) error
    Query(ctx context.Context, q VectorQuery) ([]Hit, error)   // q.Filter is part of the contract
    Rebuild(ctx context.Context, src VectorSource) (Stats, error)
    Stats(ctx context.Context) (IndexStats, error)
}
```
`VectorQuery.Filter` is deliberate: Azeru's hand-rolled Chroma client could not express `where`
filters, which made Newton's filter-first retrieval impossible through it. Filters are part of the
port, and adapters must report when they post-filter instead of pre-filtering (`Hit.Filtered`).

**Adapter contract (revision 2).** The default adapter is `index/vec.Exact`, an in-process scanner over
the authoritative BLOBs. What it must guarantee:

- **`Query` receives a pre-resolved id set, not a predicate.** `knowledge` turns `VectorQuery.Filter`
  into SQL over `segment`/`observation` and passes the resulting ids via `VectorQuery.IDs`. The exact
  adapter never parses filters and never touches the ORM-shaped `Filters` struct, which is what keeps
  one filter implementation (SQL, explainable) instead of one per backend. `IDs == nil` means "all
  rows for this embedder identity"; an empty-but-non-nil set means "nothing", not "everything".
  The port therefore carries both fields: `Filter` is the declarative predicate (a `vec0` adapter may
  push `kind`/`model` partition keys down), `IDs` is the resolved set (the exact adapter's only input).
  An adapter that cannot honour `IDs` exactly must fail with `ErrNotSupported` rather than quietly
  widening the candidate set.
- **`Rebuild` reads `embedding` only** — same table, same rows, no network — and is therefore safe to
  run at any time; it is what `newton index rebuild` calls. In the exact adapter a rebuild is a matrix
  reload, not a table rewrite.
- **The matrix is loaded at `Ensure`/open time**, so the first query has no cold-start penalty beyond
  the ~92 ms / 20k-row load *(measured)*. Loading is keyed by `EmbedderIdentity`; rows written by a
  different model or dimension are excluded rather than silently compared.
- **`Stats` reports resident bytes** (matrix + id map), row count, dimension and backend name, so
  `newton doctor` can show the real memory cost and `Upsert`/`Delete` can keep the map consistent.
- **`Upsert`/`Delete` update the in-memory view and the `embedding` row in one transaction** — the BLOB
  is authoritative and the view is derived, so a crash between them costs a reload, never correctness.
- **`vec0` is the alternative adapter**, same port, same pre-resolved-id contract; it reports
  `post-filtered` when its partition keys cannot express the id set. Selecting it is a config value
  (`[index] vector_backend`), not a code path in `knowledge`.

```go
// ---------- Media ----------
type Prober interface {
    Probe(ctx context.Context, path string) (domain.MediaInfo, error)
}

type FrameSource interface {                        // deterministic frame extraction
    Extract(ctx context.Context, src MediaRef, frames []domain.Frame, opt FrameOpts) ([]Frame, error)
}

type Encoder interface {                            // frames → container
    Encode(ctx context.Context, spec EncodeSpec, frames FrameReader, out string) error
    Mux(ctx context.Context, spec MuxSpec) error
    Probe(ctx context.Context) (Capabilities, error) // codecs, filters, hwaccel, build string
}

type Transcriber interface {
    Transcribe(ctx context.Context, audio MediaRef, opt TranscribeOpts) (Transcript, error)
}

// ---------- Rendering ----------
type Renderer interface {
    Name() string
    Render(ctx context.Context, plan domain.FramePlan) (image.Image, error)  // pure, deterministic
}

// ---------- Storage ----------
type BlobStore interface {
    Put(ctx context.Context, r io.Reader) (BlobRef, error)   // returns sha256 + size
    Open(ctx context.Context, ref BlobRef) (io.ReadCloser, error)
    Path(ref BlobRef) string
    GC(ctx context.Context, live func(BlobRef) bool) (freed int64, err error)
}

// ---------- Ambient ----------
type Clock interface{ Now() time.Time }
type Keyring interface {
    Get(service, account string) (string, error)
    Set(service, account, secret string) error
    Delete(service, account string) error
}
type Notifier interface { Emit(ctx context.Context, ev Event) }   // progress, log, artifact
```

Two rules that matter more than the signatures:

1. **No port returns a concrete adapter type, and no port exposes a library type.** If `ports` imports
   `image`, that is fine (stdlib); if it imported `canvas`, the boundary would be gone.
2. **Errors crossing a port are typed** (`domain.ErrCapability`, `ErrRateLimited`, `ErrNotSupported`,
   wrapping the cause) so the application can decide, instead of string-matching.

---

## 7. Reference ingestion and analysis

This is Newton's most expensive subsystem and the source of its differentiator. It is designed so that
**useful output appears after the cheap stages**, and expensive stages are additive.

### 7.1 Lifecycle

```
add ──► hash ──► probe ──► proxy ──► structure ──► signal ──► semantics ──► index
      (blob)   (ffprobe) (720p)   (shots/scenes) (motion/palette/audio) (caption/vision)
```

`reference.status` is a real state machine, not a string convention:

```
registered → hashed → probed → structured → enriched → ready
                 └────────────┴──────────────┴───────► degraded (optional stage failed, reason recorded)
                 └────────────────────────────────────► failed   (required stage failed, retryable)
```

The audit found Azeru documenting `processing|completed|failed` while writing
`processing|failed|indexed`, with no transition timestamps and no resume. Newton stores
`stage_run.state` per reference stage, so "degraded, ASR unavailable" is visible and repairable
(`newton analyze --stage speech <ref>`) instead of being an invisible quality loss.

### 7.2 Stage graph

| # | Stage | Input | Output (artifact + rows) | Cache key | Required |
|---|---|---|---|---|---|
| 1 | `hash` | file bytes | blob, `reference.sha256` | content | yes |
| 2 | `probe` | blob | `MediaInfo` (duration, rational fps, rotation, HDR, channels, start_time) | hash + ffprobe build | yes |
| 3 | `proxy` | blob | 720p H.264, CFR, no audio | hash + proxy profile | video only |
| 4 | `shot_detect` | proxy | `segment(kind=shot)` + cut observations | hash + scdet params + version | yes |
| 5 | `scene_cluster` | shots + phash | `segment(kind=scene)` parents | hash + cluster params | no |
| 6 | `keyframes` | proxy + shots | JPEGs (3 per shot) + selected index | hash + selection version | yes |
| 7 | `motion` | proxy + shots | global motion vector series, energy, category | hash + estimator version | yes |
| 8 | `palette` | keyframes | OKLab clusters, weights, accent | hash + k | yes |
| 9 | `audio_events` | audio stream | beats, onsets, loudness, silence | hash + detector version | if audio |
| 10 | `speech` | 16 kHz mono WAV | transcript with word timings | hash + ASR model rev | no |
| 11 | `text_overlay` | keyframes | boxes + strings (OCR) | hash + OCR build | no |
| 12 | `vision_caption` | keyframes + shot metrics | structured caption (composition, subject, style, product visibility) | hash + model + prompt hash | no |
| 13 | `embed` | derived text + keyframes | `embedding` rows (in-memory vector view updated) | content hash + model rev | yes |
| 14 | `index` | text + tags | `search_doc` rows | content hash | yes |

Notes that encode real failure modes:

- **Stage 4 must not be the only cut detector.** `scdet` (available since FFmpeg 4.3; `t=8..14` is the
  documented useful range) catches hard cuts; it misses dissolves and whip-pans. Newton runs `scdet`
  for candidate cuts, then classifies each candidate by luma/edge continuity: a gradual 2–8 frame
  ramp is a dissolve/fade, a single-frame jump with high motion residual is a cut, and a sustained
  high-residual window is a whip/transition. This classification is what makes `transition` recipes
  possible at all.
- **`-fps_mode vfr` not `-vsync vfr`** (the latter is deprecated since FFmpeg 5); frames are selected
  with `select='gt(scene,0.3)'` + `showinfo`, and the *parseable* path uses
  `scdet=…,metadata=print:file=` so scores are read from a file, not scraped from a human-oriented log.
- **Analysis runs on the proxy**, never the source. A 4K source is 8–20× the decode cost for zero
  analytical benefit. Frame coordinates are always expressed in source time; the proxy is CFR so a
  frame index maps linearly.
- **`start_time` is subtracted.** Containers with non-zero start PTS (common in broadcast MP4s) silently
  shift every timestamp by an offset if ignored.

### 7.3 Motion estimation (no CGO, no Python)

Three signals, all cheap enough to run in Go at proxy resolution:

1. **Global camera motion.** Downscale to 160×90 grayscale, phase-correlate consecutive frames for
   translation (FFT via a small in-tree implementation or `gonum/fourier`), and fit a 4-parameter
   similarity transform (dx, dy, scale, rotation) by brute-force refinement over a small search window.
   Output: per-frame `(dx, dy, zoom, rot)` plus residual magnitude.
2. **Motion energy.** Mean absolute luma difference after global-motion compensation, normalised by
   frame area — this separates "camera moves over a static subject" from "subject moves".
3. **Classification.** Rules over the smoothed series: `static` (residual < ε), `pan_l/r`,
   `tilt_u/d`, `zoom_in/out`, `handheld` (high-frequency jitter), `whip` (peak velocity > threshold),
   with confidence from fit residual. Rules first, model never — this is exactly the kind of judgement
   a weak LLM gets wrong and arithmetic gets right.

This is deliberately not full optical flow or SLAM. Dense flow (Farnebäck) is a possible upgrade and
lives behind the same `analysis/motion` interface; it costs ~10–40× more CPU, so it is opt-in per
reference (`--analysis-level deep`).

### 7.4 Palette and typography signals

- Palette: k-means (k=6) in **OKLab**, not RGB — clustering in sRGB produces the "muddy midtone"
  problem and makes accent detection unreliable. Output includes relative luminance so contrast checks
  in `compose` can run without re-analysis.
- Text overlays: box detection from high-contrast edge density, OCR optional (Tesseract CLI, Apache-2.0).
  When OCR is unavailable, the stage reports `unsupported` rather than pretending there is no text.
- Typography inference: cap-height ratio and stroke contrast from the text box, mapped to a coarse
  class (`geometric_sans`, `grotesk`, `serif_display`, `mono`). This is enough to steer token selection
  without pretending to identify a font.

### 7.5 Where the multimodal model fits

The vision stage is a **structured observation source**, not an analyser of record. It receives 1–3
keyframes plus deterministic metrics (duration, motion class, palette, shot size estimate) and returns:

```json
{
  "composition": "centered_product_hero",
  "shot_size": "close",
  "subject": "matte black headphones on concrete",
  "background": "seamless_dark",
  "lighting": "hard_side_key",
  "style_tags": ["editorial", "high_contrast", "minimal"],
  "product_visible": true,
  "text_present": false,
  "confidence": 0.72
}
```

Rules: (a) it may not contradict a deterministic observation — conflicts are recorded as
`observation(kind=caption, confidence<1)` and the deterministic value wins in retrieval; (b) the prompt
hash and model revision are stored, so a caption can be invalidated by a model upgrade; (c) it runs
once per shot, batched where the provider supports it, and is the first stage dropped when a budget cap
is hit.

### 7.6 Concurrency and cost

- Fan-out across references, serial within a reference's dependent stages; a semaphore bounds concurrent
  FFmpeg processes to `min(NumCPU, 4)` (FFmpeg already threads internally — oversubscribing is the most
  common self-inflicted slowdown).
- Per-stage wall-clock and (for hosted models) token cost are recorded in `stage_run.artifact_json`, so
  `newton stats` can answer "what does a 3-minute reference cost?" with data instead of a guess.
- `--analysis-level structural|standard|deep` maps to stage subsets; `structural` needs no network and
  no model, and is the default for bulk reference collection.

---

## 8. Retrieval

### 8.1 The query is structured before it is embedded

```go
type QuerySpec struct {
    Text      string         // free text, may be empty for pure symbolic queries
    Filters   Filters
    K         int
    Expand    int            // neighbours on each side, default 1
    Diversity int            // max hits per reference, default 2
    Budget    TokenBudget
}

type Filters struct {
    ProjectIDs  []string
    ReferenceIDs []string
    Modalities  []Modality          // text|image|audio
    Kinds       []ObservationKind
    MotionTags  []string            // pan_l, zoom_in, whip, static…
    Duration    *Range[Millis]      // shot length
    PaletteHue  *Range[float64]     // OKLCH hue window
    MinConfidence float64
    ExtractorVersion string
    TimeRange   *domain.TimeRange   // restrict to a span of a reference
}
```

Two retrieval modes over the same corpus:

1. **Symbolic** (primary). `Filters` + tag matching is plain SQL over `segment`/`observation`, using
   `json_each` on payload arrays for tags. "Find 300–600 ms shots with a zoom-in and an overshoot,
   dark palette" is a SQL query that returns exactly the right rows, explainably, in milliseconds.
2. **Semantic** (secondary). FTS5 `bm25` over `search_doc`, and an exact cosine scan of the resident
   `embedding` matrix, both constrained by the same filters. "Constrained" is literal: the filter is
   resolved to an id set by SQL first, and the vector scan only ever ranks that subset. The scan is
   ~43 ms p95 at 20k × 768 and exact by construction — no recall tuning, no index staleness *(measured;
   see ADR-003)*.

The important structural property: **filters are applied before ranking**, not after. This keeps vector
recall meaningful (the candidate set is already the right population) and makes every result
explainable — each hit carries the predicate that admitted it.

### 8.2 Fusion

Reciprocal Rank Fusion over the two lexical/vector lists:

```
score(d) = Σ_r  w_r / (k + rank_r(d)),   k = 60,  w_fts = 1.0, w_vec = 1.0
```

RRF, not score normalisation: BM25 and cosine are not comparable, and normalising them per query
produces unstable rankings when one list is short. Ties break on (symbolic match count, shorter
duration, earlier ordinal) so results are deterministic.

Optional rerank: top-30 → one LLM call scoring 0–3 per candidate against the intent, used only when the
caller supplies a rerank budget. Skipped by default; recorded in the result as `reranked: true|false`.

### 8.3 Neighbourhood expansion and assembly

Retrieval returns a **segment plus context**, not an isolated row:

```
match(shot) ──► parent(scene) ──► ±Expand shots (temporal neighbours, by ordinal)
             └─► all observations of those segments (deduped by kind)
```

Then assembly, in this order: dedupe by (reference, overlapping interval) → enforce per-reference
diversity cap → order by requested mode (`relevance` for prompting, `chronological` for narrative
analysis, `beat` for music-driven selection) → fit a token budget with per-item truncation (observations
are dropped before transcript, transcript before caption, caption before palette/motion numbers).

Every assembled item carries a resolvable citation `ref:<reference_id>#<start_ms>-<end_ms>/<segment_id>`.
This is the direct fix for Azeru's unresolvable "cite source number" prompt: citations are IDs returned
by the tool, not a number the model must invent.

### 8.4 Retrieval quality is tested, not assumed

`testdata/retrieval/*.yaml` holds golden queries with expected segment IDs on a tiny synthetic corpus
(generated by `ffmpeg -f lavfi`, §15.1). A change to fusion weights, filters or extractors must keep
recall@k above the recorded baseline. This is the subsystem where "it looks fine" is least acceptable.

---

## 9. Motion knowledge model

### 9.1 The three levels

```
Primitive      atomic, parameterised, deterministic       e.g. scale_to, typewriter, wipe
Recipe         named, reusable composition of primitives  e.g. overshoot_scale_reveal
SceneGraph     a recipe instantiated in a beat with       e.g. overshoot_scale_reveal(subject=logo#3,
               concrete assets and token values                 dur=380ms, from=0.86)=node tree
```

A `MotionRecipe` is what Newton accumulates instead of videos: a small, retargetable, citable unit of
motion-design knowledge.

### 9.2 Primitive set (v1 — 18 primitives)

| Group | Primitives | Parameters (excerpt) |
|---|---|---|
| Transform | `set_transform`, `animate` | translate, scale, rotate, skew; from/to; easing |
| Appearance | `opacity`, `blur`, `shadow`, `blend` | amount, radius, mode |
| Shape | `rect`, `rounded_rect`, `ellipse`, `line`, `path`, `clip` | geometry, fill, stroke, corner radius |
| Image | `place`, `crop_focus`, `ken_burns`, `mask_reveal` | anchor, zoom range, path |
| Text | `text`, `typewriter`, `word_reveal`, `line_mask`, `counter` | content, font ref, size, tracking, leading |
| Utility | `group`, `stagger`, `hold`, `sync_to_beat` | delay, count, bpm ref |

Each primitive is a Go function with a stable name and a JSON parameter schema; the schema is the
source of truth for both validation and model prompts (`newton schema primitives --json`). Adding a
primitive is a semver-minor change; changing its semantics is a major change with a migration.

**Easing** is a first-class value: `{"type":"cubic","p":[0.22,1,0.36,1]}` or
`{"type":"spring","stiffness":180,"damping":18,"mass":1}` evaluated analytically (damped harmonic
oscillator), not integrated per-frame from wall-clock time — so frame N is independent of how long
rendering took.

### 9.3 Recipe document (illustrative, schema_version 1)

```json
{
  "schema_version": 1,
  "name": "overshoot_scale_reveal",
  "intent": ["reveal", "emphasis"],
  "summary": "Element scales up past its final size and settles, with a fast opacity ramp.",
  "requires": {"primitives": ">=1.0 <2.0"},
  "duration": {"default_ms": 420, "min_ms": 240, "max_ms": 900},
  "slots": [
    {"name": "subject",  "type": "asset_ref",  "role": "hero"},
    {"name": "from",     "type": "number",     "min": 0.60, "max": 0.98, "default": 0.86},
    {"name": "overshoot","type": "number",     "min": 0.00, "max": 0.12, "default": 0.04},
    {"name": "dur",      "type": "duration",   "ref": "duration"},
    {"name": "accent",   "type": "color_role", "default": "accent"}
  ],
  "timeline": [
    {"target": "slot:subject", "property": "scale",
     "from": "slot:from", "to": {"expr": "1 + slot:overshoot"},
     "from_t": 0.0, "to_t": 0.42,
     "easing": {"type": "cubic", "p": [0.16, 1, 0.3, 1]}},
    {"target": "slot:subject", "property": "scale",
     "from": {"expr": "1 + slot:overshoot"}, "to": 1.0,
     "from_t": 0.42, "to_t": 1.0,
     "easing": {"type": "spring", "stiffness": 220, "damping": 16}},
    {"target": "slot:subject", "property": "opacity",
     "from": 0.0, "to": 1.0, "from_t": 0.0, "to_t": 0.25,
     "easing": {"type": "linear"}}
  ],
  "constraints": ["grid_align(8)", "no_text_overflow"],
  "provenance": {"observation_ids": [4121, 4122], "reference_ids": ["ref_01J…"]}
}
```

Expressions are a **closed** mini-language (`slot.x`, numeric literals, `+ - * /`, `min`, `max`,
`clamp`) — no arbitrary evaluation, no strings, no I/O. That is enough for retargeting and small enough
to validate exhaustively.

### 9.4 Extraction: deterministic first, model second

This is where the "weak LLMs" requirement is actually met.

1. **Pattern miner (no LLM).** From the numeric observation series, detect known signatures: monotonic
   scale ramp with overshoot; directional slide; opacity fade; wipe by edge sweep; letter-by-letter
   text reveal; camera push; cut-on-beat. Each signature maps to a recipe template with parameters
   fitted by least squares. A 3-minute reference typically yields 5–15 candidate recipes from this step
   alone, with zero model calls.
2. **Model abstraction (optional).** Given a *fitted* candidate plus its keyframes and reference
   observations, the model may (a) name it, (b) assign intent tags, (c) propose slot ranges, (d) merge
   duplicates. It may not invent parameters — the numeric values come from the fit.
3. **Validation.** Schema + semantic checks: duration within range, expressions type-correct, primitive
   version satisfied, contrast of any color role it uses, and a preview render of 5 frames that must
   pass structural checks. A recipe that fails validation is stored as `rejected` with findings, never
   silently kept.
4. **Promotion.** Recipes enter the shared library only after (3) and one human `--promote`, or
   automatically when `origin=extracted` and validation is clean and a config flag allows it.

### 9.5 Lifecycle and compatibility

- `recipe.schema_version` for document format; `requires.primitives` for renderer capability.
- A primitive breaking change ships with a migration function `v1→v2` applied on read; a recipe that
  cannot be migrated is flagged `incompatible` and excluded from proposals (not deleted — provenance
  matters).
- Usage tracking (`usage_count`, last-used render outcome) feeds proposal ranking: recipes that
  actually shipped rank above recipes that merely validated. This is Newton's substitute for taste.

---

## 10. Creative direction and storyboard

### 10.1 Stage sequence with an explicit approval gate

```
brief ──► facts ──► direction×2-3 ──► [pick] ──► storyboard v1 ──► validate ──► APPROVE ──► produce
             │                                                │                    │
        (claims + sources)                              (findings)          (hash-bound)
                                                                                   │
                                              evaluate ◄── render ◄───────────────┘
                                                  └────► patch ──► storyboard v1+n (re-approve if structural)
```

The gate is not advisory: `render` refuses if `storyboard.content_hash` has no matching approved
`approval` row. This is the mechanism behind "storyboard approval before autonomous production", and it
is enforced in the application layer, not the CLI, so MCP clients cannot route around it.

### 10.2 Brief and facts

```go
type CreativeBrief struct {
    Product      string   `json:"product"`
    OneLiner     string   `json:"one_liner"`
    Audience     string   `json:"audience"`
    Promise      string   `json:"promise"`
    ProofPoints  []string `json:"proof_points"`
    Tone         []string `json:"tone"`         // editorial, playful, technical…
    DurationMS   int      `json:"duration_ms"`
    Aspects      []Aspect `json:"aspects"`      // 16:9, 9:16, 1:1
    MustInclude  []string `json:"must_include"` // logo, url, price
    MustAvoid    []string `json:"must_avoid"`
    Assets       []AssetRef `json:"assets"`     // logo, screenshots, music
    References   []string `json:"references"`   // reference ids the user likes
}
```

**Facts are a table with sources, not prose.** Every claim used in copy has `text`, `source`
(URL/file/segment id) and `verified bool`. A beat that uses an unverified claim fails validation. This
is the single most effective anti-hallucination device in the system, and it is cheap.

### 10.3 Direction

A `Direction` is a *proposal with tokens*, not a mood paragraph:

```json
{
  "name": "concrete / editorial",
  "thesis": "Product as sculpture: hard light, one accent, no decoration.",
  "tokens": {
    "palette": {"bg": "#0B0B0C", "ink": "#F4F1EA", "accent": "#E4572E"},
    "type": {"display": "Plex Sans Condensed 700", "body": "Plex Sans 400", "scale": [96,64,40,28]},
    "grid": {"cols": 12, "margin": 96, "gutter": 24},
    "motion": {"character": "decisive", "default_easing": "cubic(0.22,1,0.36,1)",
               "cut_on_beat": true, "max_overlap_ms": 120}
  },
  "references": ["ref_01J…", "ref_01K…"],
  "sample_beats": ["…"]
}
```

Two or three of these are produced, ranked by fit to the brief (tone distance, reference similarity,
feasibility against available assets). A human picks one; an agent may pick with `--auto` only if the
brief sets `allow_auto_direction`.

### 10.4 Storyboard

```go
type Beat struct {
    ID        string        `json:"id"`
    Intent    BeatIntent    `json:"intent"`     // establish|reveal|prove|transition|close
    Duration  domain.Frame  `json:"duration"`   // frames, not seconds
    Recipe    RecipeRef     `json:"recipe"`     // id + slot bindings
    Visual    VisualSpec    `json:"visual"`     // asset refs, layout hints
    Copy      *Copy         `json:"copy,omitempty"`
    Audio     *AudioCue     `json:"audio,omitempty"` // track ref, beat offset, gain
    Claims    []ClaimRef    `json:"claims,omitempty"`
}
```

Beat durations sum to the brief's duration within ±2 frames; overruns are a validation error, not a
silent trim.

**Validators** (all deterministic, all run before approval):

| Check | Rule | Failure |
|---|---|---|
| Duration sum | equals target ±2 frames | error |
| Reading speed | `chars / (duration_s)` ≤ 18 CPS for body, ≤ 12 for legal | error |
| Contrast | text vs sampled background ≥ 4.5:1 (body), ≥ 3:1 (display ≥ 32 px) | error |
| Safe area | all text within 5% margin; 9:16 keeps top/bottom 12% clear | error |
| Asset availability | every referenced asset exists and is licensed for this use | error |
| Recipe compatibility | primitive version satisfied; slots in range | error |
| Claim sourcing | every `Claims` entry resolved and verified | error |
| Motion density | ≤ N cuts per 10 s, no two cuts < 6 frames apart | warning |
| Brand | palette roles within ΔE threshold of tokens, logo min size | warning |

Warnings can be accepted explicitly (`--accept-warning <code>`), recorded in the approval. This is how
"autonomous production" stays honest: everything that ships was either validated or consciously
overridden.

### 10.5 Making cheap models work

Concretely, in order of leverage:

1. **One decision per call.** `pick_direction`, `plan_beats` (given a fixed beat-count range),
   `bind_recipe` (given 5 candidates, choose one), `write_copy` (given a beat and a character budget).
   A 7B-class model can do each of these; none of them requires holding the whole video in context.
2. **Choices, not generations.** Retrieval supplies candidate recipes, palettes (from reference
   analysis), and copy patterns. The model selects and adjusts, which is a classification task.
3. **Schema-constrained decoding** where available, JSON-mode plus repair where not. Repair is bounded
   at 2 attempts; then the deterministic fallback runs (nearest-matching library recipe and templated
   copy) and the artifact is marked `fallback: true` so quality expectations stay calibrated.
4. **No free-form intermediate artifacts.** Every model output is a validated document; nothing
   downstream parses prose.
5. **Prompt caching** of the stable prefix (primitive reference, tokens, rules) — the docs are large and
   identical across calls.

---

## 11. Rendering and evaluation

### 11.1 Compile, then paint

```
Storyboard(approved) ──compile──► SceneGraph per beat  (structural, cacheable)
                                      │
                      evaluate(t)  ───┼──► FramePlan (display list, pure)
                                      ▼
                    raster.Renderer ────► image.Image
                                      │
                    render.executor ────┘──► encode (ffmpeg) ──► mp4 + manifest
```

- `compose.compile` resolves recipe slots against the theme and beat assets, producing a
  `SceneGraph` (nodes, animated properties, draw order). Pure; no I/O; cacheable by hash.
- `compose.evaluate` samples the graph at a frame index and flattens it into a `FramePlan`: an ordered
  list of typed draw operations with resolved geometry. Pure; parallelisable; cheap.
- `raster` executes the plan. **Default backend: `tdewolff/canvas`** (pure Go, MIT, paths/strokes/
  gradients/text-shaping/SVG/PDF/raster), which also renders text through path conversion — a
  determinism benefit. **Optional backend: headless Chrome** (`render.raster = "chrome"`, per project),
  driven over CDP with no intermediate framework, for HTML/CSS compositions and richer typography. PNG
  is the inspection format, encoded with stdlib `image/png` from the same RGBA buffer (never through
  `canvas`'s `renderers.PNG`, which drags in ~30 indirect modules — §16.1); raw RGBA is the fast path.

  The backend split is a measured judgement, not a preference *(measured, 1080p, 11-op scene)*: canvas
  508 ms/frame (p95 586), Chrome 354 ms/frame (p95 392) including a 273 ms PNG screenshot; canvas is a
  14.6 MB binary, Chrome is a 12.6 MB binary plus a ~493 MB installed browser. Geometry, SVG, gradients,
  masks, transforms and alpha compositing agree within ±1–2 levels (MAE 0.24–0.60 per region); text is
  the only material difference (MAE 47.6). Both are deterministic across processes. So canvas is the
  default by distribution and simplicity, and Chrome is promoted per project when type is the point —
  `newton doctor` verifies the browser path and version, and the choice is recorded in the manifest as
  `tools.raster`. U1 carries the one open typography question (§19-U1).
- `render.encode` pipes frames to FFmpeg (`-f rawvideo -pix_fmt rgba -s WxH -r fps -i -`), or encodes
  per-beat segments and concatenates when parallelism demands it. Audio is mixed and loudness-normalised
  in the same adapter.

`FramePlan` is the interchange format, and the spike validated it rather than assuming it: the same
scene expressed once as a display list rendered through canvas and through Chrome/HTML/CSS produced the
same geometry, gradients, masks and alpha values. That is what makes a backend swap a
`ports.Renderer` choice rather than an architecture change, and it means `compose` can be tested against
one set of golden frames on either engine.

### 11.2 Parallelism and invalidation

- Beats are independent → render beat-parallel (bounded by cores), then encode sequentially in beat
  order. Determinism is preserved as long as each beat's frames are identical, which per-beat rendering
  guarantees by construction (no shared RNG across beats; seed = hash(beat, manifest)).
- `render.invalidate` maps a `Patch` to affected beat IDs, so a copy change re-renders one beat
  (seconds) rather than the film (minutes). Frame ranges per beat are recorded in the manifest.
- Two modes: `--proxy` (half resolution, every 2nd frame, fast codec) for review loops, `--final`
  (full spec) for delivery. Proxy and final use the same compile path, so composition errors surface
  early.

### 11.3 Manifest (reproducibility contract)

```json
{
  "render_id": "rnd_01J…",
  "storyboard": {"id": "sb_01J…", "revision": 4, "content_hash": "sha256:…"},
  "project": {"fps": "30/1", "width": 1920, "height": 1080},
  "seed": 8814421,
  "inputs": [
    {"kind": "asset", "ref": "logo", "hash": "sha256:…"},
    {"kind": "font", "name": "Plex Sans", "version": "3.1.0", "hash": "sha256:…"},
    {"kind": "recipe", "id": "rcp_01J…", "version": "1.3.0", "hash": "sha256:…"}
  ],
  "tools": {
    "ffmpeg": "9.0.2-full_build-www.gyan.dev",
    "raster": "canvas/09804640d00c",
    "newton": "0.4.1"
  },
  "beats": [{"id": "b3", "frames": [186, 210], "recipe": "rcp_…", "out_hash": "sha256:…"}],
  "encode": {"codec": "h264", "crf": 18, "preset": "slow", "pix_fmt": "yuv420p"}
}
```

`tools.raster` is the backend identity string — `canvas/<module-version>` or `chrome/<browser-version>` —
so a render can be attributed to exactly one rasteriser, and a Chrome auto-update shows up as a changed
input rather than as an unexplained pixel diff.

`newton render verify <id>` re-renders and compares per-beat frame hashes. Any mismatch names the
non-deterministic input — which is the only practical way to keep a determinism claim honest.

### 11.4 Evaluation layers

| Layer | Measures | Method | Cost | Blocks shipping? |
|---|---|---|---|---|
| **L0 structural** | duration, fps, resolution, audio sync, silence spikes, dropped/duplicated frames, text overflow, contrast, safe area | deterministic checks over manifest + sampled frames | ms | yes |
| **L1 perceptual** | motion timing accuracy (does a 400 ms ramp take 400 ms?), easing profile match, palette drift, per-beat frame-hash stability, artefact detection (banding, clipping) | numeric comparison of rendered frame series against the intended graph; SSIM/pHash between preview and final | seconds | configurable |
| **L2 semantic** | does the video communicate the brief? is the copy legible and on-message? does it look like the chosen direction? | vision-capable model over 8–12 sampled frames + a motion summary, returning structured findings | one model call | no (advisory) |

L2 is advisory by design. A model's judgement cannot be a release gate for a solo developer, but it is
excellent at catching "the logo is invisible on this background" and "beat 5 has no focal point".
Findings are structured (`criterion`, `beat`, `severity`, `evidence_frame`, `suggestion`) so they can
be converted into patches instead of being read as prose.

### 11.5 Refinement loop

```
render → evaluate → findings → patch(set) → apply → invalidate(beats) → re-render → re-evaluate
```

- Patch types are enumerable and typed: `recipe_param`, `duration`, `copy_edit`, `palette`, `layout`,
  `audio_gain`, `replace_recipe`. Nothing else can be changed autonomously.
- **Only structural patches need re-approval** (`replace_recipe`, layout changes that alter the beat
  plan, copy changes affecting claims). Parameter nudges do not — they preserve the approved intent.
- Stopping rules: stop when no critical finding remains; or after `max_iterations` (default 3); or when
  the finding set stops shrinking (oscillation guard); or when the iteration budget (model tokens +
  render minutes) is exhausted. Every iteration is recorded as its own `render` row, so the history is
  auditable and the best-scoring render can be chosen rather than the last.
- The loop never regenerates the storyboard. A model that can rewrite the whole board on every
  evaluation produces oscillation and destroys the approval contract.

---

## 12. Agent and human interfaces

### 12.1 CLI (canonical human/script surface)

```
newton init <name>                        create project + tokens
newton brief set|show|edit
newton ref add <path|url>…                enqueue ingestion
newton ref list|show|rm|reanalyse
newton analyze <ref> [--stage …] [--level …]
newton search "<query>" [--json] [--k 10] [--filter k=v]…
newton recipe list|show|extract <ref>|preview <id>|promote <id>
newton direct [--proposals 3] [--pick <name>]
newton storyboard show|diff|patch <file>|validate|approve|reject
newton render [--proxy|--final] [--beat b3] [--async]
newton evaluate <render> [--layer L0,L1,L2]
newton refine <render> [--max-iterations 3]
newton produce                            brief → direction(pick) → storyboard → approve → render → evaluate
newton watch <job>                        attach to a running job from any terminal
newton jobs list|cancel|retry
newton doctor                             toolchain, DB, indexes, renderer, keys, disk
newton schema tools|primitives|recipes --json
newton config get|set|path
newton tui
newton mcp [--http addr]
```

Conventions: every command takes `--project`, `--json`, `--quiet`; progress to stderr, data to stdout
(so `| jq` works); exit codes `0` ok, `1` error, `2` usage, `3` validation failure, `4` approval
required, `5` external tool missing. Long operations print a job ID immediately and then progress.

### 12.2 MCP surface

Tools are coarse-grained and job-oriented. Names use dots, arguments are objects, results are
`{ok, job_id?, data?, error?}`.

| Tool | Async | Purpose |
|---|---|---|
| `project.list` / `project.get` | no | discover state |
| `brief.set` | no | structured brief intake |
| `reference.add` | **yes** | ingest a file/URL (idempotency key) |
| `reference.list` / `reference.get` | no | status, analysis summary |
| `analysis.start` / `analysis.status` | **yes** / no | (re)analyse, observe stages |
| `search` | no | structured + semantic query, returns hits + citations |
| `recipe.list` / `recipe.get` / `recipe.preview` | no / no / **yes** | library access, preview render |
| `direction.propose` | **yes** | 2–3 tokenised directions |
| `storyboard.generate` | **yes** | draft storyboard from a direction |
| `storyboard.get` / `storyboard.patch` | no | read, JSON Patch (`application/json-patch+json`) |
| `storyboard.validate` | no | findings before approval |
| `approval.request` / `approval.grant` | no | explicit gate (elicitation-friendly) |
| `render.start` / `render.status` / `render.cancel` | **yes** | production |
| `evaluate.run` | **yes** | L0–L2 findings |
| `refine.run` | **yes** | bounded refinement loop |

Resources: `newton://project/{id}`, `newton://project/{id}/storyboard/{rev}`,
`newton://reference/{id}/segment/{id}`, `newton://render/{id}/manifest`, `newton://recipe/{id}`.
Prompts: `launch-video` (the end-to-end workflow as a prompt with arguments), `analyse-reference`.

Implementation notes: `github.com/modelcontextprotocol/go-sdk` v1.8.0 (official, Tier 1), `mcp.AddTool`
infers input schema from Go structs with `jsonschema` tags; **never write to stdout** in a stdio server
(log to stderr); emit progress via the SDK's progress support, keyed by the tool call's progress token.

### 12.3 TUI

`bubbletea` + `lipgloss`. Four screens: **References** (grid of keyframes, analysis status),
**Storyboard** (beats as cards, duration bars, findings inline), **Render** (frame preview, progress,
per-beat states), **Doctor** (toolchain/keys/index health). Approvals happen here with a visible diff of
what changed since the last approval, because rubber-stamping is the failure mode of approval gates.

### 12.4 Shipped agent contract

`docs/agents/AGENTS.md` states the workflow rules an agent must follow, in the same spirit as a repo's
contribution guide: always validate before requesting approval; never invent product claims (use
`facts`); never call `render.start` without an approved hash; prefer `storyboard.patch` to regeneration;
report `job_id` and poll rather than blocking; ask for a human decision at the approval gate. This file
is the portable part of agent-agnosticism — it works even for an agent with only a shell.

---

## 13. Providers, models, and BYOK

### 13.1 Roles, not models

Application code names a **role**; the registry resolves it to a provider+model:

| Role | Used by | Needs | Cheap default | Quality option |
|---|---|---|---|---|
| `plan` | direction, beat planning | long context, structured output | mid-tier hosted | frontier |
| `extract` | recipe abstraction, schema repair | structured output, tools | small hosted or 7–8B local | mid-tier |
| `caption` | vision observations | vision, structured output | small vision model | frontier vision |
| `critic` | L2 evaluation | vision, long context | small vision model | frontier vision |
| `embed` | text/image embeddings | dim stability | local or cheap API | larger model |
| `asr` | transcription | word timestamps | local whisper server | hosted ASR |

Resolution order: per-call override → project config `[roles]` → user config → built-in default for
the role. A role may be bound to `local` with no key at all — that is a supported configuration, not a
degraded one.

### 13.2 Key resolution and storage

Precedence: `--api-key` flag (ephemeral, not persisted) → `NEWTON_<PROVIDER>_API_KEY` env →
OS keyring (`newton auth login <provider>`) → project `.newton/keys.toml` (0600, warned, for CI) →
error. Keys never enter the database, never appear in manifests, and are redacted by a `slog.Handler`
that masks any value matching a registered secret (registered at load time — pattern-matching on
`sk-` is not enough).

`newton auth status` lists providers, whether a key resolves, and its *source*, never its value.

### 13.3 Provider matrix (v1 adapters: three)

| Adapter | Covers | Notes |
|---|---|---|
| `openaicompat` | OpenAI, Groq, Together, OpenRouter, DeepSeek, Fireworks, vLLM, llama.cpp server, LM Studio, Ollama's `/v1` | One implementation, configurable base URL + auth header. Structured output via `response_format: json_schema` where supported; falls back to `json_object` + validate/repair. |
| `anthropic` | Claude family | Tool-use-constrained structured output; vision via image blocks; no native JSON schema mode → schema is expressed as a tool and the call is forced. |
| `google` | Gemini family | `responseSchema`; native video input is the one place a whole-clip call is legitimate (`analysis/vision` "video" mode), still recorded as an observation with confidence. |

Explicitly **not** a dependency: provider SDK modules. Three HTTP clients with typed request/response
structs and `httptest` contract tests are smaller, more predictable, and avoid the Azeru mistake of
importing a large module (`ollama/ollama`) for two endpoints.

### 13.4 Failure policy

- Capability mismatch → `ErrCapability` at planning time, before a job is queued (fail fast, not
  mid-render).
- Transient (429/5xx/timeout) → bounded exponential backoff with jitter, respect `Retry-After`, then a
  typed `ErrRateLimited` that surfaces the provider and reset time.
- Deterministic failure (400 schema rejection) → one schema-repair attempt with the validator message,
  then fail the stage with the model's raw output captured as an artifact for debugging.
- **No silent fallback between providers.** A fallback would change the output of a stage without
  changing its inputs, violating reproducibility. If a fallback is desired, it is an explicit
  configured chain recorded in the manifest as `model_used`.
- Budget caps (`--max-cost`, project `budget.per_render`) are enforced by the registry before the
  request, and cost is computed from the provider's price table in config, so an offline user can
  still get a warning.

---

## 14. Configuration, jobs, concurrency, observability

### 14.1 Configuration

Precedence (highest first): command flag → `NEWTON_*` env → project `.newton/config.toml` → user
`~/.newton/config.toml` → built-in defaults. Format: **TOML** (comments, no significant indentation, no
YAML's silent type coercions). Loading is strict: unknown keys are errors, so a typo cannot silently
disable a setting. Every field is typed (`time.Duration`, sizes as int64 + unit, enums) and validated
with a message that names the file and key.

```toml
[project]
name = "headphones-launch"
fps  = "30/1"
size = [1920, 1080]

[roles]
plan    = "openai/gpt-5-mini"
extract = "local/qwen3-8b"
caption = "google/gemini-flash"
embed   = "local/nomic-embed-text"
asr     = "local/whisper-small"

[analysis]
level = "standard"
proxy_height = 720
scdet_threshold = 12

[index]
vector_backend = "exact"        # exact (default) | vec0 — see ADR-003

[render]
raster = "canvas"               # canvas (default) | chrome — see §19-U1
crf = 18
keep_frames = false

[budget]
per_render_usd = 2.00
```

There is no `LicenseKey`-style dead field (Azeru had one). Anything in the config is read by exactly
one component, and `newton config check --explain` prints the resolved value and its source for every
key — the diagnostic that makes layered config debuggable.

### 14.2 SQLite concurrency

- WAL mode, `synchronous=NORMAL`, `busy_timeout=5000`, `foreign_keys=ON`.
- **Two handles on one file**: a read pool (`SetMaxOpenConns(NumCPU)`) and a single writer
  (`SetMaxOpenConns(1)`). WAL allows concurrent readers with one writer, so this maximises throughput
  without the "serialise everything on one connection" mistake the audit found in Azeru.
- **Inside an open write transaction, query the `*sql.Tx` — never `*sql.DB`.** With
  `MaxOpenConns(1)` the writer's only connection is owned by the open transaction, so any
  `Query`/`QueryRow` issued on the `*sql.DB` waits for a connection that cannot be returned until the
  transaction ends. It is a self-deadlock, not a busy conflict: `busy_timeout` does not apply to
  connection acquisition, so nothing logs, nothing errors, and with a background context it hangs
  forever. This was hit during the vector spike (one INSERT loop plus one `SELECT` on the same
  `*sql.DB`) and it is the worst class of bug in this design — silent, load-dependent, and invisible
  in a debugger at the wrong moment.

  Concrete rules, enforced by the store package rather than by discipline:
  1. **Resolve before `Begin`.** Any read whose result the transaction needs (filter id sets, counts,
     the row you are about to update) is performed first, outside the transaction. This is the rule the
     spike's ingest path now follows, and it is also the better query plan: you do not hold the write
     lock across a scan.
  2. **Pass `*sql.Tx` explicitly.** Repo helpers used inside a transaction take a `*sql.Tx` (or a tiny
     `dbExecutor` interface with only `Exec`/`Query`), so the `*sql.DB` is not in scope where the
     mistake is possible.
  3. **`store.WithTx(ctx, fn func(*sql.Tx) error)` is the only transaction entry point.** It rolls back
     on panic, and it accepts an optional `*sql.Tx` to allow nesting without a second connection.
  4. **A test covers it:** `TestTxDoesNotSelfDeadlock` opens a write transaction, attempts a `*sql.DB`
     query under a 2-second context, and asserts the typed error — so a future refactor that
     reintroduces the pattern fails in `go test`, not in a user's ingest run.
- Transactions are short and never span an external call (FFmpeg, HTTP). A model call inside a write
  transaction would block every other writer for seconds.
- Writes from the pipeline are batched per stage (one transaction per stage output, not per row).
- A project lease (`project.lease_owner`, `lease_until`) prevents two processes from mutating the same
  storyboard, while allowing concurrent read-only access and analysis of *different* projects.

### 14.3 Jobs

```
queued ──► running ──► succeeded
   ▲          │  └───► failed (retryable ∧ attempts < max) ──┐
   └──────────┴─────────────────────────────────────────────┘
              └───► canceled (ctx cancelled / user)
```

- Claiming uses a lease: `UPDATE job SET lease_owner=?, lease_until=now+30s, state='running' WHERE id IN
  (SELECT id FROM job WHERE state='queued' ORDER BY priority DESC, created_at LIMIT 1)`. A crashed
  worker's job is reclaimed when the lease expires — the direct fix for Azeru's "documents stuck in
  processing forever".
- Heartbeats extend the lease every 10 s and write throttled progress (≤ 4 writes/s).
- Retries are bounded per job kind with jittered backoff; non-retryable errors (`ErrValidation`,
  `ErrCapability`, `ErrToolMissing`) fail immediately and record a typed error for the UI.
- `idempotency_key` is required for `reference.add` and `render.start`; a duplicate returns the existing
  job. This is what makes agent retries safe.
- Cancellation is cooperative: a `cancel_requested` flag is polled at stage boundaries and the stage's
  `context` is cancelled, which kills FFmpeg (SIGKILL after a grace period) and leaves the partial
  artifact in a temp path that is never promoted to the CAS.

### 14.4 Error taxonomy

```go
var (
    ErrValidation  = errors.New("validation")   // bad input; do not retry
    ErrCapability  = errors.New("capability")   // model/tool cannot do it
    ErrToolMissing = errors.New("tool missing") // ffmpeg/ffprobe/whisper absent
    ErrRateLimited = errors.New("rate limited")
    ErrTransient   = errors.New("transient")
    ErrCanceled    = errors.New("canceled")
    ErrConflict    = errors.New("conflict")     // stale hash, locked project
)
```

Rules: wrap with `%w`; never return raw `err.Error()` to a client (Azeru leaked internals in HTTP
responses); every error crossing a surface has `code`, `message`, `detail` (optional, redacted) and
`hint` (what to do next). `hint` is what makes a CLI usable: `ffmpeg not found → install ffmpeg ≥ 6.0
or set NEWTON_FFMPEG=/path`.

### 14.5 Observability

- `log/slog` with a JSON handler when `--json`/`NEWTON_LOG=json`, text otherwise. Every record carries
  `project_id`, `job_id`, `stage`, `ref_id` when applicable — the correlation Azeru's bare
  `log.Printf` could not provide.
- Timing per stage is written to `stage_run.artifact_json` and aggregated by `newton stats` (p50/p95
  per stage and per media minute). Performance work is driven by that table, not by intuition.
- `newton doctor` checks: FFmpeg/ffprobe presence and version ≥ 6.0, encoder availability, fonts,
  DB integrity (`PRAGMA integrity_check`), derived-index row counts vs source counts, vector backend +
  resident bytes + dimension vs `embedding` rows, orphaned blobs, key resolution per role, disk space,
  schema version, and — when `render.raster = "chrome"` — the browser path and version that the
  manifest will record.
- No OpenTelemetry in v1: a local tool with one process does not need trace propagation, and adding it
  before there is a distributed system is the kind of accidental complexity this design is trying to
  avoid. The `Notifier` event stream is the seam if it is ever needed.

---

## 15. Testing strategy

Azeru had zero tests, and the audit's bug list (stale FTS after soft delete, ignored DDL errors,
byte/rune indexing, discarded page numbers) is exactly what tests would have caught. Newton's test
strategy is therefore part of the architecture, not a later phase.

### 15.1 Fixtures without binaries

All media fixtures are generated at test time:

```
ffmpeg -f lavfi -i testsrc2=size=640x360:rate=30:duration=6 \
       -f lavfi -i sine=frequency=440:duration=6 \
       -vf "drawtext=text='shot %{n}':fontsize=28" -shortest out.mp4
```

plus scripted variations: hard cuts at known frames, a 12-frame dissolve, a 500 ms zoom, a silent
segment, a 2-pixel static shot. Expected values (cut frames, motion class) are declared in YAML
alongside. No binary blobs in git, no licence questions, fully deterministic.

### 15.2 Test layers

| Layer | What | Runs in |
|---|---|---|
| Unit | domain invariants (interval algebra, slot validation, easing monotonicity, reading speed) | every `go test` |
| Architecture | import matrix (`go list -deps` parsing) | every `go test` |
| Store | migrations up from empty, repo round-trips, FTS and vector parity after `Rebuild`, and `TestTxDoesNotSelfDeadlock` (§14.2) | in-memory/temp SQLite |
| Adapter contract | one suite per port, run against every implementation (`ffmpeg` with fixtures, `openaicompat` against `httptest`, `exact` vs optional `vec0` over the same ids) | `go test` (short) |
| Golden render | render fixed scenes → per-frame RGBA hash must equal recorded values, **per backend** | `go test` |
| Determinism | render twice in one run and in two processes; frame hashes equal | `go test -run Determinism` |
| Retrieval regression | golden queries → expected segment IDs | `go test` |
| Schema snapshots | JSON schema of every MCP tool and recipe document | `go test` |
| End-to-end | synthetic reference → analysis → recipe → storyboard (approved) → render → L0 | `go test -tags e2e` |

Golden hashes are recorded per `(backend, platform)` pair from the start, because revision 2 has two
backends and a determinism finding on Windows is not a finding on macOS. A mismatch within a
`(backend, platform)` pair is a determinism bug, not a baseline update; a mismatch *between* platforms
is a portability bug and is treated as one.

### 15.3 What is deliberately not tested

Model output quality. It is not a function, it drifts with provider versions, and asserting on it
produces flaky tests. Instead: schema validity, repair-loop behaviour, fallback selection, and
deterministic validators are tested with recorded provider responses (`httptest` fixtures), and output
quality is handled by the evaluation harness on real projects.

### 15.4 CI

`go vet`, `go test ./...`, `CGO_ENABLED=0 go build ./...` on linux/amd64, darwin/arm64, windows/amd64,
plus a `newton doctor --offline` smoke test. No `golangci-lint` in the critical path initially — `vet` +
the architecture test + `gofmt` cover the failures that matter; add linters when they catch something
real.

---

## 16. Dependencies and external tools

### 16.1 Go modules (all CGO-free)

| Dependency | License | Role | Why this and not an alternative |
|---|---|---|---|
| `modernc.org/sqlite` | BSD-3 | SQLite driver | Pure Go, FTS5/JSON1/R-Tree on by default; `mattn` needs CGO + build tags |
| `modernc.org/sqlite/vec` — **optional** | Apache-2.0/MIT (sqlite-vec) | `vec0` tables, `vec_*` functions; only with `[index] vector_backend = "vec0"` | Bundled and CGO-free, but 5.6× slower than the exact scan at 20k × 768 *(measured)* and duplicates the vector payload; kept behind the port, not imported by default |
| `github.com/modelcontextprotocol/go-sdk` | Apache-2.0 | MCP server/client | Official, Tier 1, schema inference from structs, progress + elicitation support |
| `github.com/oklog/ulid/v2` | Apache-2.0 | sortable IDs | 30 lines of `crypto/rand` if avoided; ULIDs sort by creation, which helps cursors |
| `github.com/BurntSushi/toml` | MIT | config | stdlib has no TOML; YAML has worse failure modes for hand-edited config |
| `github.com/spf13/cobra` | Apache-2.0 | CLI | Subcommand tree, flag groups, shell completion; `urfave/cli/v3` is a fine lighter alternative |
| `github.com/charmbracelet/bubbletea`, `lipgloss` | MIT | TUI | The mature Go TUI stack; no alternative worth the risk |
| `github.com/tdewolff/canvas` | MIT | default raster backend | Pure Go, paths/gradients/text shaping/SVG/PDF; `fogleman/gg` is simpler but weaker at text. **Caveat:** the `renderers.PNG` subpackage pulls ~30 indirect modules (gonum, go-chart, AVIF/WebP, TeX). Import only `canvas` core + our own raw-RGBA `canvas.Writer` (which also feeds FFmpeg directly); that removes the tree and the PNG encode |
| `github.com/santhosh-tekuri/jsonschema/v6` | Apache-2.0 | validate model output + recipe docs | Correct draft 2020-12 implementation; hand-rolling JSON Schema is a trap |
| `golang.org/x/image` | BSD-3 | font parsing, draw ops | Standard extension; avoids a font library dependency |

Optional, added only when needed: `gonum.org/v1/gonum` (FFT/statistics — replaceable by ~200 lines),
`golang.org/x/sync/errgroup` (bounded fan-out).

### 16.2 Rejected dependencies

| Rejected | Reason |
|---|---|
| `gin-gonic/gin` | No HTTP server in v1; `net/http` suffices for MCP's optional transport |
| `gorm.io/gorm` + `glebarez/sqlite` | Soft delete and implicit behaviour caused two audit bugs; raw SQL is clearer for filter-heavy queries |
| `amikos/chromadb` / hand-rolled Chroma client | External runtime, no transactional coupling, no interval filters |
| `ollama/ollama` SDK | Large module for two HTTP endpoints; the OpenAI-compatible adapter covers it |
| `u2takey/ffmpeg-go` | String-building DSL; loses argv safety |
| `chromedp` (and any Chrome automation framework) | The spike drove Chrome over raw CDP in ~150 lines; a framework adds a dependency, its own update cadence and its own error surface for a backend that is optional. Revisit only if the raw client needs a feature it cannot express |
| `mattn/go-sqlite3` | CGO; kills static builds and `go install` |
| `go-skia`, `bimg`, `libvips` | CGO and large native artefacts |
| Any Python sidecar for analysis | Distribution burden; the Go-native path is sufficient for structural analysis |

### 16.3 External tools

| Tool | License note | Required | Role |
|---|---|---|---|
| FFmpeg / ffprobe ≥ 6.0 | **LGPL-2.1+** if built without GPL components; many distributed "full" builds (e.g. gyan.dev) are **GPL-3** | yes | decode, encode, mux, probe, scene detect, loudness |
| Whisper (whisper.cpp server or hosted) | MIT (whisper.cpp), model licences vary | optional | transcription; reached over an OpenAI-compatible HTTP endpoint to avoid CGO |
| Tesseract | Apache-2.0 | optional | text-overlay OCR |
| Fonts (IBM Plex / Inter / JetBrains Mono) | OFL-1.1 | bundled | deterministic typography |
| system CA bundle | — | yes | TLS to providers |

**Licensing consequence worth stating plainly:** if Newton bundles an FFmpeg build, the *distribution*
must comply with that build's licence. The safe default is "require an installed FFmpeg, detect the
build, record it" (which also keeps the binary small); bundling should ship an LGPL build with the
required notices. This is an unresolved packaging decision (§19-U7).

---

## 17. Implementation phases

Solo-developer estimates, assuming part-time work. Each phase ends with something runnable and a
measurable exit criterion; no phase is "foundation only".

### Phase 0 — Skeleton and invariants (≈1 week)

`go.mod`, `cmd/newton`, `config`, `obs`, `store/sqlite` (migrations), `domain` (ids, time, project),
`blob`, `doctor`, architecture test.

**Exit:** `newton doctor` reports every dependency and DB state; `go test ./...` passes including the
import-matrix test; `CGO_ENABLED=0 go build` works on all three OSes.

### Phase 1 — Reference vertical slice (≈2–3 weeks)

`reference.add` (hash, probe, proxy), `shot_detect`, `keyframes`, `motion`, `palette`, FTS5 index +
`index/vec.Exact`, `search` with filters and RRF, contact-sheet output.

**Exit:** `newton ref add clip.mp4 && newton search "fast zoom, dark, under 600ms"` returns shots with
timestamps and citations; retrieval golden tests pass; **benchmark gate: vector search p95 ≤ 100 ms at
20k segments × 768 dims** on the dev machine. Already met by the exact adapter at 43 ms p95
*(measured)*; `vec0` was measured at 242 ms p95 and is therefore excluded from the default path
(ADR-003). The gate stays in the plan because a slower machine, a larger library or a bigger dimension
must re-earn it — the number to beat is the gate, not the spike result.

No LLM is used in this phase — deliberately, because the temporal model is the thing most likely to be
wrong.

### Phase 2 — Providers and observation enrichment (≈1–2 weeks)

`llm.Registry`, `openaicompat` + `anthropic` adapters (Google when a key exists), schema
validate/repair, cost accounting, BYOK/keyring, `vision_caption`, `speech` (HTTP ASR), embedding
providers.

**Exit:** captions and transcripts land as versioned observations; `--max-cost` aborts before
overspending; a capability mismatch fails at planning time; keys never appear in logs (tested).

### Phase 3 — Motion model and composition (≈3 weeks)

Primitives, `SceneGraph`, `FramePlan`, canvas `raster` backend (Chrome wired as the second
implementation of the same contract tests), `compose.validate`, recipe schema, the deterministic
**recipe miner**, recipe preview, text layout and easing.

**Precondition (U1):** the typography comparison has been re-run with the bundled display faces (IBM
Plex, Inter) before this phase commits a default, because the spike's text delta was measured on Go
Regular/Bold, which is a UI face. If the gap survives real display faces, Chrome becomes the default
for title-heavy projects; the `FramePlan` boundary means that is a config decision, not a rewrite.

**Exit:** a recipe extracted from a reference renders a 2-second clip whose frame hashes are identical
across two processes *on every CI platform*; a contact sheet of 12 recipes is inspectable in the
TUI/CLI; invalid recipes are rejected with findings rather than crashing the renderer.

### Phase 4 — Direction, storyboard, production (≈3 weeks)

Brief intake, facts table, direction proposals, storyboard generation, validators, approval gate,
full render, manifest, `produce` orchestration.

**Exit:** `newton produce` takes a brief plus two references to a 30-second 1080p launch video with a
human approval between storyboard and render; re-render of one changed beat takes < 20 s.

### Phase 5 — Evaluation, refinement, MCP, TUI (≈2–3 weeks)

L0/L1 checks, L2 critique, typed patches, bounded refinement loop, MCP server with the tool table,
TUI screens, `docs/agents/AGENTS.md`.

**Exit:** an external coding agent completes brief → approval → render → evaluate → one refinement
iteration entirely over MCP; L0/L1 gate blocks a broken render (wrong duration, contrast failure).

### Phase 6 — Hardening and library growth (ongoing)

Performance (frame parallelism, encode pipelining), packaging, export/import, recipe library curation,
additional primitives, hardening of the Chrome backend (raw-frame/screencast capture instead of a 273 ms
PNG screenshot), Studio UI only if a real need appears.

**Deliberately not built in Phases 0–5:** HTTP API, web UI, multi-user, cloud rendering, Lottie import,
3D, ANN index, plugin system. Each has a named seam (a port or an `iface` package) so it can be added
without redesign.

---

## 18. Risks and trade-offs

### 18.1 Principal risks

| Risk | Severity | Mitigation | Residual |
|---|---|---|---|
| Motion extraction is harder than expected; recipes from references are low quality | **High** | Deterministic miner + numeric fits before any model; validate with preview renders; ship 5 primitives that are definitely right before 18 | Recipe extraction may remain the weakest link; the system still works with authored recipes |
| The vector index is RAM-resident (61 MB / 20k × 768, ~1.5 GB at 500k) | Medium | `VectorIndex` port; `vec0` adapter for low-memory machines; U4 trigger at ~25 % of available RAM | Large libraries need an ANN or an external store, both unmeasured |
| Determinism breaks (fonts, float math, parallelism) | High | Golden hashes in CI, per-beat seeds, pinned font versions, no wall clock | Platform-specific raster differences may force per-OS baselines |
| Cheap models produce unusable direction | High | Choices over generations, one decision per call, deterministic fallbacks, validators | Output may be competent-but-generic without a strong `plan` model |
| Analysis cost/time | Medium | Proxy, stage cache, analysis levels, budget caps | Still minutes per reference |
| FFmpeg build variance | Medium | Capability probe, version pin, recorded build string, clear diagnostics | Exotic filters may be unavailable |
| Recipe DSL becomes a language project | Medium | Closed expression set; primitives are fixed; resist Turing-completeness | Some designer ideas need code, not data |
| Scope creep toward a full NLE | High | Non-goals in §1.2; storyboard is declarative and immutable-per-revision | Product pressure will test this |
| Approval gate becomes rubber-stamping | Medium | Diff view in TUI, hash binding, warnings require explicit acceptance | Human attention is the real limit |

### 18.2 Accepted trade-offs

1. **Local-first, single-writer.** No horizontal scale, no collaboration. Bought: reproducible renders,
   trivial install, no network in the creative loop.
2. **Symbolic extraction is expensive to build.** Bought: explainable, filterable retrieval and a path
   to recipes that pure embeddings do not have.
3. **Data DSL instead of code for motion.** Bought: safety, reviewability, model-generability. Cost:
   expressiveness ceiling.
4. **Multiple small FFmpeg invocations.** Bought: caching and per-stage evaluation. Cost: process
   overhead; mitigated by proxy renders and per-beat parallelism.
5. **One shared library DB.** Bought: compounding recipe/reference value. Cost: project portability
   needs an export feature.
6. **No provider SDKs.** Bought: small dependency surface and predictable behaviour. Cost: we maintain
   three thin clients and must track API changes ourselves.
7. **L2 evaluation is advisory.** Bought: no model can block a release and no flaky CI. Cost: a human
   still decides whether the video is good.

---

## 19. Unresolved decisions (need discussion)

Each item states the options, my current lean, and what evidence would settle it. These are the places
where the design is deliberately not locked.

**U1. Raster backend: canvas default, Chrome optional — *narrowed, not settled*.**
Measured on one shared 11-op 1080p scene: canvas 508 ms/frame (p95 586), Chrome 354 ms/frame (p95 392)
including a 273 ms PNG screenshot; both deterministic across separate processes. Geometry, SVG,
gradients, masks, transforms and alpha compositing agree within ±1–2 levels (MAE 0.24–0.60 per region);
text is the only material difference (MAE 47.6; Chrome 2.3 % narrower, 8 px higher, 6 % less ink).
Distribution: canvas 14.6 MB binary / 113 modules; Chrome 12.6 MB binary + a 493 MB installed runtime.
**Lean:** canvas is the default `Renderer`; Chrome is selected per project (`render.raster`), and
`newton doctor` verifies the browser path and version.
**Still open:** the test used Go Regular/Bold, which is not a display face, so the aesthetic conclusion
is provisional. Re-run the comparison with the bundled display faces (IBM Plex, Inter) before Phase 3
does any typography-sensitive work. If the gap stays visible, promote Chrome to default for title-heavy
projects. The renderer question is a *typography* question, not an architectural one — the interchange
survived.

**U2. Recipe DSL expressiveness.** Closed mini-expressions (§9.3) are safe but will hit cases
(conditional layout, text fitting loops). Options: add a `fit` primitive (lean), add conditionals
(risky), or allow a sandboxed expression language (reject). Needs a real storyboard that fails to
decide.

**U3. Video-native LLM vs frame sampling for `caption`/`critic`.** Gemini-class video input can see
motion directly, which is exactly what keyframe captioning misses. Lean: keep frame sampling as the
portable default, add a `video` mode as an opt-in observation source. Cost and provider lock-in are the
questions.

**U4. When (if ever) to add an ANN index or an external vector store.** *Sharpened by measurement.*
The default is an exact scan, so quality is not the question; memory is. Resident cost is ~61 MB per
20k × 768 embeddings (~1.5 GB at 500k). **Trigger:** revisit when a real library's matrix exceeds ~25 %
of available RAM, or when p95 query latency on that machine leaves the 100 ms budget — whichever comes
first, measured on the actual library. Options then: `vec0` (already measured, slower at 20k), a Go
HNSW behind `VectorIndex`, or Qdrant as a second runtime. `vec0` is explicitly *not* the answer at the
scale it was tested; an ANN at 500k is unmeasured and must not be assumed.

**U5. Default ASR.** Local whisper-server (private, no key, ~1–2 GB models, slower) vs hosted
(faster, better, costs money, sends audio off-machine). Lean: require explicit configuration; no
default that silently uploads audio.

**U6. Music and SFX sourcing.** The system needs audio, and licensing is the hard part. Options:
user-supplied only (safest), a bundled CC0 library, or a provider integration. This interacts with
`reference.rights` and must not be bolted on later.

**U7. FFmpeg distribution.** Require-installed (lean; `doctor` validates, LGPL/GPL ambiguity stays with
the user) vs bundle a pinned LGPL build (better onboarding, larger artefact, licence notices). Also
affects whether hardware encoders are guaranteed.

**U8. Approval granularity.** Whole-board approval (lean) vs per-beat approval vs tiered (structural
changes need approval, parameter nudges do not). The tiered model is already implied by §11.5; the open
question is whether the UI makes tiering visible enough to be trusted.

**U9. Interchange with existing motion tools.** Lottie import/export, SVG asset import, After Effects
export. Lean: SVG import for assets now; Lottie as an *export* target later (it is a rendering
destination, not a source of truth). 3D is explicitly out until 2D quality is proven.

**U10. Project portability.** `newton export` bundle format (SQLite subset + blobs + manifest) vs a
directory-of-JSON format. Matters for handoff and for backups; does not block Phase 1.

**U11. Multi-aspect output.** One storyboard rendered to 16:9, 9:16 and 1:1 requires layout reflow, not
cropping. Options: per-aspect beat overrides in the storyboard (lean) vs separate storyboards (simple,
duplicated) vs automatic reflow rules (expensive, fragile).

**U12. Evaluation thresholds.** "Contrast ≥ 4.5:1", "≤ 18 CPS", "motion density" are defensible but
arbitrary. They need calibration against 10–20 real videos before they gate anything; until then they
warn.

**U13. Window/desktop platform priority.** Windows is the current dev environment; macOS is the likely
design audience. Path handling, font rendering and FFmpeg availability differ. Lean: cross-platform
from day 1 with Windows CI as the gate, macOS verified manually.

**U14. Concurrency defaults.** One worker process with N goroutines is simple; a `--workers` flag that
spawns child processes isolates FFmpeg crashes but complicates cancellation. Lean: goroutines first,
process isolation only if FFmpeg crashes prove to be a real failure mode.

**U15. Whether the shared library DB is the right default for privacy.** Analyses of client references
sit in one file. If Newton is ever used on confidential material, per-project DBs (or encryption at
rest) become a requirement. Lean: single DB now, revisit before any external use.

---

## 20. Appendix

### 20.1 End-to-end transcript (target behaviour)

```
$ newton init headphones-launch --fps 30 --size 1920x1080
project headphones-launch created (prj_01JB…)

$ newton brief set brief.yaml
brief accepted: 32s, 16:9 + 9:16, 3 proof points, 2 references

$ newton ref add refs/airpods-film.mp4 refs/nike-grid.mp4 --level standard
job_01JB… queued (2 references)
  probe      ✔  ref_01JB…  24.0s  1920x1080  23.976
  shots      ✔  ref_01JB…  31 shots (18 cuts, 4 dissolves)
  motion     ✔  ref_01JB…  pan 41% · zoom 22% · static 31%
  palette    ✔  ref_01JB…  #0E0E10 · #F2EFE9 · accent #E4572E
  caption    ✔  ref_01JB…  31 captions
  index      ✔  1 284 documents
done in 3m12s

$ newton search "slow zoom on product, dark, 400-900ms" --k 5 --json
[{ "segment": "seg_01JB…", "ref": "ref_01JB…", "start_ms": 8420, "end_ms": 9100,
   "why": ["duration:680ms", "motion:zoom_in", "palette:dark"], "score": 0.031 }]

$ newton direct --proposals 2
direction A: "concrete / editorial"   (fits brief: 0.81)
direction B: "soft / human"           (fits brief: 0.74)
select: A

$ newton storyboard generate
storyboard sb_01JB… rev 1 — 11 beats, 32.0s
validate: ✔ 9 checks · ⚠ 2 warnings (motion density b7-b9, logo size b2)
approve? [y/N/diff] y
approved by human:local  (hash 4f2a…)

$ newton render --final
render rnd_01JB… queued
  b1–b11  ✔ 960 frames  00:41
  encode  ✔ 1920x1080 h264 crf18  00:22
out/headphones-launch/render-rnd_01JB.mp4

$ newton evaluate rnd_01JB… --layer L0,L1,L2
L0 ✔  duration 32.0s · fps 30 · audio sync +0ms · safe areas ok
L1 ⚠  b7 easing reaches target at frame 214 (intended 210)
L2 ⚠  b2 logo contrast 3.1:1 on dark plate (suggest: raise ink to #FFF)
findings: 2 warnings, 0 errors

$ newton refine rnd_01JB… --max-iterations 2
patch 1: b7.dur 400→408ms · b2.palette.ink #F4F1EA→#FFFFFF
re-render b2,b7 (2.4s) → render rnd_01JC…
evaluate: 0 errors, 1 warning (L2 "b9 focal point ambiguous")
stopped: no critical findings
```

### 20.2 `FramePlan` (what a renderer consumes)

```go
type FramePlan struct {
    Frame  domain.Frame
    Width  int
    Height int
    Bg     domain.RGBA
    Ops    []DrawOp
}

type DrawOp struct {
    Kind     OpKind        // group|rect|ellipse|path|text|image|blur|shadow
    Rect     domain.Rect
    Path     *domain.Path
    Fill     *domain.Paint
    Stroke   *Stroke
    Text     *TextRun      // resolved string, font ref, size, tracking, leading, align
    Image    *ImageRef     // blob ref + crop + filter
    Opacity  float64
    Blend    domain.BlendMode
    Clip     *domain.Path
    Children []DrawOp
}
```

Text is resolved to positioned glyph runs during `compose.evaluate` (using embedded font metrics), so
the raster backend never makes layout decisions. That is what makes text overflow detectable before
rendering, and what keeps two backends in agreement on *layout*. The spike confirmed the split: the
display list and its geometry agreed across engines, and the residual difference was purely glyph
rasterisation — which is the backend's job, not `compose`'s.

### 20.3 Glossary

| Term | Meaning |
|---|---|
| **Segment** | An interval of a reference with a kind (scene/shot/subshot) and editorial ordinal |
| **Observation** | Typed, confidenced, versioned evidence about a segment |
| **Primitive** | Atomic deterministic drawing/animation operation |
| **Recipe** | Named, parameterised composition of primitives with slots and provenance |
| **SceneGraph** | A recipe instantiated with concrete assets and token values, time-parameterised |
| **FramePlan** | Flattened display list for one frame; the renderer's input |
| **Storyboard** | Approved, ordered set of beats that constitutes the program |
| **Beat** | One narrative unit: intent, duration, recipe binding, visual, copy, audio |
| **Direction** | A proposal consisting of design tokens, references and motion character |
| **Manifest** | Record of every input, tool version and per-beat frame hash for a render |

---

**End of design (revision 2).** No production code was written, no dependency was added to a production
manifest, and no scaffolding was created; Azeru was not modified. The only executable artefacts are the
two throwaway spike modules under `spikes/`, which exist to test claims, not to become the product.

The next step this document supports is Phase 0 (§17). What the spikes changed: ADR-003 is now exact
search over authoritative BLOBs (§3), the render backend is canvas-by-default with Chrome as an optional
per-project `Renderer` (§11.1), and the Phase 1 gate measures *vector search*, not one implementation of
it. What they did not settle: the typography half of U1, any non-Windows determinism claim, and
anything resembling a real library or a real scene. Those are stated as limits in
`NEWTON_SPIKE_DECISIONS.md` §6 and tracked in §19.
