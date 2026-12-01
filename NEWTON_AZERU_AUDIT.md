# NEWTON — Azeru Architectural Audit

**Status:** Read-only audit. No Azeru or Newton source was modified.
**Azeru location:** `C:\Users\User\azeru` (clone at commit `d103077`, Go 1.25.6, module `azeru`)
**Method:** Full read of every Go source file, manifests, Docker/compose configuration and repo
documentation. Findings below are traced to file paths and line numbers. Nothing was compiled or
executed — `go build`/tests were deliberately not run (no dependency installation was authorized,
and the repository contains no test files to run). Conclusions about behaviour are from source
reading, not runtime observation.

---

## 0. Executive verdict

Azeru is **not** the "Enterprise Brain" platform its documentation describes. It is a
single-purpose PDF RAG demo: ~1,560 lines of Go (including a 58-line `go.mod`), 10 source files,
zero tests, and one 366-line HTTP handler that owns routing, orchestration, ingestion, retrieval,
prompt assembly and persistence. There is no provider abstraction, no job system, no migration
system, no observable concurrency control, and no multimodal anything.

Consequences for Newton:

- **There is no "LLM provider abstraction" to reuse.** `GroqClient` is a concrete struct with a
  hardcoded endpoint (`backend/internal/services/ai_service.go:87`). BYOK exists only as "pass the
  user's key into a new client per request" (`backend/internal/handlers/handler.go:209`). Newton's
  core requirement — *multiple LLM providers and coding agents* — is 100% new code.
- **The retrieval stack is worth mining as a pattern, not importing as a module.** The FTS5
  external-content table + trigger + `bm25()` ranking design (`backend/internal/database/db.go:52-86`)
  is genuinely good and directly applicable. The ChromaDB client is a thin, fragile HTTP wrapper
  that should not be a dependency of Newton's core.
- **Azeru has no video, image, audio, temporal, CLI, TUI or MCP capability**, and no architecture
  that anticipates them. Evaluated against Newton's feature list, roughly **80–85% of Newton is
  new subsystems**, not adaptation.

Practical reuse is therefore narrow and concrete: **the pure-Go SQLite/GORM choice, the FTS5
keyword-index pattern, the PDF chunker (with fixes), and the handler→service→store layering
discipline as a naming convention.** Everything else should be rebuilt against Newton's actual
shape.

---

## 1. What actually exists

### 1.1 Repository map

```
azeru/
├── README.md, architecture.md, CONTRIBUTING.md, TESTING_GUIDE.md, LICENSE.txt
├── docker-compose.yml          # chroma 0.5.20, ollama, backend, frontend
├── docker/                     # EMPTY DIRECTORY (0 bytes, tracked as a file)
├── azeru/                      # Next.js 15 frontend (app router) + committed dist/ build output
│   ├── app/{chat,documents,settings,upload}/page.tsx, app/css/*.module.css
│   └── lib/api.ts              # fetch wrapper, 3 functions
└── backend/
    ├── cmd/server/main.go                    82 LOC
    ├── internal/config/config.go             48 LOC
    ├── internal/database/db.go              140 LOC
    ├── internal/handlers/handler.go         366 LOC
    ├── internal/models/models.go             53 LOC
    ├── internal/services/ai_service.go      126 LOC
    ├── internal/services/chroma.go          316 LOC
    ├── internal/services/embedding_service.go 99 LOC
    ├── internal/services/pdf_processor.go   205 LOC
    └── internal/services/pdf_service.go      70 LOC
```

Facts that matter more than the structure:

- **Only 5 HTTP routes** (`backend/cmd/server/main.go:65-69`): upload, list documents, get
  document, delete document, chat. No streaming, no sessions, no auth.
- **No test files of any kind.** `find` for `*_test.go`, `*.test.ts`, `*.spec.ts` returns nothing.
  `TESTING_GUIDE.md` is a manual `curl` checklist, not an automated suite.
- **No migration system.** Schema is `db.AutoMigrate(...)` plus raw `db.Exec` DDL
  (`backend/internal/database/db.go:38,59-83`).
- **No `.env.example`** even though `backend/.gitignore` whitelists one
  (`!.env.example`); configuration surface is discoverable only by reading `config.go`.
- **`dist/` is committed** (Next.js build output), and `docker/` is an empty path tracked in git.
  Both indicate a repository maintained by snapshot rather than build discipline.
- **License mismatch:** `LICENSE.txt` is **Apache-2.0**, while `README.md` says MIT. Relevant to
  any code transfer — Apache-2.0 requires NOTICE/attribution preservation.

### 1.2 Documentation vs. implementation

| Claim in README/architecture.md | Reality in source |
|---|---|
| "Hybrid retrieval" / "supports both keyword and vector search" | **No hybrid.** Mutually exclusive: vector *or* FTS5 fallback (`handler.go:221-270`). Scores are never fused. |
| "Vector Search: ChromaDB" with metadata | Global single collection `enterprise_brain` (`chroma.go:33`); metadata round-trip uses unguarded `.(float64)` assertions (`chroma.go:254-255`) that panic if Chroma returns integers. |
| "Clean architecture principles" | Handler constructs its own clients (`handler.go:18-27`) and runs ingestion inline in a goroutine (`handler.go:86`). Services depend on models; models are GORM structs doubling as API DTOs. |
| "Page-aware chunks" | Page numbers are **destroyed in the pipeline**: `ChunkText` returns `[]string` only, and the caller hardcodes `PageNum: 0` (`handler.go:121`) despite `pdf_processor.go:96-143` computing real page numbers. |
| "Enterprise-ready", "scalable" | Single SQLite connection (`db.go:37`), unbounded goroutine per upload (`handler.go:86`), no backpressure, no retry, no durable queue. A restart leaves documents stuck in `processing` forever. |

