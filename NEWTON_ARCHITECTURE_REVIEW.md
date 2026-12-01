# NEWTON — Architecture Update Review

**Scope.** `NEWTON_ARCHITECTURE.md` was revised to apply `NEWTON_SPIKE_DECISIONS.md`: the ADR-003
replacement, the rendering decision, the eight documented edits, and the SQLite transaction deadlock
finding. This document records what changed, what was verified, what contradictions the edit surfaced,
and what is still open.

**Document size:** 2096 → 2243 lines. No section was added or removed; §0–§20, the twelve ADRs and the
package tree keep their numbering.

**Not done, by instruction:** no production package, no dependency manifest, no scaffolding, no spike
module, no Azeru file was touched. The only executable code in the repository remains the two throwaway
spike modules under `spikes/`.

---

## 1. What changed

| § | Change | Driver |
|---|---|---|
| Header | Revision-2 banner; verification note now says figures come from running spike code | provenance |
| §1.1 F9 | "FTS5 **and** vector search in-process" → "FTS5 and exact vector search in-process" | ADR-003 |
| §2.1 | Diagram: `raster (canvas · chrome)`, `index (fts5 · exact vec · optional vec0)`, storage shows "vector matrix view" not `vec0` indexes | ADR-003, U1 |
| §2.4 | New note: short-lived CLI pays the matrix load; `mcp`/`tui`/`worker` amortise it; loader is lazy | consequence of ADR-003 |
| ADR-002 | "FTS5 and `vec0` tables are caches" → "FTS5 tables are caches and the vector matrix is a rebuildable in-memory view" | ADR-003 |
| **ADR-003** | **Replaced** with the exact text from `NEWTON_SPIKE_DECISIONS.md` §3, plus an explicit "alternatives rejected" entry for `vec0`-as-default | ADR-003 |
| ADR-006 | New "evidence status" block: measured hashes, per-platform requirement, Chrome's pinned-input caveat | ADR-006 |
| §4.1 | `index/vec/` described as the exact index (vec0 optional); `raster/` lists chrome | ADR-003, U1 |
| §5.3 | `vec_d{dim}` DDL deleted from the schema; replaced by a paragraph stating it is created only by the optional adapter | edit 1 |
| §5.4 | `embedding.vector` documented as the one in-row payload: decoded at open, never read per query, 92 ms/20k rows | edit 2 |
| §6 | `VectorIndex` adapter contract: pre-resolved id set, `Rebuild` reads `embedding`, load at `Ensure`, `Stats` reports resident bytes, `vec0` as the alternative | edit 3 |
| §7.2 | Stage 13 output: "`embedding` rows + `vec0` entries" → "`embedding` rows (in-memory vector view updated)" | ADR-003 |
| §8.1 | Semantic mode: exact cosine scan over the resident matrix, filter resolved to ids by SQL first, 43 ms p95 | edit 2 |
| §11.1 | Canvas **default**, Chrome **optional per project**, with the measured speed/distribution/fidelity numbers and `doctor` verification | rendering decision |
| §11.3 | `tools.raster` defined as `canvas/<ver>` or `chrome/<ver>` so an auto-update is a changed input | rendering decision |
| §14.1 | Config gains `[index] vector_backend = "exact"` and a two-value comment on `render.raster` (canvas default, chrome opt-in) | ADR-003, U1 |
| **§14.2** | **New rule and four sub-rules: inside a write transaction query the `*sql.Tx`, never `*sql.DB`** | requirement 4 |
| §14.5 | `doctor` now checks vector backend/resident bytes/dimension and the browser path when chrome is selected | consistency |
| §15.2 | Store test adds the deadlock test; adapter contract `exact` vs optional `vec0`; golden hashes recorded per (backend, platform) | edit 4 fallout |
| §16.1 | `modernc.org/sqlite/vec` marked **optional** with its measured cost; canvas row warns that `renderers.PNG` pulls ~30 indirect modules and names the raw-RGBA removal path | edit 5 |
| §16.2 | Added `chromedp` (and Chrome automation frameworks generally) to rejected dependencies | consistency |
| §17 P1 | Gate reworded to "vector search p95 ≤ 100 ms", met by exact at 43 ms, `vec0` excluded at 242 ms | edit 6 |
| §17 P3 | Canvas backend plus Chrome as the second contract-test target; U1 typography precondition stated | rendering decision |
| §17 P6 | "optional HTML renderer" → "hardening of the Chrome backend" | rendering decision |
| §18.1 | `sqlite-vec` risk row replaced by the RAM-residency risk with the U4 trigger | edit 7 fallout |
| §19 U1 | Replaced with the measured, narrowed version from the decisions doc §4 | rendering decision |
| §19 U4 | Replaced with the memory trigger (~25 % of available RAM) instead of the scale question | edit 7 |
| §20.2 | Text/backend split re-stated as measured, not hoped for | ADR-006, U1 |
| Closing | Revision-2 statement of what the spikes changed and did not settle | provenance |

