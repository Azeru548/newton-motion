# Newton — Phase 0 spikes

Two isolated prototypes that test the architecture's riskiest decisions before any production code is
written. Neither module is imported by Newton; each has its own `go.mod`.

| Spike | Question | Verdict | Report |
|---|---|---|---|
| A — rendering | pure-Go canvas vs headless Chrome | canvas default, Chrome optional; gap is typography only | `../NEWTON_SPIKE_RENDERING.md` |
| B — vectors | `modernc.org/sqlite` + `sqlite-vec` at 20k × 768 | **`vec0` fails the gate** (p95 242 ms vs 100 ms); exact scan passes at 43 ms | `../NEWTON_SPIKE_VECTOR.md` |

Decisions and the exact edits `NEWTON_ARCHITECTURE.md` needs: `../NEWTON_SPIKE_DECISIONS.md`.

## Environment used for the recorded results

- Windows, `windows/amd64`, 4 logical cores, Go 1.27.2
- Chrome 158.0.8127.88 at `C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`
- `modernc.org/sqlite` v1.63.0 (bundles sqlite-vec v0.1.9)
- `tdewolff/canvas` v0.0.0-20261118111642-891200a8cf2b
- `CGO_ENABLED=0` for every build

## Quick start

```bash
# rendering (≈68 s canvas, ≈60 s chrome for 90 frames)
cd rendering
go build -o bin/canvas.exe ./canvas && go build -o bin/chrome.exe ./chrome
./bin/canvas.exe -frames 90 -out out/canvas
./bin/chrome.exe -frames 90 -out out/chrome
go run ./probe -a out/canvas/frame_030.png -b out/chrome/frame_030.png

# vectors (≈72 s insert + benchmarks)
cd ../vector
CGO_ENABLED=0 go build -o bin/vector.exe .
./bin/vector.exe -n 20000 -dim 768 -queries 200 -out out/full
```

Each run writes `metrics.json` next to its frames, so the reports can be regenerated without
re-rendering.

## Notes for anyone extending these

- The Chrome spike speaks raw CDP over one WebSocket; `Runtime.evaluate` results are wrapped in a
  `{result:{value}}` object, which is the easiest thing to get wrong.
- `--disable-features=CalculateNativeWinOcclusion` was required for `Page.captureScreenshot` to return
  on this machine at all.
- With `SetMaxOpenConns(1)`, querying `*sql.DB` inside an open write transaction deadlocks — read
  first, then `Begin`.
- `canvas.Face(size)` takes **points**, not millimetres; the canvas is rasterised at 1 px/mm, so px→pt
  is `×72/25.4`.
- canvas resolves gradient coordinates in the **path's local space** (i.e. subtract the `DrawPath`
  origin), which the documentation does not say.
