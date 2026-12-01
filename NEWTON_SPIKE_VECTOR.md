# NEWTON — Spike B: sqlite-vec at Phase 1 Scale

**Question.** Does `modernc.org/sqlite` + `modernc.org/sqlite/vec` meet the architecture's stated
gate — **`vec0` KNN p95 ≤ 100 ms at 20,000 segments × 768 dimensions** — with working metadata
filters, FTS5 fusion, rebuild and a CGO-free build?

**Answer in one line.** The stack builds and is correct (100 % agreement with exact search), but
**`vec0` fails the gate: p95 241.9 ms vs 100 ms**, and it is ~5× slower than an exact in-process Go
scan (p95 43.0 ms) over the same vectors. **ADR-003 needs revision: keep `modernc.org/sqlite` as the
store, move vector search to an in-process exact adapter, and treat `vec0` as optional.**

All code is in `spikes/vector/` (its own module). Nothing was added to Newton's production packages;
Azeru was not touched.

---

## 1. What was built

`spikes/vector/main.go` — a single reproducible harness that:

1. Creates a fresh SQLite file with the architecture's shape: `segment`, `embedding` (authoritative
   float32 BLOB), `vec_d768` (`vec0`, cosine, metadata columns `kind`/`motion`/`hue`) and
   `search_doc` (FTS5, `unicode61`).
2. Generates **20,000 deterministic synthetic motion segments**: 40 centroid clusters with noise,
   normalised 768-d vectors, realistic durations (120–1520 ms), 5 segment kinds, 8 motion classes,
   hues, and 10–14-word text bodies.
3. Inserts in 500-row transactions, timing each statement type separately.
4. Runs 20 warm-up + **200 measured queries** for eight query shapes, reporting p50/p95/p99/mean.
5. Verifies `vec0` results against an exact top-k computation (**recall check**).
6. Drops and rebuilds the vector index from `embedding` and times it.
7. Records DB size, process working set and Go heap.

RNG seeds are fixed (42 for data, 7 for queries), so the corpus and query set are identical on every
run. `-n`, `-dim`, `-queries`, `-k`, `-out` are flags.

## 2. Environment (exact)

| Item | Value |
|---|---|
| OS / arch | Windows, `windows/amd64` |
| Go | `go1.27.2` |
| Driver | `modernc.org/sqlite v1.63.0` (pure Go) |
| Vector | `modernc.org/sqlite/vec` (bundles **sqlite-vec v0.1.9**, auto-registered) |
| libc shim | `modernc.org/libc v1.80.1` |
| CGO | **`CGO_ENABLED=0`** — build: `CGO_ENABLED=0 go build -o bin/vector.exe .` → 11,929,088 B, runs |
| Pragmas | `journal_mode=WAL`, `synchronous=NORMAL`, `busy_timeout=5000`, `foreign_keys=ON`, `temp_store=MEMORY` |
| Pool | `SetMaxOpenConns(1)` |
| CPU | 4 logical cores; all queries sequential |

## 3. Gate and thresholds

The only pre-existing threshold in `NEWTON_ARCHITECTURE.md` §17 Phase 1:

> **benchmark gate**: `vec0` KNN p95 ≤ 100 ms at 20k segments × 768 dims on the dev machine,
> otherwise switch the adapter to brute-force and re-measure.

No threshold was invented. The fallback path named in that sentence is exactly what this spike also
measures, so the gate can be evaluated both ways.

## 4. Results

### 4.1 Query latency (200 measured queries, k=20)

| Benchmark | p50 | p95 | p99 | mean | vs gate (p95 ≤ 100 ms) |
|---|---|---|---|---|---|
| `vec0` KNN, unfiltered | 208.75 | **241.90** | 260.79 | 209.97 | **FAIL (2.4×)** |
| `vec0` KNN, `kind='shot'` | 194.38 | 241.41 | 258.51 | 198.20 | **FAIL** |
| `vec0` KNN, `motion='zoom_in'` | 163.03 | 206.39 | 224.04 | 166.23 | **FAIL** |
| FTS5 + `vec0` fusion (RRF) | 236.79 | 284.16 | 317.45 | 241.88 | **FAIL** |
| **Go exact scan, single-threaded** | 29.30 | **42.95** | 54.22 | 31.48 | **PASS (2.3× margin)** |
| **Go exact scan, 4 workers** | 17.58 | 33.17 | 48.82 | 20.05 | **PASS** |
| **Go exact scan, pre-filtered ids** | 21.02 | 31.23 | 35.69 | 22.71 | **PASS** |
| **FTS5 + Go exact fusion (RRF)** | 56.63 | 70.37 | 77.14 | 58.39 | **PASS** |

