# NEWTON — Spike Decisions

Two architecture decisions were tested against running code. This document states what the evidence
supports, what it does not, and the exact edits `NEWTON_ARCHITECTURE.md` needs.

Everything here was measured on one machine (Windows, 4 logical cores, Go 1.27.2, Chrome 158.0.8127.88,
`modernc.org/sqlite` v1.63.0, `tdewolff/canvas` v0.0.0-20261118111642). Numbers are in
`NEWTON_SPIKE_RENDERING.md` and `NEWTON_SPIKE_VECTOR.md`; this file does not repeat the tables.

---

## 1. Verdict

| Decision | Verdict | Action |
|---|---|---|
| **ADR-003** — pure-Go SQLite with FTS5 **and `sqlite-vec` in-process** | **Needs revision.** The store passes; `sqlite-vec` fails its own gate by 2.4× and is 5.6× slower than exact search | Keep `modernc.org/sqlite`; move vectors to an in-process exact adapter; `vec0` becomes optional |
| **ADR-006** — deterministic compile/render | **Validated.** Both backends produce byte-identical frames across separate processes | Keep; add a per-platform determinism test requirement |
| **U1** — canvas vs headless Chrome | **Not settled, but narrowed.** Geometry/compositing agree within ±1–2 levels; the entire gap is typography; Chrome is 30 % faster but needs a 493 MB runtime | Keep canvas as default, make Chrome a first-class optional backend, re-test with a display face before Phase 3 |
| **U4** — when to add ANN | **Sharpened.** Exact search passes at 20k with 2.3× margin; the memory ceiling (~1.5 GB at 500k) is now the trigger, not a date | Keep deferred; record the trigger explicitly |

**Neither ADR is wrong in its reasoning — one is wrong in its dependency choice.** ADR-003 assumed
`sqlite-vec` would be the cheap way to get vector search inside the single file. It is cheap to build
and correct, but it is the slowest component measured. The fallback the ADR already named (exact scan)
is 5.6× faster at this scale and removes a pre-1.0 dependency, ~61 MB of duplicate storage and a
2.47 ms/row insertion tax.

## 2. The three findings that change the design

### 2.1 Vector search: in-process exact scan, not `vec0`

| Path | p95 @ 20k × 768 | vs 100 ms gate | Storage | Ingest tax |
|---|---|---|---|---|
| `vec0` KNN | 241.90 ms | **fail** | +61 MB duplicate | +2.47 ms/row |
| Go exact scan | 42.95 ms | pass | none | none |
| Go exact, 4 workers | 33.17 ms | pass | none | none |
| FTS5 + Go exact (hybrid) | 70.37 ms | pass | none | none |

Insert throughput is 278 rows/s *with* `vec0`. The other three statements cost 0.014 + 0.025 +
0.036 ms/row in total, so ingest without the vector index is bounded by transaction and FTS cost
rather than by vector insertion (no aggregate for that path was measured). Rebuild drops from 27.3 s
to a ~0.1 s matrix reload.

This is a genuine simplification: fewer dependencies, less storage, faster everything, exact recall.

### 2.2 Rendering: the backends already agree except on type

At frame 30 the two engines produce a global MAE of **4.60/255**, and per region:

| Region | MAE | >32/255 |
|---|---|---|
| SVG logo | 0.604 | 0.00 % |
| Masked gradient | 0.522 | 0.02 % |
| Alpha calibration | 0.235 | 0.00 % |
| Background gradient | 0.428 | 0.00 % |
| Rotated square | 0.362 | 0.31 % |
| **Text** | **47.644** | **26.60 %** |

Alpha compositing lands on the mathematically correct values (127/191 vs 128/192 — canvas is one level
low, consistent with premultiplied accumulation). This validates the `FramePlan` interchange: a scene
expressed once renders the same everywhere except for glyph rasterisation.

That matters beyond the backend choice: it means `compose` can be tested against golden frames from
either engine, and it means the renderer decision is a *typography* decision, not an architecture one.

### 2.3 Determinism is real on both paths

Both backends produced identical pixel hashes for the same frame across separate processes. That is
the first hard evidence for ADR-006. It also means the refinement loop's per-beat invalidation can be
trusted: if a re-rendered beat differs, something actually changed.

The caveat belongs in the ADR: Chrome's determinism depends on pinned flags, a pinned binary and no
font fallback. Canvas has no moving parts. A deterministic claim that holds only on one OS is not yet
a product guarantee.

## 3. Revised ADR-003 (replacement text)

> **ADR-003 — Pure-Go SQLite as the store; exact in-process vector search by default.**
>
> **Decision.** `modernc.org/sqlite` is the only database dependency, built with `CGO_ENABLED=0`.
> FTS5 and JSON1 are used as shipped (no build tags). `embedding` holds the authoritative float32
> vectors as BLOBs. `ports.VectorIndex` is implemented by an in-process exact scanner that loads the
> matrix once at open (92 ms / 20k rows), applies SQL-derived id masks for filters, and scans with
> `[k]` top-k selection. `modernc.org/sqlite/vec` is retained as an **optional** adapter behind the
> same port, not as the default.
>
> **Why.** Measured at the architecture's own gate (20k × 768, k=20, p95 ≤ 100 ms): `vec0` 241.9 ms,
> exact 43.0 ms, exact+4 workers 33.2 ms, hybrid FTS+exact 70.4 ms. `vec0` also costs 2.47 ms/row on
> insert (69 % of total ingest), 27.3 s to rebuild, and ~61 MB of duplicate vector storage at this
> scale. Exact search is simpler, has 100 % recall by definition, and has no extension surface.
>
> **Consequences.** The vector index is RAM-resident: ~61 MB per 20k × 768 segments, ~1.5 GB at 500k.
> That is the new scaling trigger (see U4). The `VectorIndex` port keeps `Filter` first-class, so the
> exact adapter receives an id set rather than re-implementing predicates. `vec0` remains available
> for machines that cannot hold the matrix.
>
> **Revisit when** a real library exceeds the memory budget, or when `vec0`/an ANN demonstrably beats
> the exact scan at that size — with a fresh benchmark, not an estimate.

