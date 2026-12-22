# Newton Phase 6B — Orchestration

Phase 6B adds a typed orchestration layer on top of Phase 6A's provider registry
and terminal-agent execution. Newton remains the orchestrator and source of
truth: model providers do structured reasoning, terminal agents do bounded
file/creative work inside an explicit workspace, and deterministic validation,
storyboard approval, rendering and QA stay in Newton's pipeline.

## Architecture

- **Domain model** (`internal/domain/orchestration.go`): `TaskID` (`tsk_…`),
  task definitions, typed inputs, lifecycle statuses, failure classes, result,
  validation, review, artifact, event, and `TaskContract` types.
- **Use cases** (`internal/app/orchestration.go`): submit, select, run, advance,
  cancel, retry, accept, reject, list/show/history/artifacts.
- **Workflow integration** (`internal/app/orchestration_workflow.go`):
  `RunProductionWorkflow` runs brief → direction → storyboard → approval gate →
  optional delegated task → render → QA → optional refinement → validation →
  export.
- **Durability** (`internal/store/sqlite/schema/0007_orchestration.sql`,
  `orchestration_repo.go`): SQLite is the system of record. Task bodies are
  canonical JSON; events are append-only; accepted artifacts are stored in a
  dedicated table written only by `AcceptTask`. Agent runs also reuse Phase 6A
  audit records under `<home>/agent-runs/`.
- **CLI** (`internal/iface/cli/orchestrate.go`): `newton orchestrate …`.
  Existing commands are unchanged.

## Task types and routing

| Type | Target | Role / required capabilities | Expected outputs | Approval |
| --- | --- | --- | --- | --- |
| `creative.direction` | provider | role `plan`, `structured-output` | `json` | auto after validation |
| `creative.interpret` | provider | role `extract`, `structured-output` | `json` | auto after validation |
| `asset.create` | agent | `file-edits`, `workspace-write` | `files`, `workspace-changes` | human |
| `asset.modify` | agent | `file-edits`, `workspace-write` | `files`, `workspace-changes` | human |
| `script.generate` | agent | `file-edits`, `shell`, `workspace-write` | `files`, `workspace-changes` | human |
| `component.build` | agent | `file-edits`, `shell`, `workspace-write` | `files`, `workspace-changes` | human |
| `creative.production` | agent | `file-edits`, `workspace-write` | `files`, `workspace-changes` | human |

Provider tasks resolve their role from input `role` or the task definition via
`[roles]` and check provider capabilities before submission. Agent tasks use an
explicit `--agent` when given, otherwise they read `[agents.<name>]` `task_types`
and `capabilities` plus adapter capabilities (file edits, shell, permissions)
and choose the lexicographically first matching configured agent. Nothing in
orchestration names OpenCode or another specific agent product.

## Inputs and task contracts

Agent input (`DelegationInput`):

```json
{
  "instructions": "Create a hero SVG asset.",
  "asset_id": "hero",
  "asset_kind": "image",
  "primary_output": "hero.svg",
  "expected_files": ["hero.svg"],
  "constraints": ["no neon colors"]
}
```

Provider input (`ProviderTaskInput`):

```json
{"prompt": "Propose a creative direction.", "required_keys": ["name", "decisions"]}
```

Provider output is validated against typed domain contracts, not only required
keys: `creative.direction` must decode as a strict `DirectionProposal` that
passes `ValidateProposal` and cites only stored recipes, patterns and
primitives; `creative.interpret` must decode as a strict `MotionInference`
whose claims cite real project segments with valid ranges, kinds and
confidence. Unknown fields and fabricated evidence fail validation.

Before execution Newton builds a `TaskContract` from stored facts only:
project brief and constraints, references, segments, observations with
citations and time ranges, and promoted recipes. The contract carries a fixed
authority statement: agents may cite Newton evidence, not invent it. The
contract SHA-256 and provenance counts/citations are stored in the task result.

## Validation, review and production isolation

- Provider responses must be JSON objects with every requested top-level key
  and must satisfy the typed domain contract for their task type. Valid
  responses are accepted automatically; invalid ones fail with
  `failure_class=validation`.
- Agent runs snapshot the workspace before and after execution (regular files
  only, bounded counts/sizes). `validation.changes` lists created, modified and
  deleted files. Every declared expected file must exist, be a regular file,
  stay inside the workspace, be non-empty and within the size limit. Image and
  logo outputs are checked for real image content (`png`, `jpeg`, `gif`,
  `webp`, basic `svg`).
- A valid agent output stops in `awaiting_approval`. Only
  `newton orchestrate accept --actor <who>` changes it to `accepted`; before
  writing anything, Newton re-hashes every expected file and refuses if bytes
  changed since validation.
- Accepted primary asset outputs are installed atomically to
  `<home>/assets/<project>/<asset_id>.<ext>`. Replacing a different existing
  asset requires `--replace`. Rejected, pending or failed workspace files are
  never copied into the asset store and are not accepted artifacts. A failed
  acceptance transaction rolls the install back. At render time, an asset
  with an accepted artifact must resolve to its installed path and match the
  accepted SHA-256 and size; tampering or an unapproved same-id file fails the
  render, and the manifest records the accepted task ID.
