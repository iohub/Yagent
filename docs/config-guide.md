# Yagent Configuration Guide

> **Scope**: the user-facing reference for `config.toml` (schema v2) — the loaded file, the setup wizard,
> the provider resolution chain, failover, every section, and scenario examples. Related deep dives:
> [anthropic-config.md](./anthropic-config.md) · [llm-fallback-config.md](./llm-fallback-config.md) ·
> [ptc-design.md](./ptc-design.md) · [deferred-tools-design.md](./deferred-tools-design.md) ·
> [otel-remote-export-design.md](./otel-remote-export-design.md).
>
> **Schema v2.** The TOML surface was rebuilt around `[llm]`, `[agent]` and `[compression]`: provider
> definitions, per-agent / per-tool selection, routing and codeseek form one `[llm]` tree, the two old
> YOLO booleans became one `[agent] yolo_mode` enum, `[enhanced_commander]` became `[compression] level`.
> `internal/config/raw.go` is the field-by-field definition; `config/config.toml` the annotated catalogue;
> `internal/config/default_config.toml` the 24-line first-run template. Every key listed here has a
> consumer in the code; keys the schema does not know are **named on every startup** (§7).

---

## 1. Configuration file basics

### 1.1 Which file is loaded — one file, no layering

Yagent reads **exactly one** TOML file — there is no merge between "user", "project" and "built-in"
layers. `getConfigPath()` in `main.go` picks the first applicable entry:

