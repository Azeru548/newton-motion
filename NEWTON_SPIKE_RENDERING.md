# NEWTON — Spike A: Rendering Backend

**Question.** Should Newton's production renderer be a pure-Go rasteriser (`tdewolff/canvas`) or
headless Chrome driven over the DevTools Protocol?

**Answer in one line.** Both are deterministic and fast enough to be usable (~350–510 ms per 1080p
frame on a 4-core machine); they differ in *typography* (Chrome is visibly better and 2.3 % narrower),
*per-frame speed* (Chrome is 30 % faster here), and *distribution* (canvas adds 113 modules to the
binary; Chrome demands a 493 MB runtime). **Recommendation: keep canvas as the default, promote Chrome
to a first-class optional backend, and re-test typography with a real display face before finalising.**
See §9 and `NEWTON_SPIKE_DECISIONS.md`.

Nothing in this spike touched Azeru or Newton's production tree. All code lives in
`spikes/rendering/` as its own Go module.

---

## 1. What was built

```
spikes/rendering/
├── scene/scene.go      one scene definition, interpreted by BOTH backends
├── canvas/main.go      tdewolff/canvas renderer  → out/canvas/frame_NNN.png + metrics.json
├── chrome/main.go      headless Chrome over raw CDP → out/chrome/frame_NNN.png + metrics.json
├── probe/main.go       pixel probes + per-region A/B diff
└── bin/                compiled spikes (not part of Newton)
```

**Fairness design.** Neither backend authors "a similar card". Both consume the same `scene.Frame(t)`
op list (11 operations, 1920×1080, 90 frames at 30 fps) and the same TTF bytes, base64-embedded into
the HTML so there is no system-font fallback. Motion is computed from the frame index only
(`t = frame/30`), never from a browser animation timeline, so the two engines are asked for exactly
the same picture at the same instant.

**Scene coverage.** Background gradient · glass card with rounded corners, border and an overshoot
entrance (scale `0.86→1.04→1.0`) · circular mask over a diagonal gradient · SVG chevron with fill and
stroke · 96 px display title and 30 px body line · rotated (15°) opaque square · animated accent bar ·
alpha-compositing calibration patches on a black plate (50 % white over black, and two overlapping
50 % whites).

The calibration patches matter: they turn "does alpha compositing match?" from an opinion into a
number with a known correct answer (128 and 192).

## 2. Environment (exact)

| Item | Value |
|---|---|
| OS | Windows, `GOOS=windows GOARCH=amd64` |
| Go | `go1.27.2` |
| CPU | 4 logical cores (benchmarks run single-threaded except where noted) |
| Chrome | `Chrome/158.0.8127.88`, path `C:\Program Files (x86)\Google\Chrome\Application\chrome.exe` |
| canvas | `github.com/tdewolff/canvas v0.0.0-20261118111642-891200a8cf2b` (pseudo-version — **no tagged release**) |
| x/image | `v0.45.0` (font byte slices: Go Regular / Go Bold) |
| x/net | `v0.58.0` (WebSocket for CDP) |
| chromedp | **not used** — Chrome is driven by ~150 lines of raw CDP |
| CGO | `0` for both |

Chrome flags (pinned in `chrome/main.go`): `--headless=new --disable-gpu --force-device-scale-factor=1
--force-color-profile=srgb --disable-lcd-text --font-render-hinting=none --hide-scrollbars
--disable-features=CalculateNativeWinOcclusion --window-size=1920,1080`.

The last flag is not cosmetic: without it, `Page.captureScreenshot` blocked until the 25 s timeout on
this machine. That is a concrete portability hazard of the Chrome path, recorded in §8.

## 3. Method

- **Canvas**: build a fresh `canvas.Canvas` per frame, draw the op list, rasterise through
  `renderers.PNG(canvas.DPMM(1))` at 1 px/mm, decode the PNG to hash it. `raster_ms` covers draw +
  raster + PNG encode; `decode_ms` covers our verification decode and is *not* a production cost.