## 2. The eight documented edits, verified

| # | Required edit | Applied at | Verified by |
|---|---|---|---|
| 1 | Delete `vec_d{dim}` from the default schema, note it is adapter-created | §5.3 | `grep "There is no \`vec0\` table in the default schema"`; no `CREATE VIRTUAL TABLE vec_d` remains |
| 2 | `embedding.vector` scanned in memory; load is a startup cost (~92 ms / 20k) | §5.4, §8.1 | `grep "decoded once, at index open"`, `grep "resolved to an id set by SQL first"` |
| 3 | `VectorIndex` contract: pre-resolved ids, `Rebuild` from `embedding`, `Stats` resident bytes | §6 | `grep "receives a pre-resolved id set"` |
| 4 | §14.2: never query `*sql.DB` inside an open write transaction | §14.2 | `grep "Inside an open write transaction, query the \`*sql.Tx\`"` |
| 5 | Dep table: `vec` optional; canvas `renderers.PNG` pulls ~30 indirect modules; raw-RGBA writer is the exit | §16.1 | `grep "— \*\*optional\*\*"`, `grep "~30 indirect modules"` |
| 6 | Phase 1 gate: "vector search p95 ≤ 100 ms", met by exact, `vec0` excluded | §17 | `grep "benchmark gate: vector search p95"`; no `vec0`-specific gate text remains |
| 7 | U4: measured memory trigger, not a date | §19 | `grep "~25 %"` |
| 8 | U14: no change needed | §19 | U14 text unchanged (`grep "goroutines first"`) |

All eight are present. Edit 8 was a no-op by design (the spike used goroutine-level parallelism only),
so the absence of a change is the correct result.

## 3. The rendering decision, as recorded

Go `tdewolff/canvas` remains the default `ports.Renderer`. Headless Chrome is a first-class **optional
per-project** backend selected by `render.raster = "chrome"`, verified by `newton doctor`, recorded in
the manifest as `tools.raster`. The architecture now says why in three places with numbers (§11.1,
§19-U1, §18/§17 where the distribution cost matters), and states the one thing that is not settled: the
typography comparison was run on Go Regular/Bold, a UI face, so the aesthetic conclusion is provisional
until it is repeated with IBM Plex/Inter.

This is a narrower claim than "canvas wins". The spike showed the engines agree on everything except
glyph rasterisation (MAE 0.24–0.60 per non-text region, 47.6 for text), which is why the decision is
recorded as a typography/distribution trade-off rather than an architectural one.

## 4. The SQLite deadlock finding, as recorded

§14.2 now carries the rule, the mechanism, and the enforcement:

> **Inside an open write transaction, query the `*sql.Tx` — never `*sql.DB`.** With `MaxOpenConns(1)`
> the writer's only connection is owned by the open transaction, so any `Query`/`QueryRow` issued on
> the `*sql.DB` waits for a connection that cannot be returned until the transaction ends.

Four sub-rules make it structural rather than advisory: resolve reads before `Begin`; pass `*sql.Tx`
explicitly; `store.WithTx` is the only transaction entry point; and `TestTxDoesNotSelfDeadlock` fails
in CI if the pattern returns. §15.2 lists that test in the store layer, so the two sections agree.

The finding is worth this much space because of its failure mode: with a background context it does
not error, it hangs, and `busy_timeout` does not cover connection acquisition.

## 5. Contradictions found while reviewing

Each of these was created or exposed by the changes above and is now resolved in the text.