---

## 2. Component-by-component audit

### 2.1 Go architecture and module boundaries — **weak, instructive**

Positive: the `cmd/` + `internal/{config,database,handlers,models,services}` split is conventional
and easy to read. `internal/` prevents accidental external import.

Negative, and disqualifying as a template for Newton:

- **`Handler` is a god object.** One struct holds config, DB, LLM, embeddings, vector store and PDF
  service (`handler.go:18-24`). Every capability Newton needs (scene analysis, recipe extraction,
  rendering, evaluation) would be a new field on this struct if the pattern were carried forward.
- **Orchestration lives in the transport layer.** `processPDF` (`handler.go:94-196`) is a 100-line
  pipeline procedure inside an HTTP handler file, including embedding generation, dual-write to
  SQLite and Chroma, and status transitions. Newton's pipelines need to run headless (CLI, MCP,
  scheduler), so orchestration must not be reachable only through `*gin.Context`.
- **No interfaces anywhere.** Constructors return concrete pointers (`services.NewChromaClient`,
  `services.NewGroqClient`); `nil` is used as an optional-dependency signal and checked ad hoc
  (`handler.go:127`, `chroma.go:147`). This is the opposite of what Newton needs for
  provider-agnosticism and for testability without live services.
- **`missing` dependency direction:** storage knows about `config` (`db.go:6`), services are
  imported by handlers, and there is no domain layer at all. Domain logic (chunking policy, status
  machine) is spread across handler and services.

Verdict: keep the *shape* (`cmd` thin, `internal` private, one package per concern), reject the
*content* (god handler, no ports, orchestration in transport).

### 2.2 LLM provider abstraction and BYOK — **does not exist**

`GroqClient` (`ai_service.go:10-18`) is an OpenAI-compatible payload builder with:

- a hardcoded base URL `https://api.groq.com/openai/v1/chat/completions` (`ai_service.go:87`);
- a single-prompt, single-message call — no system/user separation, no history, no tool calling,
  no JSON/structured-output mode, no streaming, no token accounting, no retry/backoff, no
  rate-limit handling (`ai_service.go:53-125`);
- a 30s fixed `http.Client` timeout, no `context.Context` propagation from the request;
- prompt construction embedded in the client (`ai_service.go:59-68`), so retrieval policy is
  welded to the transport.

BYOK is request-scoped only: `NewGroqClient(req.APIKey, h.config.GroqModel)`
(`handler.go:209`). Keys are never persisted, never validated before use, never redacted from logs
(logging logs the question, not the key — acceptable — but there is no key-handling policy at all).

Model defaulting is inconsistent: `config.go:30` defaults to `llama3-70b-8192`, while
`ai_service.go:19` defaults to `meta-llama/llama-4-scout-17b-16e-instruct`; because config always
supplies a value, the client default is dead code and the compose file
(`docker-compose.yml:56`) sets a third value.

**Newton impact:** a real provider port is required from day one (chat + structured output + tools
+ vision). Treat the Groq payload shape as evidence that most providers speak OpenAI-compatible
JSON, and build a `Provider` interface with an OpenAI-compatible adapter as one implementation —
not as the architecture.

### 2.3 Hybrid retrieval — **absent**; the individual halves are salvageable

There is no hybrid retrieval. `Chat` (`handler.go:197-299`) tries Chroma, and on *any* failure or
empty result falls back to FTS5. The two result sets are never merged, scored, or reranked, and the
response's `search_method` field is the only record of which path ran.

Keyword half — the best code in the repository:

- External-content FTS5 table with `content='chunks'`, `content_rowid='id'`, plus
  `ai`/`ad`/`au` sync triggers (`db.go:63-84`).
- Query sanitisation that strips FTS operators and quotes each token, with a `LIKE` fallback when sanitisation yields nothing (`db.go:88-113`). This is a correct defence against FTS5 syntax
  injection and a real production concern.

Defects in the same file:

- All three `db.Exec` DDL calls ignore their error (`db.go:63-84`); a failed trigger creation yields
  a silently non-updating index.
- **Soft-delete breaks the index.** `Chunk` has `gorm.DeletedAt` (`models.go:34`). GORM implements
  `Delete` as `UPDATE ... SET deleted_at`, which fires `chunks_au` and leaves the row in FTS; the
  search SQL is `Raw` with a manual `JOIN ... ON c.id = fts.rowid` (`db.go:132-136`) and therefore
  bypasses GORM's soft-delete scope. Deleted documents keep surfacing in search. Nothing in the
  codebase tests this.

Vector half: see §2.4.

### 2.4 ChromaDB integration — **replace; keep only as a reference for the v2 REST shape**

`chroma.go` is a hand-rolled REST client against Chroma's v2 API with tenant/database path
hardcoded to `default_tenant`/`default_database` (`chroma.go:71,117,189,224,280`). Problems:

- **Single global collection** named `enterprise_brain` (`chroma.go:33`). No per-project/workspace
  isolation — unusable for Newton, where references, recipes and evaluation corpora must be
  separable and independently rebuildable.
- **Unchecked type assertions on metadata** (`chroma.go:254-255`). Chroma serialises stored
  integers as JSON integers; `meta["document_id"].(float64)` will panic on a Go type assertion
  mismatch, taking down the request. Also assumes `Metadatas[0][i]` aligns with
  `Documents[0][i]` and is non-nil.