- **Chrome**: one browser process per run; `Runtime.evaluate` renders a frame by rebuilding the DOM
  from the op list, then `Page.captureScreenshot` (PNG, `fromSurface`, `captureBeyondViewport`).
  `eval_ms` and `shot_ms` are measured separately.
- **Determinism**: (a) same frame twice in one process; (b) two separate processes, comparing the
  frame-45 pixel hash.
- **Cross-engine fidelity**: decode both PNGs, compare per pixel (max channel delta), globally and per
  region.

## 4. Speed — measured

90 frames, 1920×1080, 11 ops.

| Metric | canvas | Chrome |
|---|---|---|
| Total wall (90 frames) | **67,939 ms** | **59,317 ms** |
| Mean per frame | 507.98 ms | 354.40 ms |
| p50 | 503.04 ms | 313.31 ms |
| p95 | 586.16 ms | 392.16 ms |
| Max | 620.37 ms | 3,143.91 ms (frame 0, cold compositor) |
| Raster only | mean 456.81 / p95 517.16 ms | — |
| Evaluate (DOM rebuild) | — | mean 18.36 ms |
| Screenshot (encode included) | — | mean 272.89 / p95 285.83 ms |
| Browser startup | — | 1,490 ms |

Three things this table settles:

1. **Neither backend is fast in absolute terms.** ~0.35–0.5 s per 1080p frame is roughly 10–15× slower
   than real time. A 30-second 1080p piece (900 frames) is **~7.6 min (canvas)** or **~5.3 min
   (Chrome)** single-threaded — extrapolated from the measured per-frame cost, not measured
   end-to-end.
2. **PNG encoding is not the canvas bottleneck.** Re-running with `png.BestSpeed` changed the mean from
   507.98 ms to 481.41 ms (~5 %). Rasterisation itself dominates.
3. **Chrome's per-frame cost is ~77 % screenshot encoding.** A production Chrome adapter would want
   raw-frame capture (screencast/`beginFrame`) rather than PNG screenshots; that is an engineering
   task, not a configuration flag, and is *not* included in these numbers.

## 5. Determinism — measured

| Check | canvas | Chrome |
|---|---|---|
| Same frame, same process | identical | identical |
| Same frame, separate processes | identical (`834f66b546d6984a`) | identical (`eeb07ade2f3787ce`) |

This is a strong result for both, and it is the one that mattered most: ADR-006 (deterministic render)
is testable, and both candidates pass *on this platform with these pinned flags*. Chrome's determinism
is more fragile in principle (compositor scheduling, font fallback, auto-updating binary), so the test
must be repeated on macOS and after Chrome updates; canvas has no such moving parts.

## 6. Cross-engine fidelity — measured

Frame 30 (all layers visible, title fully faded in), 2,073,600 pixels.

**Global:** MAE **4.600 / 255**; pixels differing by >8: **2.69 %**; >32: **2.57 %**.

**Per region** (max channel delta):

| Region | MAE | pixels >8 | pixels >32 | Reading |
|---|---|---|---|---|
| Text block | **47.644** | 27.63 % | 26.60 % | Only material divergence |
| SVG logo | 0.604 | 0.10 % | 0.00 % | Effectively identical |
| Masked gradient | 0.522 | 0.65 % | 0.02 % | Effectively identical |
| Calibration patches | 0.235 | 0.00 % | 0.00 % | Compositing matches |
| Background gradient | 0.428 | 0.00 % | 0.00 % | Gradient ramp matches |
| Rotated square | 0.362 | 0.62 % | 0.31 % | Transform matches (edges only) |

**Point probes** (canvas → Chrome):