| Order | Path | Behaviour when missing |
|:-----:|------|------------------------|
| 1 | `--config` / `-c <path>` | Used verbatim; **never created**. A path that cannot be loaded is a startup failure — the wizard in TUI mode, otherwise the stderr report of §9 |
| 2 | `--profile` / `-P <name>`, or `$YAGENT_PROFILE` | `<config-dir>/<name>.toml` (see [§1.4](#14-profiles--several-complete-config-files)), generated from the embedded template when missing |
| 3 | `~/.yagent/active_profile` | Missing = "no preference" → fall through to `default`. A **corrupt** file is ignored with a `slog.Warn` |
| 4 | `default` profile → `$HOME/.yagent/config/config.toml` | Generated from the embedded template (the normal path) |
| 5 | `./config/config.toml` | Reached **only** when the home-directory lookup itself fails — never a second-tier search |

The repo's `config/config.toml` is therefore an **annotated reference catalogue**, not an active layer:
the file that actually runs is `~/.yagent/config/config.toml`, generated from
`internal/config/default_config.toml`; `template_test.go` decodes both and fails on a key the schema does
not read.

### 1.2 First-run generation

`config.EnsureConfigExists()` materialises the embedded template with an atomic write (`.tmp` then
rename) and **mode `0600`** — it may hold a literal API key. An existing file is **never** overwritten.
The template is deliberately *not* usable: its `api_key` is the placeholder `your-key`, which startup
recognises (§2.3).

### 1.3 What changes at runtime (and gets written back)

There is no hot reload: the file is parsed once at startup. A few controls change a value mid-session and
write their key back with a text-level edit that preserves comments and ordering
(`internal/config/persist.go`):

| TUI control | Key written | Effect |
|-------------|-------------|--------|
| `/model` (also Alt+M) | `[llm] use_provider`, `[llm.agents] <agent>`, `[llm.tools] <tool>` | Immediate engine re-resolution; `deepthinking` is hot-swapped too |
| `/timeout` | `[llm] timeout` | New global per-call timeout, from the next call |
| `/route` | `[llm.routing] mode` | Switches auto-routing between `auto` and `fixed` |
| Alt+M → trace content row | `[telemetry] content` | Trace message-body level (`off` / `ref` / `full`), effective immediately |

`PersistUseProvider` still accepts the historical section strings its callers pass (`global.llm` /
`agents.llm.<agent>` / `tools.llm.<tool>`) and translates them to the new targets, so a write-back never
resurrects an old section name. Anything else needs a restart.

### 1.4 Profiles — several complete config files

A **profile** is one complete `config.toml`: switching profiles switches the whole file, and nothing is
merged or inherited. The built-in `default` profile is `~/.yagent/config/config.toml`; any other name
`<name>` is `~/.yagent/config/<name>.toml` (when the home-directory lookup fails, both collapse to
`./config/`).

**Selection order** (highest first): `--config` / `-c` (used verbatim; also passing `--profile` prints a
warning that it is ignored) → `--profile` / `-P <name>` (capital `P`; `-p` is `--prompt`) →
`$YAGENT_PROFILE` (an empty value counts as unset) → `~/.yagent/active_profile` → `default`.
`active_profile` holds one bare profile name and lives in `~/.yagent/` rather than
`~/.yagent/config/`, because every `*.toml` file there is treated as a profile. A missing or malformed
`active_profile` is ignored with a single `slog.Warn` — a hand-edited typo must never brick startup.
`yagent profile use default` **deletes** the file instead of writing `default`.

Profile names match `^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`; `default` and `config` are reserved. An invalid
name fails at startup with exit code 2. A missing profile file is generated from the embedded template
(0600, never overwriting), so a **typo** in a profile name yields a fresh template, not an error —
`yagent profile list` shows what actually exists.

```bash
yagent profile list                  # * marks the profile this process would use
yagent profile create work           # copies the default profile (or the template); never overwrites
yagent profile create lab --from work
yagent profile path work             # absolute path; does not check existence
yagent profile delete work           # refuses `default`; warns when deleting the active one
yagent profile use work              # what the *next* launch loads (needs work.toml to exist)
```

`default` is always listed, even before `config.toml` exists (`(not created yet — run yagent setup)`).
Inside the TUI, `:profile` opens a picker and `:profile work` switches directly; confirming does exactly
what `yagent profile use` does, says so in the footer, and needs a restart — the TUI cannot hot-swap its
config. `create` draws from `--from <name>`, then `default`, then the embedded template; it copies bytes
(comments survive) and does **not** select the new profile.

A profile carries no state: sessions, logs, memory and the browser profile stay shared under `~/.yagent/`.

---

## 2. Quick start

### 2.1 Minimal working configuration

```toml
[llm]
use_provider = "deepseek_v4_pro"

[llm.providers.deepseek_v4_pro]
model = "deepseek-v4-pro"
max_tokens = 3000
api_base_url = "https://api.deepseek.com/v1"
api_key = "sk-your-key"
```

Validation requires `[llm] use_provider`, at least one `[llm.providers.<name>]`, and — for the
**effective** provider — `model`, a non-empty `api_base_url` and a key (literal or via `api_key_env`),
with no vendor exemption (§4.1). A literal key that still reads `your-key` counts as "not filled in" and
opens the wizard (§2.3). Validation never contacts the endpoint; the wizard's probe does.

### 2.2 Switching the default provider

Set `[llm] use_provider = "local"`: everything without a `[llm.agents]` / `[llm.tools]` entry follows it.

### 2.3 The setup wizard

| Entry | Behaviour |
|-------|-----------|
| `yagent setup` | Runs the wizard on its own — no agent assembly, no MCP, no need for the current config to load. Without a terminal it refuses and points at this document |
| `/setup` in the TUI | The same wizard as a full-screen mode; refused while a task is running or a dialog is open |
| Automatically at startup | When the file was just created, when the effective provider's `api_key` is still a placeholder, or when loading/validation fails (TUI with a terminal → wizard; `--prompt` / `http` → the stderr report of §9) |

Screens: welcome → provider list → provider form → connectivity probe → default provider → first-run
choices → review & write. On the list screen: `a` add, `e`/`Enter` edit, `d` delete, `t` probe, `c`
choose the default.

| Screen | Keys written |
|--------|--------------|
| Provider form | `[llm.providers.<name>]`: `model`, `api_base_url`, `api_key` **or** `api_key_env`, `api_format`, `reasoning_effort`, `max_tokens` |
| Default provider | `[llm] use_provider` |
| First-run choices | `[agent] lang` · `[agent] yolo_mode` · `[llm.routing] mode` · `[browser] enable` · `[llm] timeout` |

- **Nothing is written until the review screen**; `q` leaves the file byte-for-byte unchanged, and the
  first failed operation stops the sequence and is named.
- The probe is a real request (one minimal completion, 30 s ceiling); on failure the provider's own error
  text is shown verbatim.
- A provider still referenced by `[llm] use_provider`, `[llm.agents]`, `[llm.tools]` or any
  `fallback_providers` **cannot be deleted** — the wizard names the reference and makes you move it.
  `temperature` is not a form field either: `0` already means "not set" (§4.1).

---

## 3. Section index

| Section | Purpose | Required |
|---------|---------|:--------:|
| `[llm]` | `use_provider`, per-call timeout, retries, in-flight cap, stream watchdog, task budget | **Yes** |
| `[llm.providers.<name>]` | Provider definitions (model, endpoint, key) | **Yes** (≥1) |
| `[llm.agents]` | Per-agent provider map (7 names) | No |
| `[llm.tools]` | Per-tool provider map (4 names, highest precedence) | No |
| `[llm.routing]` | Auto-routing mode + per-agent baselines | No |
| `[llm.codeseek]` | Built-in CodeSeek MCP server (`binary_path` only) | No |
| `[agent]` + `[agent.max_steps]` | Autonomy, language, tool-result budget, concurrency, delegation watchdog, step caps | No |
| `[tools.deferred]` | Deferred tool-schema behaviour (catalog + `load_tool`) | No |
| `[tools.ptc]` | Programmatic tool calling switch + interpreter | No |
| `[compression]` | Context compression level + its two numeric knobs (`context_compression_threshold` / `tool_result_keep_tokens`) | No |
| `[browser]` | Browser-Agent driving the external `browser-control` CLI | No |
| `[mcp]` + `[[mcp.servers]]` | Generic MCP servers (lifecycle, discovery, write policy) | No |
| `[skills]` · `[blackboard]` · `[resume]` · `[blueprint]` · `[plasma]` | Extra skill directories · note-board index · stop/resume · blueprint injection · generative agent layer | No |
| `[git_checkpoint]` | Git checkpoint / branch lifecycle | No |
| `[tui]` | TUI keybindings | No |
| `[telemetry]` | OTel trace message-body level (`content` = `off` / `ref` / `full`) | No |

---

## 4. LLM configuration

### 4.1 Provider fields

Every provider lives in `[llm.providers.<name>]`. A provider is just a base URL plus a key, so any
OpenAI-compatible endpoint works.

| Field | Type | Default | Notes |
|-------|------|---------|-------|
| `model` | string | — | Required (e.g. `qwen3-coder-plus`, `deepseek-v4-pro`) |
| `api_base_url` | string | — | Required, with no vendor exemption |
| `api_key` | string | — | Required unless `api_key_env` supplies it. A placeholder (`your-key`, `changeme`, all-`x`, …) on the effective provider counts as "not filled in" and opens the wizard (§2.3) |
| `api_key_env` | string | `""` | Name of an environment variable holding the key. Expanded into `api_key` **once, at load time**, in `validate()`; every consumer reads the same field. An unset variable fails startup naming it when that provider is the effective one, otherwise it only warns and fails if the provider is actually used. There is no general `${VAR}` interpolation |
| `temperature` | float | not sent | **`0` is treated as "not set"**: the field is a plain `float64`, so "wrote `0.0`" and "left it out" are indistinguishable |
| `max_tokens` | int | not sent | Engine-level default; a per-call override wins. The Anthropic API requires it, so an unset value falls back to 8192 |
| `reasoning_effort` | string | `""` | `low` / `medium` / `high` / `max`. openai side: passed through verbatim plus `thinking={type:enabled}`; anthropic side: mapped to `thinking.budget_tokens` (§4.6) |
| `api_format` | string | `"openai"` | `"openai"` or `"anthropic"` (native Messages API) |
| `fallback_providers` | array | `[]` | Failover list: `["other"]` or `[{ provider = "another", weight = 2 }]` (§4.5) |

`context_window` is **gone**: the context window comes from the model catalog (`internal/models`). There
is no Bedrock-specific client either — a provider named `bedrock*` points `api_base_url` at an
OpenAI-compatible gateway like any other one; `aws_region` / `aws_profile` / `model_provider` are removed
keys (§7).

### 4.2 Resolution chain

Highest precedence first:

```
[llm.tools] <tool>       ← per-tool override (thinking / deepthinking / design / micro_agent)
    ↓
[llm.agents] <agent>     ← per-agent override (director / coding / repo / chat / meta / devops / browser)
    ↓
[llm] use_provider       ← global default
```

`ResolveProvider(agentName, toolName)` walks that chain; if nothing matches, loading fails with
`no LLM provider configured`.

### 4.3 Agent-level overrides (`[llm.agents]`)

A map of agent name → provider name (`[llm.agents]` with `director = "deepseek_v4_pro"`). Seven names are
recognised; anything else is ignored with a warning.

### 4.4 Tool-level overrides (`[llm.tools]`)

A map of tool name → provider name; tool-level outranks every agent-level setting. Four names are
recognised — `thinking`, `deepthinking`, `design`, `micro_agent` (e.g. `deepthinking = "deepseek_v4_pro"`);
anything else is ignored with a warning.

### 4.5 Failover (`fallback_providers`)

Listed on the provider itself. There is no global switch any more: `enable_fallback` and
`fallback_max_retries` are removed — whether there is a fallback is decided by whether the provider
lists one, and the fallback reuses `max_retries`.

`Config.LLM.EnableFallback` still exists as an **internal** field (it is the gate
`internal/llm/llm.go` reads), but it has no TOML key: the loader derives it from the provider lists
— `normalizeLLM` sets it to true as soon as **any** provider carries a non-empty
`fallback_providers`. A provider with a `fallback_providers` list therefore turns failover on by
itself; no extra switch is (or can be) written.

```toml
[llm.providers.aliyun]
fallback_providers = ["deepseek_v4_pro", { provider = "local", weight = 2 }]
```

A bare string is shorthand for `{ provider = "<name>", weight = 0 }`. Names that do not exist as a
`[llm.providers.<name>]` are skipped. When any entry carries a non-zero `weight`, the list is sorted by
weight (descending, stable).

### 4.6 `api_format = "anthropic"` with `reasoning_effort`

```toml
[llm.providers.claude]
model = "claude-sonnet-4-5"
api_format = "anthropic"
api_base_url = "https://api.anthropic.com"
api_key_env = "ANTHROPIC_API_KEY"
max_tokens = 28672
reasoning_effort = "high"
```

`low` / `medium` / `high` / `max` map to `thinking.budget_tokens` 1024 / 8192 / 24576 / 32000. When
thinking is on, `max_tokens` is raised to budget + 4096 (if it was not already larger) and `temperature`
is forced to `1.0`. An unrecognised effort means thinking is off — a `budget_tokens: 0` is never sent.

---

## 5. Section reference

### 5.1 `[agent]` — agent behaviour

| Field | Type | Default | Notes |
|-------|------|---------|-------|
| `yolo_mode` | enum | `"off"` | `off` / `workspace` / `full`. Replaces the old `yolo_mode` + `full_yolo_mode` boolean pair; an unrecognised value is treated as `off` with a warning |
| `lang` | string | `""` | `""` = no language instruction is injected |
| `tool_result_max_tokens` | int | `4000` | Write-side budget for one tool result. `0` = no budget; a negative value is clamped to `0` with a warning |
| `max_parallel_readonly_tools` | int | `4` | `1` = strictly serial; `≤0` = default; `>8` clipped to 8. `YAGENT_CONCURRENCY=0` forces `1` |
| `max_parallel_delegations` | int | `2` | Same convention (`1` = serial, `≤0` = default, `>8` clipped to 8) |
| `delegate_total_timeout` | duration | `"20m"` | Total wall-clock cap for one delegation. `0`/omitted → `20m`; a negative value explicitly disables the cap (with a warning) |
| `meta_retry_count` | int | `5` | Shared by Meta (retry after invalid JSON) and plasma (regenerate after a failed compile) |

`[agent.max_steps]` recognises six names; an unwritten (or `≤0`) agent takes the built-in default:
`director = 100`, `coding = 150`, `repo = 50`, `chat = 50`, `devops = 50`, `browser = 200`. Meta is not
in the list — it is one LLM call with no step loop. An unrecognised name is ignored with a warning.

### 5.2 `[llm]` — inference defaults

| Field | Type | Default | Notes |
|-------|------|---------|-------|
| `use_provider` | string | — | **Required.** The last level of the resolution chain (§4.2) |
| `timeout` | duration | `"10m"` | Per-call LLM budget. Priority: TUI model panel value > config > 10m |
| `max_retries` | int | `5` | Retries per call (total requests = value + 1) |
| `max_in_flight_requests` | int | `8` | Process-wide in-flight provider call cap; **an explicit `0` = unlimited** |
| `stream_idle_timeout` | duration | `"90s"` | In-stream silence watchdog; values `<1s` are treated as unset (a unit typo) |
| `task_timeout` | duration | `"0s"` | Task budget for the HTTP task manager (`main.go` + `internal/http`); `0s`/omitted = off. This was a root-level key before schema v2 |

The resilience keys are gone — `step_retries`, `circuit_breaker_threshold`,
`circuit_breaker_reset_timeout`, `enable_fallback`, `fallback_max_retries`, `first_byte_timeout` and
`retry_attempt_timeout` (§7). What is left of them is fixed in code: the retry policy is `max_retries`
alone, there is no circuit breaker, the first-byte timeout is 60 s.

### 5.3 `[llm.routing]` — automatic role-based routing

| Field | Type | Default | Notes |
|-------|------|---------|-------|
| `mode` | string | `"auto"` | `auto` picks a model by task role; `fixed` turns routing off. An empty value counts as `auto`. TUI `/route` switches it at runtime and writes the line back |
| `baselines` | map | `{}` | Overrides the role baseline per agent: `fast` / `balanced` / `high` |

Built-in baselines: `devops = fast`; `repo` / `chat` / `coding` / `browser` = `balanced`; `meta` /
`director` = `high`. An unrecognised tier name falls back to `balanced`.

### 5.4 `[llm.codeseek]` — built-in CodeSeek server

| Field | Type | Default | Notes |
|-------|------|---------|-------|
| `binary_path` | string | `""` | `""` = the binary extracted from the embedded resources at startup. If neither exists the built-in server is not started and agents fall back to plain file tools. Its argv and timeouts are code defaults now |

### 5.5 `[tools.deferred]` and `[tools.ptc]`

| Section | Field | Type | Default | Notes |
|---------|-------|------|---------|-------|
| `[tools.deferred]` | `enable` | bool | `true` | `false` = the historical behaviour: every tool carries its full schema each step, no catalog, no `load_tool` |
| `[tools.deferred]` | `budget_tokens` | int | `2500` | Per-step tool-schema budget. `0` = take the default; negative = no budget |
| `[tools.ptc]` | `enable` | bool | `false` | Master switch for the `ptc_*` tools |
| `[tools.ptc]` | `python` | string | `"python3"` | Interpreter used to run PTC scripts |

`tools.deferred.disable` / `.hot` / `.cold`, `tools.ptc.enabled` and the other `[tools.ptc]` budget keys
are removed keys (§7); their replacement is the code default.

### 5.6 `[compression]` — context compression

| Field | Type | Default | Notes |
|-------|------|---------|-------|
| `level` | enum | `"full"` | `off` = nothing; `soft` = tool-result compaction only; `full` = tool results **plus** the ultimate (thinklink) rebuild. An unrecognised value is treated as `full` with a warning |
| `context_compression_threshold` | int | `0` | Soft threshold in tokens. `0` / omitted = automatic: `min(model catalog limit.context × 0.75, 256000)`. Set from the compression row of the `alt+m` model settings panel (empty = the key is removed; takes effect on the next session) |
| `tool_result_keep_tokens` | int | `0` | Tokens kept per tool result after tier-1 truncation. `0` / omitted = code default (200, filled in by `validate`) |

`[compression] level` replaces the whole `[enhanced_commander]` section: the old booleans
`enable_context_compression` / `enable_ultimate_compression` are derived from this one enum. The two
numeric knobs above live in this same section now (0 = code default, so the wizard never writes 0 —
leaving the field empty removes the key).

### 5.7 `[browser]` — Browser-Agent

| Field | Type | Default | Notes |
|-------|------|---------|-------|
| `enable` | bool | `true` | Old key was `enabled` |
| `binary_path` | string | `""` | `""` = `~/.yagent/bin/browser-control` → `$PATH` |
| `chrome_path` | string | `""` | `""` = let the CLI auto-detect Chrome/Chromium |
| `mode` | enum | `"headless"` | `headless` / `headful` / `attach` (`attach` only connects to `cdp_url`) |
| `cdp_url` | string | `""` | Non-empty = take over a Chrome that is already running, e.g. `http://127.0.0.1:9222` |
| `dialog_policy` | enum | `"accept"` | `accept` / `dismiss` / `ask` |
| `allowed_domains` | array | `[]` | Allow list |
| `denied_domains` | array | `*.local`, `localhost`, `127.0.0.1`, `::1`, `192.168.0.0/16`, `10.0.0.0/8`, `172.16.0.0/12`, `169.254.0.0/16` | Deny list |

Every other budget key (`cdp_timeout` 65 s, `command_timeout` 75 s, `idle_ttl` 15 m, `max_chrome` 1,
`cdp_port_base` 9333, `workspace_ttl` 72 h, `max_output_bytes` 24000) is deleted and fixed in code
(`DefaultBrowserConfig`).

### 5.8 `[mcp]` and `[[mcp.servers]]` — generic MCP servers

| Field | Type | Default | Notes |
|-------|------|---------|-------|
| `enable` | bool | `true` | Master switch. `YAGENT_MCP=0` is the kill switch |
| `status_line` | bool | `true` | Show the MCP status line |
| `max_tools_per_server` | int | `40` | Cap on tools taken from one server |
| `[[mcp.servers]]` | array of tables | — | One block per external server (see below) |

| Field (`[[mcp.servers]]`) | Type | Default | Notes |
|-------|------|---------|-------|
| `name` | string | — | Required, `^[a-z0-9][a-z0-9_-]{0,31}$`, unique, and not `codeseek` (reserved for the built-in server). It becomes the tool-name prefix `mcp__<name>__<tool>` |
| `command` | string | — | Required when the server is enabled |
| `args` | array | `[]` | Passed through verbatim |
| `env` | table | `{}` | Added to the child environment (overrides same-named entries) |
| `working_dir` | string | `""` | `""` = inherit the current process's directory |
| `request_timeout` | int (seconds) | `30` | Per-request deadline; `≤0` → 30 |
| `enabled` | bool | `true` | `false` = keep the block but do not start it |
| `allow_write` | bool | `false` | Write tools never enter an agent's surface unless this is true |
| `read_only` | array | `[]` | Extra tool names known to be read-only (no auth prompt, may run in parallel) |
| `tools` / `exclude` | array | `[]` | Whitelist (empty = all) / blacklist, matched on the server's tool names |

`startup_timeout` / `reconnect_backoff` / `max_reconnects` / `status_max_lines` are removed keys with code
defaults (§7).

### 5.9 `[skills]`, `[blackboard]`, `[resume]`, `[blueprint]`, `[plasma]`

| Section | Field | Type | Default | Notes |
|---------|-------|------|---------|-------|
| `[skills]` | `enable` | bool | `true` | `YAGENT_SKILLS=0` is the kill switch |
| `[skills]` | `dirs` | array | `[]` | Extra skill directories; the user-level and project `.yagent/skills` directories are always in |
| `[blackboard]` | `index_max_notes` | int | `12` | Notes in the injected board index; **an explicit `0` turns index injection off** |
| `[resume]` | `enable` | bool | `true` | Stop / resume. `YAGENT_RESUME=0` disables checkpoints and replay completely |
| `[blueprint]` | `enable` | bool | `true` | `YAGENT_BLUEPRINT=0` is the kill switch |
| `[blueprint]` | `inject_into` | array | `["director", "repo", "coding"]` | The only three injection sites. An explicit `[]` = inject nowhere; an unknown name is dropped with a warning |
| `[plasma]` | `enable` | bool | `true` | `YAGENT_PLASMA=0` is the kill switch |
| `[plasma]` | `python` | string | `""` | `""` = the `python3` on `$PATH` |
| `[plasma]` | `store` | string | `""` | `""` = `~/.yagent/agents` |
| `[plasma]` | `evolve_enable` | bool | `false` | Offline evolver switch |

Every other key of these sections (`blackboard.index_line_chars`, `resume.replay_token_budget`,
`blueprint.index_max_tokens`, `plasma.auto_delegate_min_grade`, …) is a removed key (§7).

### 5.10 `[git_checkpoint]`

| Field | Type | Default | Notes |
|-------|------|---------|-------|
| `enable` | bool | `true` | Old key was `enabled` |
| `agent_branch_prefix` | string | `"agent"` | Prefix of the agent branch created per task |
| `auto_merge_on_exit` | bool | `false` | Squash-merge the agent branch on exit |

The rest (`squash_on_exit`, `generate_commit_message` = true, `checkpoint_tag_prefix` =
`checkpoint/coding`, `stash_dirty_worktree`, `cleanup_agent_branch`, `cleanup_checkpoint_tags`) is fixed
in code. There is **no** automatic per-step checkpoint: `auto_checkpoint`, `checkpoint_interval` and
`max_checkpoints` are removed keys.

### 5.11 `[tui]` — keybindings

Omitted keys keep the Go default; the values below *are* the defaults. Format is Bubble Tea **v2**
key-event strings. **A binding replaces, it does not alias**: setting `submit_task = "ctrl+s"` binds
`ctrl+s` *and* frees `alt+s`, which then does nothing. Two actions cannot share a key — the action
declared first keeps it, the other stays on its default, and the dropped ones collapse into one startup
warning.

| Edit mode (`[tui.keybindings.edit]`) | Default | | Default |
|-------|---------|-------|---------|
| `submit_task` | `alt+s` | `command_mode` | `ctrl+e` |
| `toggle_help` | `ctrl+h` | `toggle_timeline` | `ctrl+l` |
| `toggle_dashboard` | `alt+d` | `switch_model` | `alt+m` |
| `page_down` | `ctrl+f` | `page_up` | `ctrl+b` |
| `quit` | `ctrl+c` | `clear_session` | `alt+c` |
| `new_tab` | `ctrl+t` | `close_tab` | `alt+w` |
| `prev_tab` | `alt+[` | `next_tab` | `alt+]` |
| `tab_1` … `tab_9` | `alt+1` … `alt+9` | | |

Command mode (`[tui.keybindings.command]`): `scroll_down` = `j`, `scroll_up` = `k`, `page_down` = `f`,
`page_up` = `b`, `edit_mode` = `i`, `toggle_help` = `?`, `toggle_dashboard` = `alt+d`,
`switch_model` = `alt+m`, `quit` = `ctrl+c`.

### 5.12 Environment variables

Out-of-band switches (telemetry variables are in §5.13). Each `YAGENT_*` kill switch only recognises the
exact value `0` (except `YAGENT_ARTIFACT_DISABLE=1`); `[<section>] enable = false` is the file-level
equivalent.

| Variable | Effect |
|----------|--------|
| `YAGENT_CONCURRENCY=0` | Force both concurrency layers serial (read-only tool batches + parallel delegations) |
| `YAGENT_BLACKBOARD=0` / `YAGENT_NOTES_ROOT=<path>` | Disable the note board / relocate its notes root |
| `YAGENT_RESUME=0` | Disable checkpoints and replay completely |
| `YAGENT_BLUEPRINT=0` / `YAGENT_BLUEPRINT_ROOT=<path>` | Disable the repository blueprint / relocate its store |
| `YAGENT_MCP=0`, `YAGENT_SKILLS=0`, `YAGENT_PLASMA=0` | Disable MCP, skills, or the generative agent layer |
| `YAGENT_ARTIFACT_DISABLE=1` / `YAGENT_ARTIFACT_ROOT=<path>` | Disable oversized-result artifacts / relocate the store |
| `YAGENT_COMPRESS_THRESHOLD=<tokens>` | Debug: force the compression threshold |
| `YAGENT_MAX_EXIT_PAYLOAD_BYTES=<n>` | Override the `agent_exit` payload cap (default 32768) |
| `YAGENT_LOG_LEVEL=<level>` | Log verbosity |
| `YAGENT_BROWSER_DEBUG=<any>` | Extra browserctl debug output |

### 5.13 Telemetry: local files and OTLP/HTTP remote export

Storage and export settings are environment-only; the **message-body level** has a small `config.toml`
section, `[telemetry] content = "off" | "ref" | "full"` (also reachable from the TUI: Alt+M → trace
content row). Spans and metrics are written to local
JSONL files and can additionally be shipped to a collector over **OTLP/HTTP with JSON encoding**.

| Key | Default | Effect |
|-----|---------|--------|
| `[telemetry] content` | — (unset) | `off` = no content attributes; `ref` = the body goes to the artifact store and the span carries only an `artifact://` URI; `full` = the whole conversation/tool payload is inlined into the span (largest trace files) |

Precedence: an explicit `[telemetry] content` wins over the environment variable below; when the key is
absent (or an unknown value) the environment variable decides, and when that is unset too the level is
`off` — no message bodies are recorded, which keeps trace files small.

| Variable | Default | Effect |
|----------|---------|--------|
| `YAGENT_TELEMETRY` | `local` | `off` = every tracer/meter call is a no-op; `local` = local files only; `otlp` = local files **plus** remote export |
| `YAGENT_TELEMETRY_DIR` | `~/.yagent/data/traces` | Root directory of the local files |
| `YAGENT_TELEMETRY_RETENTION_DAYS` | `7` | How long local JSONL files are kept |
| `YAGENT_TELEMETRY_CONTENT` | `off` | Prompt/completion content: `off` / `ref` / `full` (ignored when `[telemetry] content` is set) |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | — | Generic base URL; `/v1/traces` and `/v1/metrics` are appended |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` / `..._METRICS_ENDPOINT` | — | Used **verbatim** (write the full path); wins over the generic base |
| `OTEL_EXPORTER_OTLP_HEADERS` | — | Comma-separated `k=v` headers. Request-only: never written to local files or metric labels |
| `OTEL_EXPORTER_OTLP_TRACES_HEADERS` / `..._METRICS_HEADERS` | — | When non-empty, replaces the whole header set for that signal |
| `OTEL_EXPORTER_OTLP_TIMEOUT` | `10000` | Per-request timeout in **milliseconds** |
| `OTEL_EXPORTER_OTLP_COMPRESSION` | `none` | `gzip` compresses request bodies; anything else = none |
| `OTEL_EXPORTER_OTLP_INSECURE` | `false` | Only for an endpoint **without** a scheme: `true` → `http://`, `false` → `https://` |
| `OTEL_EXPORTER_OTLP_CERTIFICATE` / `..._CLIENT_CERTIFICATE` / `..._CLIENT_KEY` | — | PEM CA bundle, mTLS client certificate and key |
| `OTEL_SERVICE_NAME` | `yagent` | `service.name` on every exported span and metric (beats `OTEL_RESOURCE_ATTRIBUTES`) |
| `OTEL_RESOURCE_ATTRIBUTES` | — | Extra resource attributes, `k=v,k=v` |

```bash
export YAGENT_TELEMETRY=otlp
export OTEL_EXPORTER_OTLP_ENDPOINT=http://collector.example.com:9318
# → POST http://collector.example.com:9318/v1/traces and .../v1/metrics
```

- `YAGENT_TELEMETRY=otlp` with no endpoint does **not** fail startup: telemetry degrades to `local`. Only
  OTLP/HTTP **JSON** is implemented ([design doc](./otel-remote-export-design.md)); a gRPC-only collector
  (4317) cannot be used directly. Export never blocks the agent: batches go through a bounded queue,
  failures are retried 3 times (500 ms → 1 s → 2 s), and undeliverable items are counted in
  `yagent.telemetry.export_dropped`.

---

## 6. Scenario examples

### 6.1 Day-to-day: several providers, failover, per-role selection

```toml
[llm]
use_provider = "aliyun"
timeout = "10m"

[llm.providers.aliyun]
model              = "qwen3-coder-plus"
max_tokens         = 28000
api_base_url       = "https://dashscope.aliyuncs.com/compatible-mode/v1"
api_key            = "sk-your-key"
fallback_providers = ["deepseek_v4_pro"]   # rate-limited on the primary: try this next

[llm.providers.deepseek_v4_pro]
model            = "deepseek-v4-pro"
max_tokens       = 3000
api_base_url     = "https://api.deepseek.com/v1"
api_key          = "sk-your-key"
reasoning_effort = "max"

[llm.agents]                 # Director on the capable model, Coding on the cheap local one
director = "aliyun"
coding   = "local"

[llm.providers.local]        # vLLM / Ollama's OpenAI surface
model        = "Qwen3-30B-A3B"
max_tokens   = 3000
api_base_url = "http://127.0.0.1:8000/v1"
api_key      = "dummy-key"
```

### 6.2 Anthropic access

```toml
[llm]
use_provider = "claude"

[llm.providers.claude]
api_format       = "anthropic"
model            = "claude-sonnet-4-5"
max_tokens       = 28672
api_base_url     = "https://api.anthropic.com"
api_key_env      = "ANTHROPIC_API_KEY"   # keeps the secret out of config.toml
reasoning_effort = "high"                # thinking budget 24576
```

With `api_key_env`, leaving that variable unset makes startup fail naming it (§4.1).

### 6.3 Compression and its debug valve

```toml
[compression]
level = "soft"        # off | soft | full (default full)
# context_compression_threshold = 300000   # empty / 0 = auto from the model window
# tool_result_keep_tokens = 200            # empty / 0 = code default (200)
```

Catalog models have huge windows (1M tokens ⇒ threshold 750k), so a long task may never reach the first
tier. `level = "soft"` keeps tool-result compaction but drops the ultimate rebuild; `"off"` turns
compression off entirely. `YAGENT_COMPRESS_THRESHOLD=40000 ./yagent` bypasses catalog and config to force
a threshold — debugging only, never in production.

### 6.4 Keeping routing but pinning one role high

`[llm.routing] mode = "auto"` plus `[llm.routing.baselines] coding = "high"` / `devops = "fast"` — the
baselines are the fallback tier used when the classifier cannot decide.

---

## 7. Removed keys: what to write instead

**Old files are not silently ignored.** The decoder's undecoded keys are matched against
`removedKeyHints` / `removedProviderKeyHints` in `internal/config/config.go`, and every hit is named in a
startup warning along with the hint below (the warning prints those hints verbatim, in Chinese). A whole
removed block is reported once, not once per child key. `yagent setup` / `/setup` (§2.3) rewrites the
file cleanly; `config/config.toml` is the current annotated catalogue.

| Removed key | What to write instead |
|-------------|---------------------|
| `[global]` (whole section) | `[llm]` (`use_provider` / `timeout` / …) plus `[llm.providers.<name>]` |
| `[agents]` (whole section) | `[llm.agents]` map: `director = "provider"` |
| `[tools.llm]` | `[llm.tools]` map: `deepthinking = "provider"` (its `timeout` key is gone) |
| `[routing]` | `[llm.routing]` (`mode` / `baselines`) |
| `[codeseek]` | `[llm.codeseek]`, `binary_path` only |
| `[artifact]` | Nothing — the whole section is deleted; `read_artifact` / `search_artifact` budgets are code defaults |
| `task_timeout` (root field) | `[llm] task_timeout` |
| `[enhanced_commander]` | `[compression]`: `level = "off" \| "soft" \| "full"` plus `context_compression_threshold` / `tool_result_keep_tokens` (0 or empty = code default) |
| `llm.step_retries` | Deleted — the retry policy is `max_retries` alone |
| `llm.circuit_breaker_threshold` | Deleted — the circuit breaker is gone |
| `llm.circuit_breaker_reset_timeout` | Deleted — the circuit breaker is gone |
| `llm.enable_fallback` | Deleted — whether there is a fallback is decided by the provider's `fallback_providers` |
| `llm.fallback_max_retries` | Deleted — the fallback reuses `max_retries` |
| `llm.first_byte_timeout` | Deleted — the first-byte timeout is fixed at 60 s |
| `llm.retry_attempt_timeout` | Deleted — a single attempt is bounded by the total budget only |
| `llm.providers` (other keys) | Only `model` / `api_base_url` / `api_key` / `api_key_env` / `temperature` / `max_tokens` / `reasoning_effort` / `api_format` / `fallback_providers` are read |
| `llm.codeseek` (other keys) | Only `binary_path` is read; argv and timeouts are code defaults |
| `llm` (any other child key) | `[llm]` reads `use_provider` / `timeout` / `max_retries` / `max_in_flight_requests` / `stream_idle_timeout` / `task_timeout` / `providers` / `agents` / `tools` / `routing` / `codeseek` |
| `agent.full_yolo_mode` | `[agent] yolo_mode` is an enum now: `off` / `workspace` / `full` |
| `agent.director_max_steps` | `[agent.max_steps] director = 100` |
| `agent.coding_max_steps` | `[agent.max_steps] coding = 150` |
| `agent.repo_max_steps` | `[agent.max_steps] repo = 50` |
| `agent.chat_max_steps` | `[agent.max_steps] chat = 50` |
| `agent.devops_max_steps` | `[agent.max_steps] devops = 50` |
| `agent.browser_max_steps` | `[agent.max_steps] browser = 200` |
| `agent.delegate_idle_timeout` | Deleted — derived from `[llm] timeout` as max(10m, timeout + 5m) |
| `agent.delegate_queue_timeout` | Deleted — the queue cap is fixed at 10m |
| `agent.max_exit_payload_bytes` | Deleted — fixed code default (32768) |
| `agent.max_delegations_per_turn` | Deleted — no cap on delegate_* calls per turn any more |
| `agent.meta_max_steps` | Nothing — Meta is one LLM call with no step loop; only `meta_retry_count` means anything |
| `tools.deferred.disable` | Renamed `enable` (inverted): `enable = true` is the default |
| `tools.deferred.hot` | Nothing — retiering goes through a toolspec profile's Promote / Demote lists |
| `tools.deferred.cold` | Nothing — retiering goes through a toolspec profile's Promote / Demote lists |
| `tools.deferred` (other keys) | Only `enable` and `budget_tokens` remain |
| `tools.ptc.enabled` | Renamed `enable` |
| `tools.ptc` (other keys) | Only `enable` and `python` remain |
| `browser.enabled` | Renamed `enable` |
| `browser.enable_skills` | Nothing — site playbook injection was never implemented |
| `browser` (other keys) | Only `enable` / `binary_path` / `chrome_path` / `mode` / `cdp_url` / `dialog_policy` / `allowed_domains` / `denied_domains` remain |
| `blackboard` (other keys) | Only `index_max_notes` remains |
| `resume` (other keys) | Only `enable` remains |
| `blueprint` (other keys) | Only `enable` / `inject_into` remain |
| `skills` (other keys) | Only `enable` / `dirs` remain |
| `plasma` (other keys) | Only `enable` / `python` / `store` / `evolve_enable` remain |
| `mcp` (other keys) | Only `enable` / `status_line` / `max_tools_per_server` plus `[[mcp.servers]]` remain |
| `git_checkpoint.enabled` | Renamed `enable` |
| `git_checkpoint.auto_checkpoint` | Nothing — checkpoints come from the `git_checkpoint_create` tool at milestones |
| `git_checkpoint.checkpoint_interval` | Nothing — the auto-checkpoint hook is deleted |
| `git_checkpoint.max_checkpoints` | Nothing — no code read it to trim tags or branches |
| `git_checkpoint` (other keys) | Only `enable` / `agent_branch_prefix` / `auto_merge_on_exit` remain |
| `compression` (other keys) | Only `level` / `context_compression_threshold` / `tool_result_keep_tokens` exist |
| `app.enable_streaming` | Nothing — both engines always use the streaming API |
| `keywords.default_path` | Nothing — fixed to `~/.yagent/keywords.txt` and `<project>/.yagent/keywords.txt` |
| `keywords.hot_reload` | Nothing — the hot-reload code is removed |
| `keywords.dict` | Nothing — the dictionary list is those two paths |
| `keywords.disable_completion` | Nothing — keyword completion was removed; only slash / skill completion remains |
| `enhanced_commander.max_delegation_depth` | Nothing — delegation depth is not config-driven |
| `codeseek.knowledge` (whole block) | Nothing — knowledge injection was removed; repository knowledge goes through blueprint |
| `tui.keybindings.command.toggle_token_panel` | Merged into `alt+d` — the token panel is a single-line row while the dashboard is collapsed |
| `<provider>.aws_region` | Point `api_base_url` + `api_key` at an OpenAI-compatible gateway — there is no Bedrock-specific client |
| `<provider>.aws_profile` | Nothing — no reader |
| `<provider>.model_provider` | Nothing — no reader |
| `<provider>.context_window` | Deleted — the context window is resolved from the model catalog |

**Not removed, but easy to misread.** These values carry meaning an omitted key does not; the distinction
is TOML *key presence*, not zero values: `blackboard.index_max_notes = 0` (index injection off) ·
`agent.tool_result_max_tokens = 0` (no write-side budget) · `llm.max_in_flight_requests = 0` (no cap) ·
`[llm] task_timeout = "0s"` (off) · `tools.deferred.budget_tokens` negative (no budget) ·
`agent.delegate_total_timeout` negative (no total cap).

---

## 8. Sections the code never had

These names have no struct at all, so they are not in the removed-key registry either (§7) — a file
carrying them produces **no** startup warning; the lines just sit there. Delete them by hand.

| Section | Why it is gone |
|---------|----------------|
| `[messaging]` | The event bus is built with hardcoded values; nothing maps to config |
| `[codexray]` (and sub-sections) | Removed; code analysis is provided by `[llm.codeseek]` |
| `[director]` | No matching struct; fields were never read |
| `[tools_registry]` | Placeholder for "phase 2"; zero references |
| `[context]` | In old generated files (`enable_auto_compact`, `max_context_tokens`, `summarization_*`) — no such struct. Compression is `[compression] level` (§5.6) |
| `[app]` | Struct deleted with its only key `enable_streaming` (§7) |

---

## 9. FAQ

### Q: My change had no effect

1. **Check which file you edited** — only one file is loaded (§1.1). `config/config.toml` in a checkout is
   an example, not an active layer; `yagent -c ./config/config.toml` uses it deliberately.
2. **Check the precedence chain** (§4.2) — a `[llm.tools]` or `[llm.agents]` entry beats the
   `[llm] use_provider` you just changed, and with `mode = "auto"` routing sits on top of both.
3. **Check whether the key still exists** — §7 lists the deleted ones, §8 the never-existing sections. A
   deleted key is named on every startup; a §8 section is not.
4. **Check the startup log** — `Loading configuration config_path=... profile=... created=...` names the
   file, and removed keys are listed with what to write instead.
5. **Validate the TOML**: `python3 -c "import tomllib; tomllib.load(open('config.toml','rb'))"`.

### Q: Startup prints `yagent: configuration is not usable`

That is the whole failure report for non-interactive entries (exit code 2):

```
yagent: configuration is not usable
  reason: <the validation error, or: provider "aliyun" still has api_key = "your-key">
  file:   /Users/you/.yagent/config/config.toml
  profile: default
  fix:    run `yagent setup` (or edit the file; see docs/config-guide.md)
  logs:   ~/.yagent/logs
```

In TUI mode with a terminal you get the wizard instead (§2.3). The reason is one of: the file was just
created, the effective provider's key is still a placeholder, or loading failed.

### Q: `provider 'xxx' not found in configuration`

The `use_provider` value (in `[llm]`, `[llm.agents]` or `[llm.tools]`) has no matching
`[llm.providers.xxx]` section. Names are case-sensitive and exact.

### Q: How do I switch models?

- Globally `[llm] use_provider` · per agent `[llm.agents] <agent> = "<provider>"` (seven names) · per tool
  `[llm.tools] <tool> = "<provider>"`
- At runtime: `/model` (or Alt+M), which persists the choice back into the file (§1.3)
- Through the wizard: `yagent setup` / `/setup`, with a live probe before anything is written (§2.3)

### Q: How do I reset a corrupt config? How do I disable an agent? Is there hot reload?

Delete the file and start Yagent: the embedded template is written atomically, mode `0600` (§1.2), and the
wizard opens because its key is still the placeholder. `yagent setup` works on a damaged file without it
loading first. Agents are disabled at startup, not in the file: `yagent --disable-agents browser,devops`.

There is **no hot reload**: the file is parsed once at startup; only the three runtime controls in §1.3
take effect mid-session, each writing its own key back. Restart for anything else.