- **No `where` filters, no `where_document`, no `include` control, no pagination** on `query`
  (`chroma.go:209-261`). Newton's retrieval is filter-first (time range, shot, modality, project),
  which this client cannot express.
- **No collection delete/recreate, no count, no bulk upsert idempotency.** `add` is used
  (`chroma.go:189`), so re-ingesting the same chunk ID fails rather than upserting; there is no
  reindex path.
- **`IsHealthy()` performs a network round-trip on every operation** (called at the top of
  `StoreChunks`, `Search`, `DeleteChunksByDocumentID` — `chroma.go:160,210,264`) — doubling request latency and adding a
  second failure mode.
- Error handling is inconsistent: `initialize()` returns `nil` client on failure and callers treat
  `nil` as "disabled" (`main.go:38-45`), so a misconfigured Chroma URL degrades silently to keyword
  search. This is the single biggest observability gap in the system.

**Newton impact:** an external Chroma service is the wrong default for a single-binary, local-first
motion-design tool: it adds a Python-or-container runtime dependency, has no interval/range
filtering, no native hybrid fusion, and no transactional coupling to the SQLite system of record.
Keep a `VectorStore` port so Chroma *can* be an adapter, but do not inherit it as the substrate.

### 2.5 SQLite / GORM persistence — **reuse the driver decision; rewrite the schema discipline**

Genuinely good decision: `github.com/glebarez/sqlite` (`db.go:13`, `go.mod:9`) is a **pure-Go,
CGO-free** SQLite driver. For Newton this is a real distribution win — a single static binary with
no toolchain requirements.

Contradiction to fix: `backend/Dockerfile:17` builds with `CGO_ENABLED=1` and installs `gcc
musl-dev`, which is unnecessary with `glebarez/sqlite` and blocks static/cross builds. Newton should
build `CGO_ENABLED=0`.

Other persistence issues:

- `SetMaxOpenConns(1)` (`db.go:37`) is a blunt fix. It serialises the entire process on one
  connection while allowing unbounded concurrent goroutines to queue on it — the worst of both
  worlds. Correct approach: `SetMaxOpenConns(1)` **plus** `WAL` + `busy_timeout`, or a dedicated
  writer goroutine with a read pool.
- `Embedding []byte` stores the full float32 vector JSON in SQLite (`models.go:38-39`,
  `handler.go:140`) *and* in Chroma — dual-write with no reconciliation, no checksum, no rebuild
  path. For Newton, embeddings must live in exactly one place with a version stamp (model, dim,
  revision) so re-embedding is a migration, not a mystery.
- GORM models double as HTTP DTOs (`json:` tags on persistence structs, `models.go:10-53`), leaking
  `deleted_at`, blob columns and internal status strings to the client.
- Document status vocabulary is inconsistent: `models.go:22` documents `processing|completed|failed`
  but the code writes `processing|failed|indexed` (`handler.go:106,172,191`). No state machine, no
  timestamps for stage transitions, no way to resume.
- No indexes beyond `DeletedAt` and the FTS index; `DocumentID` lookups on `chunks` are unindexed.

### 2.6 Context assembly and retrieval orchestration — **replace**

`buildContext` (`handler.go:302-307`) is nine lines: `context += fmt.Sprintf(...)` over up to 5
chunks. Issues:

- **Quadratic string concatenation** in a loop — negligible at 5 chunks, unacceptable once Newton
  assembles storyboards and multi-reference context.
- **No token budget.** Nothing counts tokens; a long chunk can blow the model window. No
  truncation policy, no per-source cap.
- **No citation model.** The prompt asks the model to "cite which source number you used"
  (`ai_service.go:63`) but chunk identity is not returned consistently: vector results are converted
  to `models.Chunk` without an ID (`handler.go:236-242`), so citations cannot be resolved back to a
  source document deterministically.
- **No deduplication, no diversity, no ordering policy** (relevance vs. chronological vs. narrative
  order matters enormously for motion-design references).
- Retrieval orchestration is inline in the handler and interleaved with logging, so it cannot be
  reused by a CLI or MCP tool.

### 2.7 Document ingestion and processing — **adapt the chunker with fixes; rebuild the pipeline**

`pdf_processor.go` is competent for what it does: sentence-boundary chunking with rune-based
overlap (`pdf_processor.go:96-195`), whitespace normalisation, per-page extraction via
`github.com/ledongthuc/pdf`.

Weaknesses:

- **Page metadata is computed then thrown away** (`pdf_service.go:44-70` returns `[]string`),
  causing `PageNum: 0` everywhere (`handler.go:121`). Any page-level citation in Newton would be
  wrong. This is a two-line fix that reveals the cost of losing structured chunk types.
- **Sentence splitting is incorrect for the general case**: `splitIntoSentences` indexes `text` by
  byte offset while ranging over runes (`pdf_processor.go:170-181`), so `text[i+1]` after a
  non-ASCII character inspects the wrong byte. Also no abbreviation/decimal handling.
- The `+=` chunk counter dereference expression `*chunkIndex++` (`pdf_processor.go:112,129,151`)
  is parsed as `(*chunkIndex)++`; it works but is needlessly obscure.
- **No OCR path and no layout awareness.** Scanned PDFs fail (`handler.go:104-108`), and there are no
  coordinates, tables or reading-order guarantees. Newton needs coordinates for slide/overlay
  extraction from design references.
