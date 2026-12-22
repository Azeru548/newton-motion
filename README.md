# Newton

Newton is a local, agent-agnostic motion-design system. It learns from reference
videos, turns their measured patterns into cited creative direction and
storyboards, renders video with FFmpeg, checks the result, and exports it.

The product is one Go binary with a pure-Go SQLite store. It does not require
CGO. FFmpeg and FFprobe must be on `PATH` for video work.

## Build and verify

```bash
gofmt -l internal cmd
CGO_ENABLED=0 go build ./...
go vet ./...
go test -count=1 ./...
```

Optional live tests:

```bash
# Needs an installed OpenCode CLI and network access to a model.
NEWTON_TEST_OPENCODE=/path/to/opencode go test -count=1 ./internal/agents -run TestOpenCodeLiveIntegration -v

# Needs headless Chrome for the optional browser renderer.
NEWTON_TEST_CHROME=1 go test -count=1 ./internal/raster -run TestChromeBackendWhenAvailable -v
```

## Quick start

```bash
newton init demo
newton doctor
newton brief set --product "Newton" --audience "Design teams" \
  --objective "Launch" --key-message "Faster motion work" --duration 15 --format 16:9
newton ref add /path/to/reference.mp4
newton search "fast text reveal"
newton knowledge extract <ref-id>
newton direct
newton storyboard generate
newton storyboard show
newton storyboard approve --actor human:you
newton render --mode final
newton qa run
newton output export <render-id> --path out/final.mp4
```

LLM steps need a configured model provider. Terminal-agent and orchestration
steps need a configured agent. See `NEWTON_PHASE_6A_PROVIDERS_AGENTS.md`.

## Surfaces

- **CLI** (`newton ...`): the main human and script interface. Run `newton --help`.
- **MCP** (`newton mcp`): newline-delimited JSON-RPC over stdio. It exposes
  tools for projects, references, analysis, search, briefs, direction,
  storyboards, approvals, renders, durable jobs and doctor, plus resources
  (`newton://...`) and workflow prompts. Heavy tools (`reference.add`,
  `analysis.start`, `direction.propose`, `storyboard.generate`, `render.start`)
  return a job id; poll `job.status`, list with `job.list`, cancel with
  `job.cancel`, and pass a progress token to receive progress notifications.
  `newton schema tools --json` exports the same JSON input schemas.
- **TUI** (`newton tui`): a terminal dashboard with four screens (references,
  storyboards, renders, doctor), detail views for stages/scenes, render output
  and an approval diff. `approve` and `reject` show the diff and wait for explicit
  confirmation.

## Configuration

Newton reads `~/.newton/config.toml` by default. Use `--config` or `--home` to
override paths, and `--project` to select a project. Model providers live under
`[providers.<id>]`; role mappings live under `[roles]` (`plan`, `extract`, and
others). Legacy `[llm]` configuration stays supported. Agent processes are
configured under `[agents.<name>]` with `kind = "command"`, `"arg"` or
`"opencode"`. Hosted embeddings use `[embed]` (`base_url`, `model`, `dim`,
optional `api_key_env`, `revision`, `timeout_ms`); without it Newton uses its
deterministic hash embedder.

Environment variables use the `NEWTON_` prefix. Provider keys belong in the
environment or a secret-free config reference, never in commits.

## Current limitations

- Search defaults to an in-process exact cosine scan over a deterministic hash
  embedder, now fused with FTS5 BM25 via reciprocal-rank fusion. Set `[embed]`
  to use an OpenAI-compatible embeddings endpoint; `index.vector_backend =
  "vec0"` selects the optional sqlite-vec adapter (ADR-003 keeps `exact` as the
  default because `vec0` is slower at 20k rows).
- Hosted embeddings were tested against a local HTTP server, not a live hosted
  endpoint. The same applies to the LLM adapter; a real OpenCode process was
  tested against its built-in free model.
- MCP jobs are persisted in the `job` table and emit progress while the server
  process is alive. On stdio EOF/cancel, running jobs are canceled rather than
  left for a separate worker.
- The TUI is a line-driven terminal interface with four screens and approval
  confirmation, not a full-screen Bubble Tea application.
- Terminal-agent workspace checks are integrity boundaries, not an OS sandbox.
- Agent process cancellation is cooperative; hard process kill is not used.

## Documents

- `NEWTON_ARCHITECTURE.md`: target architecture and decisions.
- `NEWTON_HANDOVER.md`: current state and handover notes.
- `NEWTON_PHASE_6A_PROVIDERS_AGENTS.md`: provider and agent setup.
- `NEWTON_PHASE_6B_ORCHESTRATION.md`: orchestration workflow and security boundaries.
- `NEWTON_PHASE_0_PLAN.md`, `NEWTON_AZERU_AUDIT.md`, and spike notes: historical context.
