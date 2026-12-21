# Phase 6A — model providers and terminal agents

This document covers the two external boundaries added in Phase 6A. They are
deliberately separate:

| Boundary | Port | What it can do |
|---|---|---|
| Model provider | `ports.LLM` | Text/vision completion. Newton owns the request and validates the response. |
| Terminal agent | `ports.Agent` | A child process that may edit its assigned workspace. Newton owns the invocation and audits the result. |

A terminal agent is **not** a trusted source of production changes. Its stdout,
proposed patches and exit status are inputs to review, never a bypass of
analysis, SceneGraph validation, approval, rendering or QA.

---

## 1. Model providers

### Configuration

`[providers.<id>]` defines one provider instance. A provider ID is a flat name
(letters, digits, `_`, `-`; no dots or whitespace).

```toml
[providers.local]
kind = "openai-compatible"          # default, and the only implemented kind
base_url = "http://127.0.0.1:11434/v1"
model = "qwen3"                     # default model for this instance
timeout_ms = 30000
headers = { "X-Tenant" = "newton" } # optional extra request headers

[providers.hosted]
base_url = "https://api.example.com/v1"
api_key_env = "EXAMPLE_API_KEY"
timeout_ms = 120000
```

- `base_url` must include the API version; the adapter appends
  `/chat/completions`.
- `api_key_env` names the environment variable that holds the key. The key is
  read only when a role resolves, never stored in the config.
- `timeout_ms` is per request; `0` uses the 120-second default.
- `headers` are applied to every request from this instance. They are copied
  into the client at construction and are never logged.

### Roles

`[roles]` maps a Newton role to `provider/model`. Everything after the first
slash is the model, so `local/org/qwen3` is provider `local`, model
`org/qwen3`.

```toml
[roles]
plan = "local/qwen3"
extract = "hosted/small-vision"
```

- `plan` is used by the creative planner.
- `extract` is used by the motion interpreter.
- Any other role is available to code that asks the registry for it; it must
  be configured explicitly.
- If `plan` or `extract` has no `[roles]` entry, the legacy `[llm]` section is
  used, as described below.

### Legacy `[llm]` compatibility

Existing configurations keep working. `[llm]` is read as an implicit provider
named `openai`:

```toml
[llm]
base_url = "http://127.0.0.1:1234/v1"
model = "local-model"
api_key_env = "OPENAI_API_KEY"
timeout_ms = 120000
```

- If `plan` or `extract` is unbound, it resolves to `openai/<llm.model>`.
- An explicit `[providers.openai]` wins field by field over `[llm]`; fields it
  does not set fall back to the legacy section.
- `NEWTON_LLM_BASE_URL`, `NEWTON_LLM_MODEL`, `NEWTON_LLM_API_KEY_ENV` and
  `NEWTON_LLM_TIMEOUT_MS` override the legacy section. These environment
  variables previously did not work because `llm.*` was missing from the
  config type table; that is fixed.

### Credentials

- A key is required when `api_key_env` was explicitly configured **and** the
  endpoint is not loopback (`localhost`, `127.0.0.1`, `::1`).
- A missing key is a typed `config` error that names the variable and the
  provider; it is reported when the role is resolved, not at startup.
- A local endpoint may omit `api_key_env` entirely and run keyless.
- A resolved key is registered with `internal/obs` so it is redacted from logs
  and agent audit records.
- Provider keys are **never** placed in a terminal agent's environment. The
  process layer builds a small allowlist (`PATH`, `HOME`, locale, temp paths,
  Windows profile paths) plus variables explicitly configured for that agent.

### Adding a provider adapter

The registry currently constructs only `openai-compatible` clients. To add
another wire protocol:

1. Implement `ports.LLM` (and optionally `ports.LLMStreamer`) in a new package
   under `internal/llm/`.
2. Teach `validateProvider` and `Registry.Resolve` to construct it for a new
   `kind`.
3. Keep request/response values in `ports`; do not leak transport types into
   `app` or `domain`.
4. Add a conformance test that exercises capabilities, credentials, timeout
   and redaction.

---

## 2. Terminal agents

### Configuration

```toml
[agents.opencode]
kind = "opencode"
executable = "opencode"             # bare name (PATH) or absolute path
args = []                           # extra arguments before the prompt
env = { OPENCODE_CONFIG = "/home/me/.config/opencode.json" }
timeout_ms = 300000
max_output_bytes = 1048576
permissions = "workspace-write"     # read-only | workspace-write
model = "provider/model"            # optional default
prompt_via = "stdin"                # stdin | arg (opencode uses arg)

[agents.local]
kind = "command"
executable = "/usr/local/bin/my-agent"
args = ["--json"]
prompt_via = "stdin"
permissions = "read-only"
```

- `kind = "command"` is a generic adapter: stdin receives the task, stdout and
  stderr are captured, and the exit code is preserved.
- `kind = "opencode"` invokes the verified OpenCode CLI shape:
  `opencode run --format json --dir <workspace> [-m provider/model] [--auto] <prompt>`.
  The adapter concatenates JSONL `text` parts into `output` while retaining raw
  stdout.
- `executable` must be a bare command or an absolute path. Relative paths such
  as `./agent` are rejected before execution.
- `env` may not override process-control variables (`PATH`, `HOME`,
  `LD_PRELOAD`, `LD_LIBRARY_PATH`, `DYLD_INSERT_LIBRARIES`, `NODE_OPTIONS`).