- **No content-addressed storage.** Uploads are written to `./uploads/<id>_<filename>`
  (`handler.go:73`) inside the process CWD, with no size limit, no MIME sniffing (only the client-supplied part header is checked, `handler.go:48-51`), and no cleanup on failure.
- **Ingestion is a fire-and-forget goroutine** (`handler.go:86`): no queue, no concurrency limit, no
  retry, no idempotency, no resumability, no progress reporting.

### 2.8 Configuration and environment management — **refactor**

`config.go` is a flat struct filled by `getEnv` with defaults, after a best-effort
`godotenv.Load()` whose error is discarded (`config.go:22`). Missing:

- validation (a bad `SERVER_PORT` only fails at `router.Run`);
- typed durations/sizes;
- nested or per-provider configuration (Newton needs N providers, N keys, per-agent overrides);
- precedence rules (flag > env > file > default) — Newton is CLI-first and needs this exactly;
- secrets handling (no redaction helpers, no keyring/file permissions story);
- `LicenseKey` is declared and never used (`config.go:18,33`) — dead configuration is a smell.

### 2.9 Error handling, logging, testing conventions — **build from scratch**

- **Errors:** `fmt.Errorf("...: %w")` appears in services (good), but handlers collapse everything
  into `c.JSON(500, {"error": "Failed to ..."})` (`handler.go:76,84,169,174`) and concatenate raw
  `err.Error()` into client responses (`handler.go:262,286`), leaking internals. No sentinel errors,
  no error taxonomy, no `errors.Is/As` usage anywhere.
- **Logging:** `log.Printf`/`fmt.Printf` only. No levels, no component tags, no request IDs, no
  structured fields, no correlation between the async goroutine's logs and the originating request.
  Chroma initialisation logs via `fmt.Printf` (`chroma.go:29,44,47`), bypassing the logger entirely.
- **Linting/format hygiene:** the repo generally `gofmt`s, but `backend/internal/services/pdf_processor.go`
  uses mixed receiver/value styles and there is no `golangci-lint` config, no CI workflow (no
  `.github/`), and no `go vet` gate.
- **Testing:** zero tests. No test doubles, no fixture strategy, no in-memory SQLite harness, no
  contract tests against Chroma/Ollama. The single most valuable thing Azeru teaches Newton is
  negative: *an untested RAG pipeline produces exactly the class of bugs found in §2.3–2.5.*

### 2.10 Frontend — **not reusable for Newton's interfaces**

Next.js 15 app-router pages with CSS modules and a 3-function `fetch` wrapper
(`azeru/lib/api.ts`). Newton's primary surfaces are **CLI, TUI and MCP**, with approval checkpoints
and video preview — a document-CRUD web UI has almost no overlap. The only transferable value is a
future "Newton Studio" review surface, and even that should be designed against storyboards and
timelines, not documents.

---

## 3. Reuse / refactor / replace / build matrix

Legend: **Adopt** = copy essentially as-is · **Adapt** = port with targeted fixes ·
**Rewrite** = same responsibility, new implementation · **Build** = no Azeru counterpart.

| # | Azeru asset (path) | Verdict | Rationale / what changes |
|---|---|---|---|
| 1 | Pure-Go SQLite driver choice `glebarez/sqlite` (`db.go:13`) | **Adopt** | CGO-free single binary; drop the CGO Docker build. |
| 2 | FTS5 external-content + triggers + `bm25()` (`db.go:52-86`) | **Adapt** | Keep design; add error checks, WAL, rebuild command, and make it a first-class `SearchIndex` with its own package. Fix soft-delete/`Raw`-join staleness. |
| 3 | FTS query sanitiser (`db.go:88-113`) | **Adopt** | Correct, small, security-relevant. Extend for phrase/prefix queries. |
| 4 | GORM models as schema (`models.go`) | **Rewrite** | Split domain types from persistence rows; add migrations; add embedding version columns; index FKs. |
| 5 | `ChromaClient` REST wrapper (`chroma.go`) | **Rewrite** | Keep as an optional adapter behind a port; per-project collections, `where` filters, upsert, typed metadata decoding, no per-call health ping, no `nil`-as-disabled. |
| 6 | Ollama embedding client (`embedding_service.go`) | **Rewrite** | Sequential batch loop is unusable at video scale; needs concurrency, provider parity with chat, dimension/version stamping, image+text+audio modalities. |
| 7 | `GroqClient` / BYOK (`ai_service.go`, `handler.go:209`) | **Rewrite** | Concrete, hardcoded, single-turn. Newton needs a `Provider` port: chat, structured output, tools, vision, streaming, retry, token accounting, per-agent key resolution. |
| 8 | PDF text extraction + sentence chunker (`pdf_processor.go`) | **Adapt** | Reusable for *text* references; fix rune/byte split bug, retain page/bbox, add size caps and OCR hook. Not the chunking unit Newton needs for video. |
| 9 | `PDFService` wrapper (`pdf_service.go`) | **Rewrite** | Exists only to re-open files and mutate shared processor config (data race if concurrent). Replace with stateless `Extractor` + explicit options. |
| 10 | Context assembly (`handler.go:302-307`) | **Build** | Token-budgeted, citation-resolved, diversity-aware assembler; no counterpart worth keeping. |
| 11 | Async ingestion (`handler.go:86`) | **Build** | Durable job queue with stages, retries, resume, progress events. |
| 12 | HTTP layer + routes (`main.go`, `handler.go`) | **Rewrite** | Gin is fine as an *optional* transport; Newton's `mcp`/`cli`/`tui` must call the same application services directly, not via HTTP. |
| 13 | Config loader (`config.go`) | **Adapt** | Keep `getEnv`+godotenv shape; add flags, validation, provider registry, secret redaction. |
| 14 | Package layout `cmd/` + `internal/{config,models}` | **Adapt** | Keep the discipline; delete `handlers`/`services` as catch-alls. |
| 15 | Next.js frontend (`azeru/app`, `azeru/lib`) | **Replace later** | Defer; a future Studio UI is a different product surface. |
| 16 | Docker/compose (`docker-compose.yml`) | **Rewrite** | Newton's default is a local binary; compose becomes an optional dev profile with FFmpeg preinstalled. |
| 17 | Docs (`architecture.md`, `TESTING_GUIDE.md`) | **Do not carry** | They describe intent, not behaviour, and would seed false assumptions. |
| 18 | Tests | **Build** | None exist. |
| 19 | Video/audio/temporal/motion/recipe/render/eval/MCP/TUI | **Build** | Zero Azeru coverage. |