- The workflow never renders before an approved storyboard and never renders
  when a delegated task is awaiting approval or failed.
- Every state change appends an event to the task history. Agent process audit
  records remain in `<home>/agent-runs/<run_id>.json`.

## Lifecycle, retries, timeout and cancellation

Statuses: `pending → running → awaiting_approval → accepted | rejected`,
with `failed`, `timed_out` and `canceled` as terminal failure states. Explicit
retry returns `failed`, `timed_out`, `canceled` or `rejected` to `pending`
while attempts remain. Accepted tasks are terminal.

- `max_attempts` is 1–5 (default 2). `retry_on` lists failure classes
  (`transient`, `timeout`, `exit`, `validation`, `start_failed`, `canceled`,
  `config`). No automatic retry happens unless a class is listed.
- Task `timeout_ms` overrides the per-type default. A timeout records
  `timed_out` and `failure_class=timeout`.
- Canceling `pending` or `awaiting_approval` is immediate. Canceling `running`
  writes a cancel marker that the execution goroutine polls; the final state
  is `canceled` with `failure_class=canceled`.
- Dependencies must be `accepted` before a task can run. `advance` runs ready
  pending tasks deterministically, oldest first, and reports waiting, blocked
  and failed tasks.

## CLI examples

```bash
newton orchestrate types

# Provider direction task (requires [roles] plan)
newton orchestrate submit --type creative.direction --input direction-input.json
newton orchestrate run tsk_01...
newton orchestrate show tsk_01...

# Agent asset task with explicit workspace
newton orchestrate submit --type asset.create --title "Hero asset" \
  --workspace /path/to/workspace --input asset-input.json
newton orchestrate run tsk_02...
newton orchestrate pending
newton orchestrate accept tsk_02... --actor human:alice --notes "approved"
# or: newton orchestrate reject tsk_02... --actor human:alice --notes "wrong"
newton orchestrate artifacts
newton orchestrate history tsk_02...
newton orchestrate cancel tsk_02... --reason "changed mind"
newton orchestrate retry tsk_02...
newton orchestrate advance

# Integrated workflow with optional delegation
newton orchestrate workflow --delegate-type asset.create \
  --delegate-input asset-input.json --workspace /path/to/workspace \
  --width 480 --height 270 --export out.mp4
```

The workflow reports `awaiting_storyboard_approval` or
`awaiting_task_approval` and stops without rendering when a gate is open.
Use `newton storyboard approve …` and `newton orchestrate accept …` to pass the
gates, then re-run `workflow` (optionally with `--task <accepted-task-id>`).

## Security boundaries

Phase 6A boundaries are preserved: agents get an explicit workspace validated
by `agents.ValidateWorkspace` (never the state directory), prompts are passed
as a single argument or stdin with no shell interpolation, agent output and
execution time are bounded, audit records redact secrets, and orchestration
never grants access to credentials or state files. Path validation and
workspace snapshots are integrity checks, not an OS sandbox: the configured
agent process runs with the user's OS permissions.

## Tests

- `internal/app/orchestration_test.go` covers provider validation and auto
  acceptance, typed provider rejection, reference/constraint provenance,
  deterministic routing, task type and capability rejection, dependencies and
  blocked tasks, bounded auto retry, explicit retry, timeout, running/pending
  cancel, workspace change inspection, missing/invalid/symlink outputs, tamper
  detection, accept/reject, asset installation isolation, workflow approval
  gates and a full render/QA/export workflow (when FFmpeg is present).
- `internal/app/production_e2e_test.go` runs the Phase 6C reference-to-export
  workflow with two real FFmpeg reference clips: ingest and analysis, pattern
  and recipe extraction, evidence retrieval, reference-grounded direction,
  typed storyboard and approval, delegated asset creation, rejection,
  acceptance, accepted-asset tamper detection, deterministic render, QA
  failure and bounded refinement, validation, export and provenance chain
  checks. It skips when FFmpeg is unavailable.
- `internal/iface/cli/orchestrate_test.go` runs the CLI end-to-end with a
  helper-process agent and the real SQLite store.
- `internal/agents/agents_test.go` includes an opt-in live OpenCode test
  (`NEWTON_TEST_OPENCODE=/path/to/opencode`), which creates a workspace file,
  parses the JSON event stream, and checks process metadata.
- `internal/config/provider_agent_test.go` checks the new agent
  `capabilities` and `task_types` configuration and validation.
- Phase 0–6A tests remain in place and run unchanged.

## Limitations

- Provider output typed validation covers every provider task type currently
  defined: `creative.direction` and `creative.interpret`. Agent task outputs
  are validated through workspace snapshots and expected-file checks.
- A real OpenCode 1.19.6 process was verified live against OpenCode's built-in
  free model. Live hosted model-provider execution still requires credentials
  and an endpoint; the HTTP adapter is covered by local server tests.
- Running-task cancellation relies on cooperative polling and the adapter
  honoring context cancellation; a hard process kill is not used.
- Workspace snapshots hash regular files up to bounded limits and skip `.git`
  and non-regular entries.
- Asset content checks for audio/video verify existence, size and hashing;
  codec probing remains the renderer/QA stage's job.
- Orchestration uses the real system clock in the CLI; tests inject a fixed
  clock.