1. **"All indexes are derived" vs an authoritative vector BLOB.** ADR-002's headline said indexes are
   rebuildable caches while `embedding.vector` is the system of record. Resolved by naming two different
   things: the FTS table is a derived cache, the vector matrix is a *view* over authoritative rows.
   ADR-002's decision sentence now says exactly that.
2. **"SQLite never holds scanned payloads" vs the embedding table.** §5.4's rationale claimed the store
   avoids payloads in scanned rows; `embedding.vector` is such a payload. §5.4 now states the exception
   and the reason it is safe (decoded once at open, never read per query).
3. **Phase 1 gated an implementation, not a capability.** "`vec0` KNN p95 ≤ 100 ms" cannot be satisfied
   by a better implementation of the same capability, so it would have failed the phase that the
   architecture actually cares about. Now the gate is "vector search", with `vec0`'s number recorded as
   the reason it is not the default.
4. **U4's premise inverted.** U4 asked "when to add an ANN" while assuming `vec0` was the baseline. With
   exact search as the default, ranking quality is no longer the question — memory is. U4 now asks the
   question the architecture can actually answer, and names `vec0` as *already rejected at this scale*
   rather than as the candidate.
5. **Canvas "pure Go" vs its PNG renderer.** §16.1 implied a clean dependency; `renderers.PNG` pulls
   gonum, go-chart, AVIF/WebP and TeX (~30 indirect modules). The row now says so, names the raw-RGBA
   `canvas.Writer` as the removal path, and §11.1 says PNG inspection output is encoded with stdlib
   `image/png` from that buffer — so the two sections no longer imply we depend on the renderer we are
   telling the reader not to import.
6. **"Future Chrome backend" vs "Chrome is optional now".** §11.1 called Chrome a future alternative
   while §19-U1 treated a two-backend world as settled. Both now describe one state: canvas default,
   Chrome optional per project, `FramePlan` unchanged.
7. **U1 understated Chrome's cost.** The old text said "~150 MB runtime"; the measured install is
   ~493 MB. Corrected, because that number is the whole distribution argument.
8. **`doctor` did not check the renderer.** A per-project `render.raster = "chrome"` is unusable without
   a path/version probe; §14.5 and §12.1 now include it, and the manifest section says what gets
   recorded.
9. **Phase 6 promised an "optional HTML renderer" as future work** while the same revision made Chrome a
   supported optional backend. Reworded to hardening (screencast/raw-frame capture) — the remaining work
   is the 273 ms PNG encode, not the existence of the backend.
10. **No-daemon topology vs a RAM-resident index.** §2.4 has no daemon; ADR-003 makes the index
    RAM-resident. A short-lived CLI therefore reloads the matrix per invocation. §2.4 now states the
    cost and the mitigation (lazy load, so a non-semantic `search` pays nothing) and says that if it
    becomes a problem the pressure is on U4, not on adding a daemon. This is a *mitigated* interaction,
    not an eliminated one — see §6 below.

No contradiction was found between the new ADR-003 and ADR-005 (symbolic-first), ADR-007 (pipelines) or
ADR-011 (jobs): the exact index is synchronous CPU work inside the existing stage/query boundaries, not a
new component with its own lifecycle.

## 6. Remaining uncertainties

**Carried over from the spikes (unchanged by this edit):**

- **Typography is still open (U1).** The measured text delta (MAE 47.6) used Go Regular/Bold. It is
  recorded as provisional, and Phase 3 has an explicit precondition, but nothing in this document
  settles it.
- **Determinism is a Windows finding.** ADR-006 now says so; the claim is a per-platform CI test, not a
  product guarantee.
- **No production Chrome capture path.** 273 ms of the 354 ms Chrome frame is PNG screenshot encoding; a
  raw-frame/screencast adapter is unmeasured. Phase 6 carries the work.
- **No real scenes and no 4K.** The render numbers come from an 11-op 1080p scene; 4K is likely ~4× the
  cost and has not been measured.
- **No ANN comparison.** `vec0` failing at 20k says nothing about a good ANN at 500k.

**New or sharpened by this edit:**

- **The 25 % RAM trigger is a heuristic.** It appears in U4 because the decisions doc specified it, not
  because anything measured memory pressure. It needs a real library before it can be trusted; an
  absolute budget (e.g. "matrix > 2 GB") may be easier to reason about.