**Quantified:** of 19 audited assets, 2 adopt as-is, 4 adapt, 8 rewrite, 4 build from scratch, 1
(docs) is not carried. **12 of Newton's 14 stated capabilities have no Azeru starting point at all** —
only "searchable knowledge" and "multiple LLM providers" have partial, text-only precursors.
Estimate code-level reuse at **≤15%**.

---

## 4. Recommended Newton architecture

Principles, each a direct response to an Azeru failure:

1. **Ports at every external boundary** (LLM, embeddings, vector index, FFmpeg, filesystem,
   renderer). No concrete client may be constructed inside a handler or pipeline stage.
2. **Application services own orchestration; transports are thin.** `cli`, `tui`, `mcp` and
   (optional) `httpapi` are adapters over the same `*app.Service` methods. No `*gin.Context` may
   appear below the transport package.
3. **Pipelines are data, not control flow.** Declarative stages with typed inputs/outputs, durable
   state, resumable checkpoints and explicit approval gates.
4. **Everything is content-addressed and reproducible.** Every artifact (source video hash, frame
   hash, embedding revision, render manifest) is addressable; re-running a stage with the same
   inputs and seed yields the same output. This is a hard requirement for "visual evaluation and
   iterative refinement".
5. **SQLite is the system of record; indexes are derived and rebuildable.** FTS5 and any vector
   index can be dropped and reconstructed from the DB + artifacts.
6. **Local-first, single binary, CGO-free.** External services (Chroma, Ollama) are optional
   adapters only.

### 4.1 Layer view

```
        ┌───────────── adapters (thin) ─────────────┐
        │  cli      tui      mcp      httpapi(opt)   │
        └───────────────────┬───────────────────────┘
                            │ calls
        ┌───────────────────▼───────────────────────┐
        │ application services (use cases)          │
        │ ingest · analyze · index · retrieve ·     │
        │ direct · storyboard · render · evaluate   │
        └───────────────────┬───────────────────────┘
                            │ depends on ports only
   ┌────────────┬───────────┼───────────┬──────────────┐
   │ llm.Provider│ embed.   │ vector.   │ media.Tool   │
   │            │ Embedder │ Index     │ (ffmpeg)     │
   └────────────┴───────────┴───────────┴──────────────┘
                            │
        ┌───────────────────▼───────────────────────┐
        │ domain (pure): Reference, Shot, Scene,    │
        │ MotionRecipe, Storyboard, RenderSpec,     │
        │ Evaluation, TimeRange, Asset              │
        └───────────────────┬───────────────────────┘
                            │ persisted by
        ┌───────────────────▼───────────────────────┐
        │ store: sqlite (system of record) +         │
        │ derived: fts5, vector index                │
        └───────────────────────────────────────────┘
```

### 4.2 Proposed Go package / module boundaries

Single module `newton` unless a public SDK is needed later.

```
cmd/
  newton/                   # cobra (or urfave/cli) root; subcommands only wire flags→app
  newton-mcp/               # stdio MCP server; thin wrapper over app.Service

internal/
  core/                     # PURE domain: no imports beyond stdlib
    reference/              # Reference, SourceMedia, hash, provenance
    timeline/               # TimeRange, Timecode, Interval algebra, ordering
    shot/                   # Shot, Scene, Keyframe, Transition
    motion/                 # MotionPrimitive, MotionRecipe, Easing, ParameterSpec
    story/                  # Storyboard, Beat, Approval, CreativeBrief
    render/                 # RenderSpec, RenderManifest, RenderResult
    evaluation/             # Evaluation, Criterion, Score, Finding
  ports/                    # interfaces only: LLMProvider, Embedder, VectorIndex,
                            # SearchIndex, MediaTool, FrameExtractor, Transcriber,
                            # BlobStore, Clock, Renderer, Evaluator
  app/                      # use cases; one file per capability, all take ctx
    ingest.go  analyze.go  retrieve.go  recipe.go  direct.go
    storyboard.go  produce.go  evaluate.go
  pipeline/                 # stage graph, checkpoints, resume, fan-out/fan-in,
                            # progress events, artifact lineage
  llm/                      # registry + resolution (provider, model, key, agent override)
    openai/  anthropic/  google/  ollama/  compat/   # one adapter per family
  embed/                    # text, image, audio, video-clip embedders + batching + cache
  media/
    ffmpeg/                 # argv builders (no shell), progress parsing, capability probe
    ffprobe/                # typed MediaInfo
    frames/                 # scene-detect, keyframe select, thumbnails, sprite sheets
    audio/                  # decode to PCM, VAD, beat/onset, loudness
  store/
    sqlite/                 # open/migrate/WAL/tx helpers, repositories
    fts/                    # FTS5 index (the adapted Azeru pattern)
    vector/                 # embedded index (e.g. sqlite-vec / usearch) behind port
    blob/                   # content-addressed artifact store on disk
  knowledge/                # retrieval: query planning, hybrid fusion, rerank, assembly
  render/                   # procedural primitives → frame sequences → ffmpeg encode
  eval/                     # visual diff, perceptual metrics, LLM critique harness
  agents/                   # coding-agent adapters (prompt contracts, sandbox exec)
  config/                   # layered config: flags > env > file > defaults, validated
  jobs/                     # durable queue, worker pool, leases, retries
  obs/                      # slog handlers, request/stage IDs, redaction, tracing hooks
  ui/
    tui/                    # bubbletea-style; approval checkpoints
    mcp/                    # tool schema definitions, resource mapping, progress notifications
```