- `permissions` is the adapter's declared request. `read-only` is the default.
  It is **not** an OS sandbox; a `command` adapter can still write anywhere the
  user can. Only pass `workspace-write` to an executable you trust.
- `auto_approve` is only honored by the OpenCode adapter: when the task also has
  `workspace-write`, it adds OpenCode's `--auto` flag. It is false by default and
  never applies to a read-only task.
- `max_output_bytes` bounds each captured stream independently (default 1 MiB).
  Output beyond the limit is discarded, the stream is marked truncated, and the
  process is allowed to finish so the exit status remains meaningful.
- `timeout_ms` defaults to 5 minutes. A per-task timeout overrides it. Values
  above 30 minutes are rejected.

### Discovery and invocation

```bash
newton agent list
newton agent run --name opencode --workspace /path/to/worktree --task "Fix the failing test"
newton agent runs --limit 10
newton agent show agr_...
```

`agent list` reports availability, resolved path and a best-effort version
from `executable --version`. A missing executable is reported, not guessed.

`agent run` requirements:

- `--name` selects a configured agent.
- `--workspace` is mandatory. If omitted, the agent's configured
  `working_dir` is used; if that is also empty, the run is rejected.
- The workspace is resolved through symlinks. The filesystem root, the
  agent-state directory (`<home>/agent-runs`) and any directory containing it
  are rejected.
- `--task` and `--task-file` are mutually exclusive. A task file containing a
  JSON object with `task` and `context` is unpacked; otherwise its bytes are
  the task text.
- `--context` must be valid JSON and is bounded with the task (256 KiB total
  for either field).
- `--permission` overrides `permissions` for this run only.
- `--env KEY=VALUE` adds an explicitly approved variable for this run.
- `--timeout` overrides the configured timeout for this run.

The child runs with `Setpgid` on Unix, so timeout or cancellation kills the
whole process group rather than leaving helpers behind. Windows has no portable
process-group kill; grandchildren can outlive the parent.

`command` agents receive the task on stdin; `arg` agents receive it as the last
argument. OpenCode always receives the prompt as an argument and rejects prompts
over 64 KiB (the POSIX single-argument limit).

### Results and audit records

`agent run` returns:

```json
{
  "ok": true,
  "data": {
    "result": {
      "run_id": "agr_...",
      "agent": "opencode",
      "kind": "opencode",
      "status": "succeeded",
      "exit_code": 0,
      "stdout": "...",
      "stderr": "",
      "workspace": "/path/to/worktree",
      "permission": "workspace-write",
      "env_keys": ["OPENCODE_CONFIG"],
      "started_at": "...",
      "finished_at": "...",
      "duration_ns": 123
    },
    "record_path": "<home>/agent-runs/agr_....json"
  }
}
```

Statuses are `succeeded`, `failed`, `timed_out`, `canceled` and `start_failed`.
A non-zero exit is a normal result, not a CLI error; starting the process and
configuration problems are errors.

Every run writes one JSON record under `<home>/agent-runs/` before returning.
The record contains:

- run ID, agent, kind, version, status, exit code;
- the redacted command, workspace and permission;
- the task SHA-256 and optional context SHA-256;
- environment variable **names** only, never values;
- redacted stdout/stderr, truncation flags and parsed output;
- start/finish times.

Records are append-only files and can be read with `newton agent show`. They are
not a database and are not garbage-collected by this phase.

### Safety boundary

This phase provides a **path and process boundary**, not OS-level isolation:

- No shell is used; arguments are passed as an argv list.
- Provider keys and `NEWTON_*` control variables are not inherited.
- Output is bounded and redacted.
- A workspace must be explicitly assigned; it cannot be the state directory or
  a parent of it.
- There is no automatic acceptance, patch application or merge. A caller must
  inspect the output and validate any proposed change through the normal
  analysis/SceneGraph/approval/render/QA pipeline.
- A `command` agent runs with the user's OS permissions. Use `read-only` unless
  you trust the executable to modify the workspace. Containers, VMs and
  filesystem ACLs are the real sandboxes and are outside this phase.

### Adding an agent adapter

1. Implement `ports.Agent` (`Run`, `Kind`, `Capabilities`).
2. Register the kind in `internal/agents/registry.go` and validate its config.
3. Use `runProcess` for execution; do not start processes anywhere else.
4. Bound the prompt and output, preserve the exit code, and honor
   `ports.AgentTask.Permission`.
5. Add tests for success, non-zero exit, timeout, cancellation, output limits,
   environment isolation and malformed structured output.

---

## 3. Verification

The Phase 6A tests cover:

- provider/role/agent config decoding and validation;
- `NEWTON_LLM_*` environment precedence;
- multiple provider instances and role resolution;
- legacy `[llm]` fallback;
- typed missing-credential and missing-role errors;
- key registration with the redactor;
- generic completion headers, JSON response format and usage;
- process success, non-zero exit, timeout, cancellation and output limits;
- controlled environment and workspace boundaries;
- OpenCode argv construction and JSONL event parsing;
- audit record round-trip and redaction;
- CLI `agent run` end to end with a real helper process.

OpenCode `1.19.6` was verified for `--version` and `run --help`; a live model
run was not completed because the environment had no usable network/model
endpoint. Treat the adapter as interface-verified, not end-to-end verified
against a live OpenCode model.
