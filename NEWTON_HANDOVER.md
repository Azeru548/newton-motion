# Newton — Handover Document

**Audience:** the engineer taking over this repository.
**Updated:** 2026-12-22.
**Status in one line:** the CLI reference-to-export workflow is implemented and
tested; hybrid FTS5 + vector search, hosted embedding config, optional `vec0`,
asynchronous MCP jobs/resources/prompts and a four-screen TUI are implemented.
Real OpenCode execution and SVG image rendering were verified; a live hosted
model endpoint remains the main open verification item.

This document replaces the earlier Phase 1 handover. The architecture remains
in `NEWTON_ARCHITECTURE.md`; product phases 0–6C are built in Git history.

---

## 1. What Newton is

Newton is a local-first, agent-agnostic motion-design system. It ingests
reference videos, measures deterministic facts about each shot, builds a
searchable library, and turns retrieved evidence into cited creative direction,
an approved storyboard, rendered video, QA findings, refinements and an exported
output.

It ships as one Go binary with a pure-Go SQLite store. FFmpeg and FFprobe are
external tools used for video work. The domain, ports and application layers stay
separate; transports are thin.

## 2. Current implementation

Implemented:

- **Reference pipeline:** import, probe, proxy, shot detection, keyframes,
  motion/palette/framing/text/audio analysis, pattern and recipe extraction,
  search and citations.
- **Creative pipeline:** brief validation, cited direction generation, typed
  storyboard generation, approval/rejection bound to the content hash, and
  production preparation.
- **Production:** deterministic canvas renderer (PNG, JPEG and SVG image
  layers), optional headless Chrome renderer, FFmpeg encoding, QA checks,
  bounded refinement, validation and export.
- **Providers and agents:** OpenAI-compatible provider clients for roles such as
  `plan`/`extract`; terminal agents of kind `command`, `arg` and `opencode`;
  credential redaction; bounded output and logs.
- **Orchestration:** typed provider tasks, delegated agent tasks with explicit
  workspaces, snapshots, expected-file validation, human acceptance, atomic
  asset installation, tamper checks, retries, cancellation and audit history.
- **Integrated workflow:** reference evidence → direction → storyboard →
  approval gate → optional delegated asset gate → render → QA → refinement →
  validation → export.
- **CLI:** `version`, `init`, `doctor`, `config`, `ref`, `analyze`, `search`,
  `knowledge`, `primitive`, `recipe`, `brief`, `direct`, `storyboard`, `render`,
  `qa`, `refine`, `production`, `output`, `agent`, `orchestrate`.
- **Search:** hybrid retrieval fuses exact (or optional `vec0`) vector ranking
  with FTS5 BM25 using reciprocal-rank fusion after SQL/Go filters resolve the
  candidate id set. `[embed]` configures an OpenAI-compatible embeddings
  endpoint; absent it, the deterministic hash embedder is used. Embedder
  identity keys rows so old models are not mixed.
- **MCP:** `newton mcp` serves newline-delimited JSON-RPC over stdio with tools
  for projects, references, analysis, search, briefs, direction, storyboards,
  approvals, renders, durable jobs and doctor; resources (`newton://...`) and
  workflow prompts; asynchronous job creation/status/list/cancel and progress
  notifications. `newton schema tools --json` exports tool schemas.
- **TUI:** `newton tui` has four screens (references, storyboards, renders,
  doctor), detail views (stages/scenes, storyboard approval diff, render
  output/manifest) and confirmation-gated approve/reject actions.

## 3. Verification and tests

Run:

```bash
gofmt -l internal cmd
CGO_ENABLED=0 go build ./...
go vet ./...
go test -count=1 ./...
```

Targeted tests:

- `TestPhase6CReferenceToExportWorkflow` runs the full reference-to-export
  workflow with two real FFmpeg reference clips. It skips if FFmpeg is missing.
- `TestCanvasRendersSVGImages` checks SVG image decoding and painting.
- `TestMCPStdioInitializeToolsAndBrief` checks MCP initialize, tools/list,
  tools/call, brief storage and search.
- `TestMCPResourcesPromptsAndAsyncJobProgress` checks resources, prompts,
  durable job creation, idempotent retry and progress notifications.
- `TestTUIShowsScreensAndQuits` and `TestStoryboardDetailShowsApprovalDiff`
  check TUI screens, clean quit and the storyboard diff view.