Rules to enforce mechanically (`depguard`/`go vet` custom analyzer):

- `core` imports **nothing** from `internal` except `core`.
- `ports` imports only `core`.
- `app` imports `core`, `ports`, `store`, `knowledge`, `pipeline`; never `ui`/`cli`.
- `llm`, `embed`, `media`, `store/*` implement `ports`; they never import `app`.
- No package may import `cmd`.

Why not Azeru's `services` package: it would immediately become the God package — the destination
for every new capability. Named domains prevent that structurally.

---

## 5. Multimodal and temporal retrieval architecture

Azeru has nothing here, and its vector-first framing is the wrong starting point for video.

### 5.1 Three representations, not one

1. **Symbolic / structured (primary).** Per shot: duration, cut type, camera motion (pan/tilt/zoom/
   dolly, estimated), subject motion energy, dominant palette, text overlays, audio events, beat
   alignment. These are cheap, exact, filterable, explainable — and they are what motion recipes are
   actually derived from. Azeru has no analogue; build it first.
2. **Dense embeddings (secondary).** Per modality, never mixed in one space:
   text (captions, transcript, design notes), keyframe image, optional clip/video embedding.
   Each with an explicit `model`, `dim`, `revision` stamp.
3. **Lexical (tertiary).** FTS5 over transcripts, captions, recipe names, tags — the adapted Azeru
   pattern, which is why it is worth keeping.

### 5.2 Temporal data model

Store intervals, not timestamps:

```
reference(id, source_hash, duration_ms, fps, ...)
segment(id, reference_id, parent_id, kind, start_ms, end_ms, ordinal)   -- scene/shot/subshot
observation(id, segment_id, kind, payload_json, confidence, extractor_version)
embedding(id, owner_kind, owner_id, modality, model, dim, revision, vector_ref)
```

Rules:

- All intervals are half-open `[start_ms, end_ms)`; `ordinal` preserves editorial order independent
  of time so non-linear references (montages, split screens) remain queryable.
- **Retrieval unit is the segment, context unit is its neighbourhood.** Return the matching shot plus
  ±1 adjacent shots (window expansion) and the parent scene — this is what makes motion analysis
  legible, and it requires interval queries that Chroma-style stores cannot express.
- **Filters before vectors.** Time-range, reference, modality, extractor version and confidence are
  SQL `WHERE` clauses; only the surviving candidates are ranked. This keeps vector recall cheap and
  results explainable.
- **Hybrid fusion:** rank lists from FTS5 (`bm25`) and vector (cosine) merged with Reciprocal Rank
  Fusion, then an optional cross-encoder or LLM rerank stage. Azeru never fuses; Newton must.
- **Versioned re-indexing:** `extractor_version`/`revision` on every observation and embedding means
  upgrading a model is an offline rebuild of one column family, not a data-loss event.

### 5.3 Vector index choice

- **Default:** embedded, in-process, persisted alongside SQLite (e.g. `sqlite-vec`, or an embedded
  HNSW/USEARCH index with an on-disk file). Rationale: single binary, no extra runtime, transactional
  rebuild from the system of record.
- **Port shape:** `VectorIndex` with `Upsert`, `Delete`, `Query(ctx, vec, filter, k)`, `Rebuild`,
  `Stats`. Filters must be part of the port contract, which is precisely the gap in Azeru's client.
- **Do not adopt Chroma as the substrate** (see §2.4). If an operator already runs it, provide a
  `chroma` adapter that satisfies the same port; the application must not know.

### 5.4 Multimodal ingestion pipeline (stages, all resumable)

```
probe → normalize(proxy) → scene_detect → shot_split → keyframes
      → [vision: caption/composition/palette] ─┐
      → [transcript + diarization + audio events] ─┼→ observations
      → [motion estimation: optical flow / camera] ─┘
      → embed(text) / embed(image)  → index(fts, vector) → ready
```

Each stage: content-addressed inputs/outputs, idempotent, independently re-runnable, with
`extractor_version` recorded. Approval checkpoints sit *between* knowledge extraction and
storyboard generation (see §7).

---

## 6. FFmpeg and video-tooling integration strategy

Non-negotiables, learned from Azeru's ad-hoc process handling (`handler.go:92`, no context, no
limits):

1. **One adapter package (`internal/media/ffmpeg`), no `exec` outside it.** Domain and application
   code must never see `os/exec`.
2. **Argv slices, never shell strings.** `exec.CommandContext(ctx, "ffmpeg", args...)`. No `sh -c`.
   Filenames with quotes/unicode are then safe by construction.