| Probe | canvas | Chrome | Expected |
|---|---|---|---|
| 50 % white over black | 127,127,127 | 128,128,128 | 128 |
| Second 50 % white over first | 191,191,191 | 192,192,192 | 192 |
| Card (6 % white over #0F0F12) | 28,29,31 | 30,30,31 | ≈29 |
| Masked gradient, centre | 137,98,137 | 136,98,137 | ramp |
| Masked gradient, left edge | 175,94,99 | 176,94,99 | ramp |
| Masked gradient, right edge | 98,103,176 | 98,104,177 | ramp |
| Background top / bottom | 11,11,12 / 22,23,27 | identical | #0B0B0C / #17181C |

So: **gradients, masks, SVG geometry, alpha compositing, transforms and layer order agree to within
±1–2 levels.** The differences are rounding (canvas is 1 low on 8-bit alpha accumulation, because it
works premultiplied), not semantics. This is the strongest evidence yet for the architecture's central
bet — that a `FramePlan` display list can be executed by more than one backend.

**One real semantic mismatch found:** CSS `border` is drawn *inside* the box (`box-sizing:border-box`),
while canvas strokes are *centred* on the path. A 2 px border therefore differs by 1 px on each side.
Production must normalise this (either inset the canvas stroke by half its width, or use an outset
box-shadow in CSS) — otherwise a backend swap shifts every bordered element by a pixel.

## 7. Typography — the actual decision driver

Ink measurement (pixels with luminance > 150 in the title/body region):

| | canvas | Chrome | Delta |
|---|---|---|---|
| Title left edge | x=302 | x=302 | 0 |
| Title right edge | x=1273 | x=1251 | **−22 px (−2.3 %)** |
| Title top | y=549 | y=541 | **−8 px** |
| Body baseline area | y=667…695 | y=665…693 | **−2 px** |
| Ink pixels (title+body) | 32,993 | 35,052 | **+6.2 %** |

Visually (see `spikes/rendering/out/zoom_canvas_text.png` and `zoom_chrome_text.png`): canvas renders
the same TTF **heavier and slightly wider**, with more uniform but blunter stems; Chrome renders
thinner, tighter and crisper, with more even spacing between letters.

Interpretation, stated carefully:

- The 2.3 % width difference and 8 px vertical offset are **engine-level**, not font-level: both used
  byte-identical TTFs at identical sizes. They come from different advance-width rounding and
  baseline/line-box handling. For a system whose approval step shows a storyboard and whose render
  must match it, a backend swap that moves text by 8 px is a real (if small) contract change.
- The 6 % ink difference is stem darkening — canvas rasterises glyph *paths* (no hinting, no gamma
  correction), Chrome uses subpixel-positioned grayscale AA. On dark backgrounds at 96 px it reads as
  "bolder"; at body sizes it is the difference between crisp and slightly muddy.
- **Caveat that matters:** the test face is Go Regular/Bold — a utilitarian UI font, not a display
  face. Typography quality cannot be fully judged with it. The *engine* deltas are valid; the
  *aesthetic* conclusion ("Chrome looks better") should be re-run with the actual brand/display fonts
  before it drives a decision.

## 8. Resources, dependencies, distribution

| | canvas | Chrome |
|---|---|---|
| Binary size | **14,571,008 B (13.9 MiB)** | **13,206,016 B (12.6 MiB)** |
| Go modules in build | **113** (30 indirect just for the `renderers` package: gonum/plot, go-chart, AVIF, WebP, LaTeX/TeX) | 3 direct (canvas not used; x/net, x/image) |
| External runtime | none | **493 MB** installed Chrome; auto-updating |
| Process RSS (browser) | **41.4 MB** | **146.5 MB** (browser process only; renderer/GPU children excluded) |
| JS heap | n/a | 1.70 MB |
| Go heap (Sys) | 50.2 MB | n/a |
| Allocation churn | 3.31 GB total / 90 frames, 280 GCs | negligible in Go |
| Startup cost | ~0 | 1.49 s per render session |

Two findings here are more consequential than the frame times:

1. **canvas is not a light dependency in practice.** Importing `renderers.PNG` pulls the whole
   converter package (gonum, go-chart, AVIF, WebP, TeX). 113 modules and a 14 MB binary for a
   rasteriser is not the "tiny pure-Go library" the ADR assumed. It is still *self-contained*, which
   is the property that matters for distribution — but if dependency surface is a priority, a
   hand-written `canvas.Writer` that emits raw RGBA (which Newton needs anyway for FFmpeg piping)
   would remove most of those modules.
2. **The Chrome option's cost is not the binary, it is the 493 MB runtime and its update cadence.**
   For a tool that promises reproducible renders, a browser that silently updates between sessions is
   a reproducibility hazard: the manifest can record the version, but it cannot prevent the drift.
   `newton doctor` can detect it; only pinning can prevent it.

## 9. Recommendation

**Keep `tdewolff/canvas` as the default `ports.Renderer`; make Chrome a first-class optional backend
selected per project (`render.raster = "canvas" | "chrome"`); do not require Chrome.**

Reasoning, in order of weight:

1. **Distribution dominates for a solo-developer tool.** A single 14 MB binary with no runtime is the
   difference between `go install` and "install Chrome first". Every additional required runtime is a
   support burden forever.
2. **The quality gap is confined to text and is small in absolute terms** (±8 px placement, 2.3 %
   width, 6 % ink) — while gradients, masks, SVG, compositing and transforms already match within
   rounding. The remaining gap is a text-rendering problem, not an architecture problem, and it is the
   easiest thing to improve incrementally.
3. **Speed does not decide it.** Chrome is 30 % faster per frame *including* PNG screenshot overhead,
   but a production Chrome adapter would be faster still; canvas at ~0.5 s/frame is acceptable for an
   offline renderer whose cost is dominated by human review anyway. Both are ~10× realtime.
4. **Chrome is the right answer for a specific, likely requirement** — brand-grade typography on a
   title-heavy launch video. Making it a per-project option costs one adapter and keeps the choice
   reversible.

**Concrete follow-ups before locking this:**

- Re-run the typography comparison with IBM Plex Sans and a geometric display face (the fonts the
  architecture already plans to bundle). If the gap closes to <1 % width and no visible weight
  difference, close U1 in favour of canvas-only.
- Implement the raw-RGBA `canvas.Writer` and measure — it should remove ~30 modules and let frames go
  straight to FFmpeg without PNG.
- Normalise the border/stroke semantics before either adapter is considered done.
- If Chrome is promoted later, add a `--chrome-path` probe in `newton doctor` and record the exact
  Chrome version in `RenderManifest.tools` (the field already exists).

## 10. Limitations

- **One machine, one OS, 4 cores.** No macOS/Linux runs; font rendering and compositor behaviour differ
  there, and both determinism claims must be re-verified per platform.
- **Synthetic scene.** 11 ops, no images, no video layers, no blur, no blend modes, no large text
  blocks. A real Newton scene will have more layers and will be slower; the ratios are more
  trustworthy than the absolute numbers.
- **No parallel rendering.** Both runs are sequential. A production renderer would fan out across
  frames/beats; canvas at 4 cores should approach ~130 ms/frame, but that is unmeasured here.
- **Chrome memory excludes renderer processes** (PSAPI working set of the browser PID only). The true
  footprint is higher; the number should be read as a lower bound.
- **Chrome timings include PNG encode in the screenshot path.** Production would likely use a different
  capture path; do not treat 273 ms as the floor for Chrome frame capture.
- **Canvas `raster_ms` includes PNG encode into memory**, measured to be ~5 % of the total (BestSpeed
  comparison), so the raster-bound conclusion holds.
- **Typography judgement is partly aesthetic.** The ink/bbox numbers are objective; "looks better" is
  my reading of two crops, and the test font is not a display face.

## 11. Reproduction

```bash
cd spikes/rendering

# build
go build -o bin/canvas.exe ./canvas
go build -o bin/chrome.exe ./chrome

# 90-frame benchmark (≈68 s canvas, ≈60 s chrome)
./bin/canvas.exe -frames 90 -out out/canvas
./bin/chrome.exe -frames 90 -out out/chrome      # needs Chrome at the path in chrome/main.go

# correctness probes and A/B diff (per-region table)
go run ./probe -a out/canvas/frame_030.png
go run ./probe -a out/canvas/frame_030.png -b out/chrome/frame_030.png

# cross-process determinism: run twice, compare "frame45_hash" in metrics.json
```

`out/*/metrics.json` contains every per-frame sample, so the tables above can be regenerated without
re-running the render.

**Provenance:** no files outside `spikes/` were modified; Azeru was untouched; nothing was added to
Newton's production packages.