- **The 500k figures are extrapolations.** ~1.5 GB resident and "seconds to load" are 61 MB and 92 ms
  scaled by 25; neither was measured.
- **`VectorQuery.IDs` is prose-only.** The port snippet still shows `Query(ctx, q VectorQuery)` and
  `q.Filter` as the contract; the adapter contract now also relies on `q.IDs`. That is deliberate (the
  doc never defines `VectorQuery` in full, only its guarantees), but it is the one place where a reader
  must hold two sections together to get the type right.
- **Two backends means two golden-hash sets.** §15.2 now says hashes are per `(backend, platform)`. That
  doubles a maintenance surface whose CI cost has not been estimated.
- **`index/vec.Exact` is named but not designed.** §6 lists its guarantees and §17 Phase 1 names it; the
  matrix layout, worker count, and id-map representation are implementation decisions left to Phase 1.

## 7. Consistency checks run

Text-level checks only — installing a Markdown linter would have added a dependency, which the brief
forbids.

| Check | Method | Result |
|---|---|---|
| All eight edits present | 8 targeted `grep -F` assertions | **8/8 pass** |
| ADR-003 replacement present, old heading gone | `grep '^### ADR'` | 12 ADRs, new ADR-003 title only |
| No stale `vec0` gate wording | `grep 'vec0.*KNN p95'` | no matches |
| No `vec_d{dim}` DDL in the schema block | `grep 'CREATE VIRTUAL TABLE vec_d'` | no matches |
| Section numbering intact | `grep '^## '` | §0–§20, 21 headings, unchanged order |
| Code fences balanced | count of `^```` lines | 64 (even, 32 blocks) |
| Table row integrity | awk: every row in a table has the same pipe count as its header | 0 mismatches |
| Trailing whitespace | `grep -E ' +$'` | none |
| Config keys referenced in prose exist in the sample | `render.raster`, `[index] vector_backend` | both present in §14.1 |
| Named symbols resolve to a definition or a package path | `index/vec.Exact` (§6, §17), `store.WithTx` (§14.2), `TestTxDoesNotSelfDeadlock` (§14.2, §15.2) | consistent |
| Spike modules untouched | `ls`, no writes | unchanged |
| No dependency / code / Azeru changes | no `go.mod` in the project root, no edits outside the three docs | unchanged |

## 8. Deliberately not changed

- The package tree's shape, the layer rule (§2.2), and every ADR other than 003 and the evidence block
  in 006. The spikes did not challenge ADR-001/002/004/005/007–012 and no edit implies otherwise.
- U2, U3, U5–U13, U15 remain as written; only U1 and U4 had evidence against them.
- The `FramePlan`/`DrawOp` definitions, the recipe DSL, the MCP tool table, the phase estimates, and the
  risk structure beyond the one row that named `sqlite-vec`.
- `NEWTON_AZERU_AUDIT.md`, both spike reports, and `NEWTON_SPIKE_DECISIONS.md` — the provenance chain is
  left intact so the revision can be audited against its own evidence.

## 9. Assessment

The architecture is now internally consistent on both revised decisions: one retrieval path (exact scan
over authoritative BLOBs, with `vec0` demoted to an optional adapter), one default renderer with a
documented optional second, and a concurrency rule that closes the one runtime defect the spikes
actually hit. Every number added to the document is marked *(measured)* and traceable to a spike report;
the two derived figures (500k memory, 500k load) are labelled as derived.

**No further ADR revision is required.** ADR-003 has been replaced and ADR-006 has the evidence note its
own text asked for. What remains is not a documentation problem:

1. Re-run the typography comparison with IBM Plex / Inter (settles U1, gates Phase 3).
2. Implement `index/vec.Exact` with `store.WithTx` as the only transaction entry point (the deadlock
   rule is cheapest to honour from the first commit).
3. Build the raw-RGBA `canvas.Writer` (removes ~30 modules and 100 % of the PNG encode, and is required
   for FFmpeg piping either way).
4. Verify determinism on macOS/Linux before it is advertised.

Until (1) lands, the architecture should be read as "canvas default, Chrome eligible", not "canvas
chosen".