3. **Probe, don't assume.** `ffprobe -v error -print_format json -show_format -show_streams`, decoded
   into typed structs; record codec, pix_fmt, fps as a rational, rotation, HDR metadata, channel
   layout, start_time. Deterministic frame indices require `-vsync 0` and explicit `-ss`/`-t`
   placement before `-i`.
4. **Capability probe at startup.** Enumerate `-filters`, `-encoders`, hardware accel
   (`h264_nvenc`, `h264_videotoolbox`, `h264_qsv`), and FFmpeg major version; fail with a clear
   diagnostic rather than at render time. Pin a minimum version (≥ 6.0) and record the exact build
   string in the render manifest for reproducibility.
5. **Progress and cancellation.** Use `-progress pipe:1 -nostats`, parse `out_time_us`/`frame`, emit
   typed progress events to TUI/MCP; `ctx` cancellation must kill the process and clean partial
   outputs (temp file + atomic rename).
6. **Structure the pipeline around small, single-purpose invocations** (decode → frames;
   frames → encode; mux audio) rather than one giant `filter_complex`. Easier to cache, retry, and
   evaluate per stage. Reserve `filter_complex` for simple compositing (overlay, concat) — not for
   creative composition.
7. **Frames are the interchange format for procedural animation.** Newton's motion primitives should
   render to an image sequence (PNG/EXR, deterministic names, pinned timebase) that FFmpeg encodes.
   Do **not** try to express motion design in filter graphs; that path is unmaintainable and loses
   the ability to visually evaluate intermediate frames.
8. **Deterministic timing.** Fixed `-r` and `-time_base`, integer frame indices as the source of
   truth, never float seconds. Azeru's `PageNum: 0` bug is the cautionary analogue: losing the
   structural coordinate destroys citation, and for video it destroys frame-accurate evaluation.
9. **Audio path.** Decode to 16 kHz mono PCM/WAV for ASR, keep original for mux; compute loudness
   (`ebur128`) and onsets/beats as timeline observations.
10. **Evaluation loop.** Because every stage emits artifacts, "visual evaluation and iterative
    refinement" = re-render one stage, diff frames (SSIM/perceptual hash), score against the
    approved storyboard, and feed findings back as structured critique — not a human eyeballing a
    video.

---

## 7. Migration strategy (avoiding the rewrite trap)

Azeru cannot be "migrated" into Newton in the usual sense — there is no shared domain and almost no
shared code. What must be avoided is a multi-month foundation phase with nothing runnable. Sequence:

**Phase 0 — Freeze and extract (days).**
Keep Azeru untouched and runnable. Create Newton's `core`, `ports`, `config`, `store/sqlite`,
`store/fts` by porting exactly four artifacts: FTS5 DDL + triggers (with error checks and a
`Rebuild` entry point), the query sanitiser, the SQLite open/migrate helper (WAL + busy timeout), and
the sentence chunker (page/bbox preserved). Add a NOTICE for Apache-2.0 attribution. Result: a
tested, embeddable knowledge index with no video work yet.

**Phase 1 — Vertical slice (1–2 weeks).**
One command end-to-end: `newton ingest <video>` → probe → shots → keyframes → observations → FTS +
vector → `newton search "fast whip pan transition"` returns shot + neighbours with citations. No LLM
required for this slice. This proves the temporal model, the store, and the FFmpeg adapter before any
generative surface exists.

**Phase 2 — Ports and providers.**
Introduce `LLMProvider` with two adapters (one OpenAI-compatible, one local/Ollama) and a registry
with per-agent/per-project key resolution. Re-implement Azeru's *behaviour* (retrieve → assemble →
answer) as `app.Retrieve` + `knowledge.Assemble` with token budgets and resolvable citations. Azeru
is now fully superseded for text, and the supersession is tested side by side.

**Phase 3 — Recipes and direction.**
Symbolic observation → `MotionRecipe` extraction (structured output with schema validation and
repair). Creative direction as a planner over recipes, with explicit constraints. This is where
Azeru's "RAG" shape genuinely ends: the output is not prose but a typed plan.

**Phase 4 — Storyboard, checkpoints, production.**
Declarative storyboard with approval gates persisted as domain objects (`story.Approval`), then
render through the FFmpeg adapter using procedural primitives.

**Phase 5 — Surfaces and evaluation.**
Expose `app` through `cli`, `tui` (approvals, progress), `mcp` (tools/resources). Add the evaluation
harness. Only then consider a web Studio UI.