- `TestOpenAIEmbedOrdersAndNormalisesVectors` and
  `TestConfiguredHostedEmbedderDrivesSearchAndDelete` cover hosted embeddings
  against a local HTTP test server.
- `TestSearchUsesFTSHybridWhenVectorsAreAbsent` and
  `TestSearchWithVec0Backend` cover FTS hybrid and the optional vec0 adapter.
- `internal/index/fts` and `internal/index/vec0` have focused adapter tests.
- `TestOpenCodeLiveIntegration` is opt-in. Set `NEWTON_TEST_OPENCODE` to an
  installed `opencode` executable. It runs a real OpenCode process, asks the
  model to create a workspace file, checks the file, parses JSON events and
  records process metadata.
- `TestChromeBackendWhenAvailable` is opt-in with `NEWTON_TEST_CHROME=1`.

Live verification performed on 2026-12-22:

- OpenCode CLI `1.19.6` installed locally under `/tmp/opencode-install` for the
  test. `NEWTON_TEST_OPENCODE=/tmp/opencode-install/node_modules/.bin/opencode
  go test -count=1 ./internal/agents -run TestOpenCodeLiveIntegration -v`
  passed against OpenCode's built-in free model. The adapter created a workspace
  file, parsed JSON events and returned the expected result.
- `go test -count=1 ./internal/raster -run TestCanvasRendersSVGImages -v`
  passed.
- The full verification gate was run after the changes in this handover.

Not verified:

- No live hosted LLM endpoint was tested because no provider credentials were
  available in the environment. The OpenAI-compatible HTTP adapter has local
  HTTP server tests. Before a pilot, run one direction/storyboard flow against
  the intended hosted model.

## 4. Configuration

- Config file: `~/.newton/config.toml`; override with `--config` or `--home`.
- Providers: `[providers.<id>]`; roles: `[roles]` (`plan`, `extract`, and other
  configured roles). Legacy `[llm]` remains supported.
- Agents: `[agents.<name>]` with `kind` set to `command`, `arg` or `opencode`.
  OpenCode uses
  `opencode run --format json --dir <workspace> [-m provider/model] [--auto] <prompt>`.
  `--auto` is passed only for explicit workspace-write tasks with auto-approve.
- Embeddings: `[embed]` with `base_url`, `model`, `dim`, optional
  `api_key_env` (default `OPENAI_API_KEY`), `revision` and `timeout_ms`. Without
  `base_url` the hash embedder is used. `index.vector_backend` is `exact`
  (default) or `vec0`.
- Provider keys are supplied by environment or configuration references. Agent
  processes receive a small allowlisted environment and do not inherit provider
  keys.
- State lives under the Newton home directory. Workspaces must be explicit and
  cannot be the state directory or filesystem root.

## 5. Known limitations and next priorities

1. **Hosted endpoints are tested locally only.** Hosted embeddings and LLM
   chat share HTTP adapter tests against local servers. No live hosted embedding
   endpoint or LLM endpoint was verified in this environment. A real OpenCode
   process was tested against its built-in free model.
2. **MCP jobs are single-process.** Jobs are durable rows in `job` with
   progress/result, but execution belongs to the running `newton mcp` process;
   shutdown cancels running jobs rather than handing them to a separate worker.
   The tool set also remains smaller than the full §12.2 table.
3. **TUI is line-driven.** It has four screens, detail views and
   confirmation-gated approvals with a diff, but it is not a full-screen Bubble
   Tea/lipgloss application.
4. **Larger MCP tool surface.** Recipe preview, storyboard patch/validate and
   evaluation/refinement job tools from §12.2 are still absent.
5. **Agent isolation is a workspace boundary, not an OS sandbox.** Cancellation
   is cooperative and does not hard-kill a process.
6. **SVG support is basic.** The canvas renderer now decodes and rasterizes SVG
   images used by image layers. Complex SVG features (external resources,
   advanced filters, fonts) are not guaranteed.
7. **Documentation drift risk.** `NEWTON_ARCHITECTURE.md` is a design target,
   not a status report. Use this handover and `README.md` for current state.

Recommended pilot sequence:

1. Configure one hosted provider and one terminal agent in a clean home.
2. Run `newton doctor`.
3. Run the OpenCode live test if OpenCode is the chosen agent.
4. Run one reference import → direction → storyboard approval → render → QA →
   export flow.
5. Test MCP with the intended client and `newton schema tools --json`.
6. Only then expand search embeddings or asynchronous MCP jobs.