All times in milliseconds.

Three observations:

1. **`vec0` is not merely over the threshold, it is 5.6× slower than an exact scan** at this scale, and
   it has no asymptotic advantage to justify that: sqlite-vec performs brute-force search internally,
   so both paths are O(n·d) — one in transpiled C-with-Go-calling-convention, the other in plain Go
   over a contiguous `[]float32`.
2. **Filters do not rescue it.** Metadata predicates (`kind`, `motion`) reduce work by ~15–20 % — not
   the 5–10× that would be needed. They are applied after per-chunk candidate generation, which is
   where the time goes.
3. **FTS5 costs ~27 ms per query at 20k docs** (derived: `hybrid_fts_plus_brute` 56.63 − `brute` 29.30).
   That is acceptable but not free; it is the second-largest term in the hybrid path and should be
   measured again with a realistic transcript/caption corpus.

### 4.2 Correctness

| Check | Result |
|---|---|
| `vec0` top-20 vs exact top-20 | **100 % agreement** |
| `vec0` row count vs source | 20,000 / 20,000 |
| FTS5 doc count | 20,000 |
| CGO-free build + run | passed |

So the failure is purely performance; the extension computes the right answer.

### 4.3 Ingestion and rebuild

| Operation | Wall | Throughput | Per row |
|---|---|---|---|
| Insert everything (segment + embedding + `vec0` + FTS5) | **71,853 ms** | **278 rows/s** | 3.59 ms |
| `segment` insert | — | — | 0.0143 ms |
| `embedding` BLOB insert | — | — | 0.0249 ms |
| FTS5 insert | — | — | 0.0357 ms |
| **`vec0` insert** | — | — | **2.474 ms (69 % of the total)** |
| Rebuild `vec0` from `embedding` | **27,315 ms** | 732 rows/s | 1.37 ms |
| Read `embedding` rows for rebuild | 653 ms | — | — |
| Load 20k×768 into a Go matrix (for exact scan) | **92.5 ms** | — | — |

The insert breakdown is the second decisive result: **`vec0` costs 2.47 ms per row**, ~100× a raw BLOB insert and ~170× a segment row. A 20k-segment library takes 72 s to index, and a full reindex 27 s —
before any analysis time is counted.

Loading the entire corpus into memory for exact search takes **92.5 ms** (61 MB at ~660 MB/s), which
is *three orders of magnitude* cheaper than the `vec0` rebuild.

### 4.4 Storage and memory

| Metric | Value |
|---|---|
| Database file (WAL checkpointed, includes `-wal`) | **149,786,624 B (142.8 MiB)** |
| Per row | **7.49 KB** |
| Authoritative vector payload alone (20k × 768 × 4) | 61.4 MB |
| Storage amplification vs vector payload | **2.44×** |
| Process working set (peak, incl. 61 MB in-RAM matrix) | **191.7 MB** |
| Go `HeapSys` | 322.2 MB |

The amplification is almost entirely the `vec0` duplicate of the vector data (`embedding` + `vec0`).
Dropping `vec0` should land near ~88 MB for the same corpus, which matches the architecture's
one-authoritative-copy rule better than the current schema does.

## 5. Interpretation

The gate was designed to catch exactly this: a dependency that looks right on paper, compiles
CGO-free, returns correct results — and is the slowest component in the system.