## 4. Revised U1 (raster backend)

Replace the current U1 with:

> **U1. Raster backend: canvas default, Chrome optional.**
> Measured on a shared 11-op 1080p scene: canvas 508 ms/frame (p95 586), Chrome 354 ms/frame
> (p95 392) including a 273 ms PNG screenshot; both deterministic across processes. Geometry, SVG,
> gradients, masks, transforms and alpha compositing agree within ±1–2 levels (MAE 0.24–0.60 per
> region); text is the only material difference (MAE 47.6; Chrome 2.3 % narrower, 8 px higher, 6 %
> less ink). Distribution: canvas 14.6 MB binary / 113 modules; Chrome 12.6 MB binary + 493 MB
> installed runtime.
> **Lean:** canvas is the default `Renderer`; Chrome is selected per project (`render.raster`), and
> `newton doctor` verifies the browser path and version.
> **Before Phase 3**, re-run the typography comparison with the bundled display faces (IBM Plex,
> Inter) — the current test used Go Regular/Bold, which is not a display face, so the aesthetic
> conclusion is provisional. If the gap stays visible, promote Chrome to default for title-heavy
> projects.

## 5. Edits to make in `NEWTON_ARCHITECTURE.md`

Concrete, minimal, in document order:

1. **§5.3 schema** — delete the `vec_d{dim}` block from the default schema; add a note that it is
   created only by the optional `vec0` adapter.
2. **§5.4 / §8 vector path** — state that `embedding.vector` is scanned in memory and that the index
   load is a startup cost (~92 ms per 20k rows at 768 dims).
3. **§6 `VectorIndex`** — add the adapter contract: `Query` takes a pre-resolved id set for filters;
   `Rebuild` reads `embedding`; `Stats` reports resident bytes.
4. **§14.2 SQLite concurrency** — add: *"With `MaxOpenConns(1)`, never query `*sql.DB` while a write
   transaction is open — it deadlocks. Read rows before `Begin`."* (Hit during this spike.)
5. **§16 dependency table** — mark `modernc.org/sqlite/vec` optional; add that `canvas`'s
   `renderers.PNG` pulls 30 indirect modules (gonum, go-chart, AVIF/WebP, TeX), and that a
   hand-written raw-RGBA `canvas.Writer` is the intended removal path (it also feeds FFmpeg directly).
6. **§17 Phase 1 exit criterion** — change "`vec0` KNN p95 ≤ 100 ms" to "**vector search** p95 ≤
   100 ms at 20k × 768", and note it is met by the exact adapter (43 ms), with `vec0` measured at
   242 ms and excluded.
7. **§19 U4** — replace the scale question with the measured trigger: RAM budget ≈ 61 MB per 20k × 768;
   revisit ANN/external store when a real library exceeds ~25 % of available RAM.
8. **§19 U14** — no change needed; the spike used goroutine-level parallelism only.

## 6. What this does *not* establish

- **No macOS/Linux run.** Font rasterisation, Chrome compositing and SQLite WAL behaviour all differ.
  Both determinism claims must be re-verified per platform before they are advertised.
- **No real scenes.** 11 ops, no images, no video layers, no blur/blend modes, no 4K. Ratios are more
  trustworthy than absolute numbers. Canvas at 4K is likely ~4× slower (unmeasured).
- **No concurrent workload.** Vector queries were sequential; a real session scans while ingesting.
- **No production Chrome capture path.** 273 ms of the 354 ms frame cost is PNG screenshot encoding;
  a screencast/raw-frame adapter would be faster and is not measured.
- **No ANN comparison.** The spike shows `vec0` is not the answer at 20k; it does not show what a good
  ANN does at 500k.
- **No typography verdict with real fonts.** The engine deltas are objective; "Chrome looks better" is
  a reading of two crops rendered in a UI font.

## 7. Recommended next actions

Ordered by what unblocks the most:

1. **Apply the ADR-003 revision** (text in §3) and the eight edits in §5 — ~30 minutes, no code.
2. **Write `index/vec/exact.go` first**, before any adapter abstraction is needed: matrix load, mask
   filter, top-k, `Upsert`, `Rebuild`. It is the smallest correct component in the system and the
   spikes have already exercised its hot loop.
3. **Run the typography test with the real display faces** (IBM Plex Sans, Inter, one geometric face)
   before Phase 3 commits to a renderer. This is the only remaining input to U1.
4. **Implement the raw-RGBA `canvas.Writer`** — it removes ~30 modules and 100 % of the PNG encode,
   and it is required for FFmpeg piping regardless of backend.
5. **Benchmark 1080p vs 4K, and 1 vs 4 workers**, once the render executor exists. Current numbers are
   single-threaded 1080p; parallel frame rendering is the obvious 3–4× win and should be designed in,
   not bolted on.

## 8. Provenance

- New code: `spikes/rendering/` (4 packages, own module), `spikes/vector/` (own module). Both are
  excluded from any production build; nothing outside `spikes/` was created or modified.
- `C:\Users\User\azeru` was not read for this spike and not modified (`git status` clean at the end of
  the audit; no writes since).
- No production package, dependency manifest, or configuration of Newton was changed. The dependency
  installs (`canvas`, `modernc.org/sqlite`) are confined to the two spike modules' `go.mod` files.