**Anti-patterns to avoid:** porting `Handler`; porting `ChromaClient` before the vector port exists;
introducing an HTTP server as the primary interface (Newton's surfaces are local); keeping dual-write
embedding storage; adopting Gin before an MCP/CLI contract is settled.

---

## 8. Risks, dependencies and trade-offs

### 8.1 Technical risks

| Risk | Severity | Mitigation |
|---|---|---|
| **Video analysis cost/time dwarfs PDF ingestion.** A 3-minute 4K clip at 1 fps plus scene detection, vision captioning, ASR and optical flow is orders of magnitude more work than Azeru's entire corpus. | High | Stage-level caching keyed by content hash; proxy media (720p) for analysis; sample keyframes, not every frame; batch/cancel; resumable stages. |
| **Embedding model churn.** Dimensions and semantics change; Azeru already has a latent dimension-mismatch class of bug (`TESTING_GUIDE.md` documents a 422). | High | Version stamps on every embedding; rebuildable index; store raw inputs for re-embedding; never dual-write vectors. |
| **Determinism vs. LLM nondeterminism.** "Iterative refinement" and render reproducibility conflict with model outputs. | High | Separate deterministic artifacts (frames, EDL, render manifest) from advisory ones (critique); pin temperature/seed; store model+prompt hash with every generated plan. |
| **FFmpeg build variance across platforms.** Same command, different filters/encoders. | Medium | Startup capability probe, minimum version, recorded build string, explicit failure messages. |
| **SQLite write contention** under parallel analysis workers (Azeru's `MaxOpenConns(1)` hints at this). | Medium | WAL, single writer goroutine or `busy_timeout`, short transactions, blobs outside the DB. |
| **Vision-model cost/accuracy for motion semantics.** Camera motion from captions is unreliable. | Medium | Treat vision output as one signal; derive motion from optical flow/camera estimation and fuse; confidence-scored observations. |
| **Agent-agnostic integration drift.** Every coding agent has different tool/IO semantics. | Medium | Define Newton's own capability contract; adapters per agent; MCP as the canonical machine interface. |

### 8.2 Dependency posture

- **Keep:** `glebarez/sqlite` + GORM (or `database/sql` if GORM proves too magic for migrations —
  a legitimate alternative now that schema discipline matters), FTS5 (in-tree SQLite feature),
  `ledongthuc/pdf` only if PDF references remain in scope.
- **Reconsider:** `gin` (transport only; `net/http` + `chi` is enough and removes a dependency tree),
  `github.com/ollama/ollama/api` (pulls a large module for two endpoints — a small HTTP client is
  preferable, as `chroma.go` inadvertently demonstrates).
- **Add (evaluate, don't presume):** a CLI framework, a TUI framework, an MCP SDK, an FFmpeg wrapper
  or raw `os/exec` (raw is likely better here for control), an embedded vector index, a structured
  logger (`log/slog` is sufficient).
- **Do not add:** Chroma as a required service, a web framework for the primary UX, any CGO
  dependency.

### 8.3 Architectural trade-offs to accept explicitly

1. **Single binary vs. service topology.** Newton chooses local-first. Cost: no horizontal scale, no
   multi-user concurrency. Benefit: reproducible renders, trivial install, no network failure modes
   in creative loops. Accept, and keep ports so a server deployment remains possible.
2. **SQLite as system of record vs. Postgres.** Cost: weaker concurrent writes, manual FTS/vector
   plumbing. Benefit: rebuildable indexes, one-file projects, portability. Accept for v1; revisit if
   collaborative multi-user becomes a requirement.
3. **Symbolic-first retrieval vs. pure embeddings.** Cost: extractor engineering. Benefit:
   explainable, filterable, cheap, and directly convertible into motion recipes. Accept — this is the
   core differentiator over "chat with your video".
4. **Stage granularity vs. latency.** Many small FFmpeg invocations cost process overhead but buy
   caching and per-stage evaluation. Accept for offline production; add a fast path for previews.
5. **Rejecting Azeru's vector-first design** means discarding the "we already have RAG" narrative.
   Accept: the reusable 15% is real, and inheriting the rest would import the god-handler, the global
   Chroma collection, the silent-degradation pattern and a zero-test culture into the foundation.

---

## 9. Evidence index

| Claim | Evidence |
|---|---|
| 10 Go files, ~1.5k LOC, no tests | `find backend -name '*.go'`; `wc -l`; no `*_test.go` anywhere |
| Hardcoded Groq endpoint | `backend/internal/services/ai_service.go:87` |
| Per-request BYOK client | `backend/internal/handlers/handler.go:209` |
| God handler holding all clients | `backend/internal/handlers/handler.go:18-27` |
| Orchestration inside HTTP handler | `backend/internal/handlers/handler.go:92-196` |
| Unbounded goroutine ingestion | `backend/internal/handlers/handler.go:86` |
| Page metadata discarded (`PageNum: 0`) | `backend/internal/handlers/handler.go:121`; `pdf_service.go:44-70` |
| FTS5 external-content + triggers + bm25 | `backend/internal/database/db.go:52-86,132-136` |
| Ignored DDL errors | `backend/internal/database/db.go:63-84` |
| Soft-delete leaves stale FTS rows | `models.go:34` (DeletedAt) + `db.go:132-136` (raw join) |
| Single global Chroma collection | `backend/internal/services/chroma.go:33` |
| Unguarded metadata type assertions | `backend/internal/services/chroma.go:254-255` |
| Chroma `add` (not upsert) | `backend/internal/services/chroma.go:189` |
| Per-operation network health check | `chroma.go:160,210,264` |
| Sequential embedding "batch" | `backend/internal/services/embedding_service.go:85-98` |
| Ranked retrieval is OR, never fused | `handler.go:221-270` |
| Naive context concatenation | `handler.go:302-307` |
| Dual-write embeddings (SQLite + Chroma) | `models.go:38-39`; `handler.go:140,184` |
| Pure-Go SQLite driver, CGO build contradicts | `db.go:13`; `backend/Dockerfile:17` |
| Flat, unvalidated config; unused `LicenseKey` | `internal/config/config.go:18,22,33` |
| Inconsistent model defaults | `config.go:30` vs `ai_service.go:19` vs `docker-compose.yml:56` |
| License is Apache-2.0, README says MIT | `LICENSE.txt:1` vs `README.md` |
| No CLI/TUI/MCP of any kind | only HTTP routes in `cmd/server/main.go:65-69` |