- **The store is fine.** `modernc.org/sqlite` behaves well: FTS5 and JSON1 are available with no build
  tags, WAL works, the CGO-free binary runs, and the only surprise was an operational one — with
  `MaxOpenConns(1)`, opening a transaction and then querying through `*sql.DB` deadlocks. The harness
  hit that deadlock during rebuild and had to read rows *before* opening the write transaction. That
  is a real constraint for Newton's `store/sqlite` package (document it: "never query `db` while a
  write tx is open"), and it is exactly the write-discipline the architecture describes.
- **`vec0` is the wrong default for this workload.** Brute force is 5.6× faster, exact, has no
  duplicate storage, no extension surface, and no 2.47 ms/row insertion tax. At 20k segments the
  entire matrix (61 MB) fits comfortably in memory, and loading it costs 92 ms.
- **The scaling limit moves, it does not disappear.** A 61 MB matrix at 20k rows becomes ~1.5 GB at
  500k — at which point either an ANN index or an external store is warranted (U4). That decision
  should be triggered by a measured library size, not by a date.

## 6. Limitations

- **Synthetic corpus.** Clustered Gaussian vectors with 8 discrete metadata values. Real embeddings
  have different distance distributions (this does not affect scan cost, but it does affect the
  usefulness of the recall check and the selectivity of filters).
- **Warm cache, single process, no concurrency.** 200 sequential queries after 20 warm-ups. Newton
  will run concurrent searches alongside ingestion; contention is unmeasured.
- **Windows filesystem.** WAL behaviour and page-cache effects differ on Linux/macOS; the DB size is
  portable, the timings are not.
- **No tuning.** Default page size, no `mmap_size`, no prepared-statement reuse across benchmark
  iterations (each closure prepares a statement per call — a production adapter would cache them, so
  the *absolute* numbers are pessimistic for both paths; `vec0`'s 200 ms is dominated by scanning, not
  preparing, since the filtered variants differ by ~20 %).
- **`vec0` is v0.1.9.** Pre-1.0, brute-force, and changing. The result may not hold for future
  versions; it is recorded against this exact version.
- **No ANN was tested.** No HNSW/IVF alternative was benchmarked, so this spike does not tell you what
  a good ANN would do at 500k — only that `vec0` is not it at 20k.

## 7. Recommendation

**Revise ADR-003. Keep `modernc.org/sqlite`; remove `sqlite-vec` from the default path; implement
`ports.VectorIndex` as an in-process exact scanner over the authoritative `embedding` BLOBs, with
filters applied as an id mask derived from SQL.**

Concretely:

1. `embedding` stays the single source of truth (float32 BLOB + model/revision/dim).
2. On open, `index/vec` loads the matrix once (`bool`/`int32` metadata masks included) — 92 ms at 20k,
   documented as a startup cost.
3. `Query` acquires an `RLock`, scans, returns top-k with ids; `Upsert` appends to the matrix and the
   masks; `Rebuild` re-reads `embedding` and resets the matrix (≈93 ms + SQL read).
4. Filters are resolved to an id set by `store/sqlite` first (the port already takes `Filter`), then
   applied as a mask during the scan — measured at p95 31 ms.
5. Provide a `vec0` adapter behind the same port for operators who want the vectors on disk rather than
   in memory — but do not enable it by default and do not advertise it as the fast path.
6. Keep the `-n 500000` question open (U4). If a library ever exceeds the memory budget, that is when
   an ANN or external store is justified — with a fresh benchmark, not a guess.

The architecture's own fallback sentence ("otherwise switch the adapter to brute-force and re-measure")
turned out to be the right instruction; this spike is the re-measurement.

## 8. Reproduction

```bash
cd spikes/vector

CGO_ENABLED=0 go build -o bin/vector.exe .

# smoke (~1 s)
./bin/vector.exe -n 500 -queries 20 -out out/smoke

# full run: ~72 s insert + ~2 min benchmarks on a 4-core machine
./bin/vector.exe -n 20000 -dim 768 -queries 200 -k 20 -out out/full

# everything (including per-query samples) lands here:
out/full/metrics.json
```

`out/full/metrics.json` contains the benchmark map, insertion breakdown, storage accounting, memory
and the recall percentage, so the tables above can be regenerated without re-running the insert.

**Provenance:** only `spikes/vector/` was created; nothing in `C:\Users\User\azeru` was touched.
