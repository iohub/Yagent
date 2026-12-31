# Yagent System Architecture

> Version: v3.0.0 | Last Updated: 2026-12-31
>
> This document describes the system architecture; development conventions and the pitfalls index live in
> [AGENTS.md](../AGENTS.md); deep designs are in
> [docs/plasma-architecture.md](plasma-architecture.md), [docs/ptc-design.md](ptc-design.md),
> [docs/steering-design.md](steering-design.md).

## Table of Contents

- [1. Overview](#1-overview)
- [2. Overall Architecture Layers](#2-overall-architecture-layers)
- [3. Agent System](#3-agent-system)
  - [3.1 Six Built-in Profiles](#31-six-built-in-profiles)
  - [3.2 Director and Planner Main Loop](#32-director-and-planner-main-loop)
  - [3.3 Sub-Agent Execution Loop](#33-sub-agent-execution-loop)
  - [3.4 Delegation Model](#34-delegation-model)
  - [3.5 Custom Agents and plasma Generation](#35-custom-agents-and-plasma-generation)
  - [3.6 Read-Only Tool Parallelism](#36-read-only-tool-parallelism)
  - [3.7 Stop and Resume: Three Layers](#37-stop-and-resume-three-layers)
  - [3.8 Mid-Run Steering](#38-mid-run-steering)
  - [3.9 Sub-Package Overview](#39-sub-package-overview)
- [4. Tool System](#4-tool-system)
  - [4.1 toolspec Capability Tags](#41-toolspec-capability-tags)
  - [4.2 The 57 Tools in schemas.json](#42-the-57-tools-in-schemasjson)
  - [4.3 Tool Surfaces and Baseline Snapshot](#43-tool-surfaces-and-baseline-snapshot)
  - [4.4 External MCP Tools](#44-external-mcp-tools)
  - [4.5 Tool Call Chain](#45-tool-call-chain)
  - [4.6 Delegation Tools](#46-delegation-tools)
  - [4.7 Browser Tools](#47-browser-tools)
  - [4.8 PTC](#48-ptc)
  - [4.9 Context and Evidence Retrieval Tools](#49-context-and-evidence-retrieval-tools)
  - [4.10 Deferred Tools and load_tool](#410-deferred-tools-and-load_tool)
- [5. LLM Engine](#5-llm-engine)
- [6. Memory System](#6-memory-system)
- [7. Event and Message System](#7-event-and-message-system)
- [8. Context Compression Engine](#8-context-compression-engine)
- [9. Thinklink Journal](#9-thinklink-journal)
- [10. Artifact Store](#10-artifact-store)
- [11. Blackboard Notes](#11-blackboard-notes)
- [12. Blueprint Repository Knowledge](#12-blueprint-repository-knowledge)
- [13. Plasma](#13-plasma)
- [14. External Service Integration](#14-external-service-integration)
- [15. Presentation Layer](#15-presentation-layer)
- [16. Application Bootstrap](#16-application-bootstrap)
- [17. Configuration System](#17-configuration-system)
- [18. Key Design Patterns and Layered Guards](#18-key-design-patterns-and-layered-guards)
- [19. Data Flow Diagrams](#19-data-flow-diagrams)
- [20. Glossary](#20-glossary)
- [Appendix A. Key File Index](#appendix-a-key-file-index)
- [Appendix B. Configuration Example](#appendix-b-configuration-example)
- [Appendix C. Differences from the Previous Version](#appendix-c-differences-from-the-previous-version)

---

## 1. Overview

Yagent is a **Hub-and-Spoke** multi-agent coding assistant written in Go: the `Director` is the only
agent that interacts with the user and only analyzes, plans, delegates and reviews — it **never edits
code directly**; every read and write is carried out by a dedicated sub-agent. The code semantics
engine is the Rust submodule `codeseek`, invoked over MCP (stdio JSON-RPC) and distributed as an
embedded binary. Core principles: a single interaction point, separation of duties, mandatory
delegation, verification first, traceable and resumable.

### Core Features

| Feature | Description |
|---|---|
| Single interaction point | Director + Planner main loop (`internal/agents/director`); sub-agents can only be reached through delegation |
| Capability-tag-driven tool system | `internal/toolspec` declares effect bits / frequency / mutation / authorization / truncation with one `Spec`; concurrency, authorization, tiering and display are all **derived** |
| 6 built-in profiles + generative agents | 6 built-in `*.prompt.md`; `delegate_meta` is the plasma trampoline driver, and the Custom Agents it produces register as `delegate_<name>` |
| Three-tier context compression | rule truncation → emergency compression → ultimate compression (thinklink rebuild); the single trigger predicate is `compression.OverThreshold` |
| Stop and resume in three layers | A pause gate (does not cancel ctx) / B checkpoint replay (zero tokens) / C degraded handoff (**degradation is not an error**) |
| Mid-run steering | `internal/steering` mailbox, 8000 runes per entry, triggers stream discard |
| Evidence tiering | note body = the deliverable; the index is **derived and transient**; over-budget full text lands in artifacts; blueprint is the only repository-level knowledge persisted to disk |
| Automatic model routing | `RoutingEngine` with three tiers fast / balanced / high, picked by task difficulty |
| PTC | the model writes Python scripts that call back whitelisted read-only tools; L0–L5 static diagnostics; scripts live under `/tmp/ptc` |
| Four entry points | TUI (default) / HTTP + WebSocket / ACP (stdio) / `--prompt` single shot |
| Structured concurrency | every goroutine goes through `supervise.From(ctx).Go`; the stop chain is assembled by `shutdown` |

### Top-Level Directories

| Path | Responsibility |
|---|---|
| `main.go`, `cmd_*.go` (25 top-level `.go` files in total) | cobra subcommands: `tui` (default) / `http` / `setup` / `acp` / `plasma` / `profile`, plus the `-p` single-shot mode |
| `embed.go` + `dist/` | `//go:embed dist/bin/*` embeds codeseek, browser-control, fzf, ptc_runner.py and plasma.pyz; extracted to `~/.yagent/bin` at startup |
| `internal/` | all Go business code: 38 top-level packages, 840 `.go` files (tests included) |
| `plasma/` | the Python **strategy layer** of generative agents (stdlib-only zipapp): generate / author-fixtures / judge / explain / evolve / propose |
| `ptc/` | the Python side of PTC (`__init__.py` + `tests/test_runner.py`) |
| `protocol/` | `agent-events.yaml` (nominal SSOT) plus the generated Go/TS/JSON Schema artifacts |
| `config/` | configuration template `config/config.toml` (reference only; the binary embeds `internal/config/default_config.toml`) |
| `scripts/` | 19 `.sh` scripts (with `check_all.sh` chaining the 14 guards) + `protoc-gen-yagent/` |
| `docs/` | 17 documents |
| `codeseek/` | Rust submodule (indexing / semantic search / call graph), a standalone Cargo + TS project |
| `AGENTS.md` | the repository's single systematic set of development conventions and pitfalls |

### Quick Facts

| Metric | Value | Source |
|---|---|---|
| Tool definitions | **57** (51 static + 6 `ptc_*`) | `internal/toolspec/schemas.json` |
| Built-in profiles | **6** (surfaces 26 / 38 / 27 / 18 / 21 / 28) | `internal/agents/testdata/tool_surfaces.golden` |
| Delegation tools | 6 `delegate_*` | `internal/agents/specs.go` |
| Event types | **22** | `internal/protocol/agent_events.go` |
| Layered guards | **14** guard scripts | `scripts/check_all.sh` |
| Top-level `internal/` packages | **38** | `internal/` |
| Compression thresholds | window ×0.75 / ×0.90, fallback 256000 / 180000 | `internal/compression/threshold.go` |
| Artifact summary budget | 500 tokens | `internal/artifact/summary.go` |
| Blueprint revisions kept | 5 | `internal/blueprint/revisions.go` |
| Steering text limit | 8000 runes per entry | `internal/steering/steering.go` |
| PTC script directory | `/tmp/ptc` | `internal/ptc/paths.go` |
| HTTP endpoints | 12 | `internal/http/server.go` |

---

## 2. Overall Architecture Layers

```mermaid
graph TB
    subgraph P["Presentation Layer"]
        TUI["TUI - Bubble Tea v2"]
        HTTPS["HTTP + WebSocket"]
        ACP["ACP stdio adapter"]
        PROMPT["--prompt single shot"]
    end

    subgraph C["Communication Layer"]
        DISP["messaging Dispatcher / Publisher"]
        PROTO["protocol event types (22)"]
    end

    subgraph E["Core Engine Layer app.Yagent"]
        DIR["Director + Planner main loop"]
        subgraph SA["Sub-Agents"]
            R["repo"]
            CO["coding"]
            CH["chat"]
            DV["devops"]
            BR["browser"]
            ME["delegate_meta plasma driver"]
        end
        subgraph SUP["Supporting Systems"]
            TS["toolspec + tools"]
            LLM["llm + models"]
            MEM["memory + rollout"]
            COMP["compression + thinklink"]
            EVID["blackboard + artifact + blueprint"]
            PL["plasma + ptc"]
            CTL["steering + pause + supervise + shutdown"]
        end
    end

    subgraph X["External Services"]
        CS["codeseek MCP stdio"]
        API["LLM Provider API"]
        CHR["browser-control to Chrome"]
        PY["python3 ptc_runner.py / plasma.pyz"]
    end

    TUI --> DISP
    HTTPS --> DISP
    ACP --> DISP
    PROMPT --> DIR
    DISP --> DIR
    DIR --> SA
    DIR --> SUP
    SA --> TS
    TS --> CS
    TS --> CHR
    TS --> PY
    LLM --> API
    DIR --> PROTO
    PROTO --> DISP
```

### Layer Descriptions

| Layer | Composition | Key constraint |
|---|---|---|
| Presentation | `internal/tui`, `internal/http`, `internal/acp`, `--prompt` in `main.go` | the presentation layer only does I/O and state projection; all business logic returns to `app.Yagent` |
| Communication | `internal/messaging` (publisher + dispatcher + 2 consumers), `internal/protocol` | one queue per consumer; critical events such as `user_help_*` bypass; 22 event types |
| Core engine | `app.Yagent` (one-shot assembly facade) → `Director` + `Planner` → 6 sub-agents; 8 supporting groups | `Init` is guarded by `sync.Once`; sub-agents are reachable only via `delegate_*` |
| External services | codeseek (MCP), LLM providers, real Chrome driven by `browser-control`, `python3` (ptc_runner / plasma.pyz) | everything goes through subprocesses or HTTP; secrets stay on the Go side |

> The dependency direction is enforced by guard scripts: `internal/agents/director` must not import
> `internal/agents`; `toolspec` / `blueprint` / `plasma` / `supervise` / `shutdown` are all leaf
> packages (see §18).

---

## 3. Agent System

`internal/agents` (138 entries) is the body of the agent domain: the Agent interface, the 6 built-in
profiles, the execution loop, the Director facade, note/artifact/blueprint tool wiring, the plasma
driver and resume all live here. The Director's main loop is split into the sub-package
`internal/agents/director` (non-test `.go` files are constrained to ≤300 lines).

### 3.1 Six Built-in Profiles

System prompts live next to their implementation and each is `//go:embed`-ed; the single exporter is
`LookupPrompt` in `internal/agents/prompt_export.go` (no duplicate embeds). Profiles (tool surfaces)
are defined in exactly one place — `BuiltinProfiles()` in `internal/toolspec/profiles.go`; `Meta` is
**not a built-in agent**, generation is the job of plasma/Python (ADR-15). Every profile sets
`RequiresExit: true`.

| Agent | Prompt file | Core responsibility | Surface | grant / deny |
|---|---|---|---|---|
| **director** | `director.prompt.md` | the only user interaction point and technical owner: analysis, step-by-step planning, delegation, strict review; never edits code | **26** | grant `fs_read,search_regex,context,tool_load,cog_deep,flow,delegate,external_read,skill,ptc`; deny `fs_write,shell` |
| **coding** | `coding.prompt.md` | autonomous software engineer: full read/write + shell + test verification; may delegate to browser | **38** | grant includes `fs_write,shell,cog_reflect,cog_subllm,cog_deep,cog_design,code_semantic,code_graph,checkpoint,external_write` (**the only profile holding external_write**); deny empty |
| **repo** | `repo.prompt.md` | read-only code analyst: semantic search + call graph + audits; may delegate to devops | **27** | grant `fs_read,search_regex,code_semantic,code_graph,context,tool_load,cog_deep,flow,delegate,external_read,skill,ptc`; deny `cog_reflect,cog_subllm,cog_design` |
| **chat** | `chat.prompt.md` | general Q&A, explanation, common sense, writing; no filesystem capability at all | **18** | grant `context,tool_load,cog_reflect,cog_subllm,cog_deep,flow,skill,ptc` |
| **devops** | `devops.prompt.md` | operations: mostly `run_bash` + read-only file inspection; no dedicated write-file tools | **21** | grant `fs_read,search_regex,context,tool_load,cog_reflect,cog_subllm,shell,flow,external_read,ptc` (no `skill`, no `external_write`) |
| **browser** | `browser.prompt.md` | real Chrome (CDP): read pages, click, fill forms, screenshot; no shell, no file writes | **28** | grant `context,tool_load,browser_observe,browser_act,browser_eval,browser_artifact,flow,ptc` |

Delegation tool naming: built-ins are `delegate_<agent>` — `delegate_repo` / `delegate_coding` /
`delegate_chat` / `delegate_devops` / `delegate_browser` / `delegate_meta`, all `tier=hot`;
`delegate_meta` is additionally `serial`, while `delegate_repo` / `delegate_chat` are read-only and
concurrency-safe.

### 3.2 Director and Planner Main Loop

`internal/agents/director` (43 entries) is grouped by responsibility:

| Group | Files | Responsibility |
|---|---|---|
| Main loop | `planner.go`, `planner_run.go`, `planner_llm.go` | `Planner` + `RunState` + `PlannerConfig`; single-step LLM calls; checkpoint and resume wiring |
| Compression | `planner_compress.go` | the two `compression.OverThreshold` call sites (hard threshold → emergency / ultimate compression) |
| Delegation | `planner_delegate.go`, `planner_delegation_budget.go`, `meta_handler.go` | delegation scheduling, un-delegated reminders, the Custom Agent registry (`List` / `Names` in lexicographic order) |
| Steering | `planner_steer.go`, `planner_steer_interrupt.go` | pull new user instructions from `steering.Mailbox`, interrupt streaming output when needed |
| Fault tolerance | `recovery.go`, `stop_kind.go`, `planner_provider_error.go` | circuit breaker and retry statistics; stop-reason vocabulary; provider error classification |
| State | `planner_memory.go`, `planner_rollout.go`, `planner_diag.go`, `metrics.go` | memory injection, rollout writing, diagnostics and metrics |
| Context | `board_index.go`, `project_context.go`, `toolargs_progress.go`, `exit_payload.go`, `types.go` | note index injection, project context, streaming tool-argument progress, the `agent_exit` payload, types |

Director-only mechanisms:

- **Un-delegated reminder**: when the model keeps answering without acting, it is reminded to
  delegate, with a quota of 3; once exhausted the turn ends with `plain_text` instead of an error.
- **Circuit breaker**: `internal/recovery` (closed / open / half-open); the threshold is no longer
  configurable — the old `[llm] circuit_breaker_threshold` key is gone, leaving the code default
  **0 = disabled**.
- **Activity watchdog**: every delegation is wrapped in `activity.WithIdleTimeout` (see §3.9).
- **Per-turn budget**: `[agent] max_parallel_delegations`; the old
  `max_delegations_per_turn` key is gone, so `delegate_*` calls per turn are no longer gated.

### 3.3 Sub-Agent Execution Loop

`RunAgentLoop(ctx, ExecutorConfig)` in `internal/agents/executor.go` is the single execution loop:

1. step-level retries (the old `[llm] step_retries` key is gone; `max_retries` is all that is left)
   with exponential backoff;
2. step-level compression checks (the two `OverThreshold` calls inside `executor.go`, located inside
   the retry loop);
3. the LLM call with `llmTimeout`, its streaming callback pushed out via `ai_chunk` events;
4. extract the `<thought>` block and write it to thinklink;
5. a plain-text reply → inject a reminder or finish, depending on configuration;
6. tool calls are handed to `internal/agents/toolbatch` for batched parallel execution;
7. `agent_exit` returns immediately.

`Surface` (`internal/tools/surface.go`) is the sub-agent's **only** source of tools (the old
`Adapters` list is gone). The termination decision for `agent_exit` exists in exactly one place:
`exitpolicy.Terminate` (`internal/agents/exitpolicy/exitpolicy.go`). The raw `agent_exit` arguments
are hard-capped at the code default **32768 bytes** (the old `[agent] max_exit_payload_bytes` key is
gone; the `YAGENT_MAX_EXIT_PAYLOAD_BYTES` env var still overrides it); an over-limit payload is rejected
with a hint telling the model to rewrite it. `exit_payload.go` parses it, and `toolresult` does the
closing unload.

Other execution-time files: `executor_steer.go` (consume steering at step boundaries), `spawn.go` /
`spawner.go` (sub-agent instantiation and `ExitSampling` handling), `tool_timeout.go`,
`tool_budget.go`, `tool_logger.go`, `toolargs_progress.go`, `module_docs.go` (nested document
injection, at most 3 files / 12 KB), `diagnostics.go`, `deps.go`, `ports.go` (narrow interfaces),
`types.go`.

### 3.4 Delegation Model

```
Planner's toolbatch call → directorToolRunner.Call (internal/agents/director_surface.go)
  → acquire a concurrency slot ([agent] max_parallel_delegations; the pool lives on this run's toolRunner)
  → activity watchdog
  → delegateTo (internal/agents/director_surface.go)
       packDelegateTask (internal/agents/director.go): blueprint prose + local docs + note index + context_refs
    → SpawnForDelegation creates a sub-agent instance → the sub-agent runs RunAgentLoop
  → note / artifact / blueprint are written to disk
  → FormatForDirector summary injected back into currentMemory through the outcome carrier
```

- **Synchronous and blocking**: `delegateTo` injects a result slot into ctx via
  `withDelegationOutcome`; the sub-agent runs to completion synchronously, `recordDelegationOutcome`
  writes the result back, then `injectSubAgentMemory` injects the memory.
- **Concurrency slots**: `max_parallel_delegations` defaults to 2, values ≤0 normalize to 2 and >8 to
  8; nested delegations (Repo → devops) own their own pool, so a parent never waits on a slot it holds
  itself. `YAGENT_CONCURRENCY=0` is the single switch that turns off concurrency at both layers.
- **Timeouts**: the delegation idle timeout is always derived from `[llm] timeout` as
  `max(10m, timeout + 5m)` (the old `[agent] delegate_idle_timeout` key is gone);
  `delegate_total_timeout` (omitted/0 → 20m, negative = explicitly unlimited) is the only delegation
  timeout key left in `[agent]`; the queue wait limit is fixed at 10m (the old `delegate_queue_timeout`
  key is gone) and **only fails that one queued call** — already running delegations continue and
  their results remain usable.
- **Lifecycle**: `internal/agents/delegate_lifecycle.go`, `internal/llm/delegate_lifecycle.go` and
  `internal/llm/delegate_queue_progress.go` own progress and events.

### 3.5 Custom Agents and plasma Generation

- `delegate_meta` is no longer a "Meta-Agent role" but the **plasma trampoline driver**: calling it
  drives `plasma.pyz` through the compile/verify pipeline — Go adjudicates, Python proposes (see §13).
- A generated agent name must be `snake_case` (`snakeCasePattern` in `internal/plasma/compile.go`;
  the comment states explicitly that it will be spliced into the `delegate_<name>` tool name, whose
  character set is constrained by providers).
- Once registered it becomes a permanent `delegate_<name>` tool and appears in the Custom Agents
  section of the system prompt (`registerCustomAgent`, `customAgentSpec`, `runCustomAgent` in
  `director_surface.go`).
- Related files: `plasma_meta.go`, `plasma_cli.go`, `plasma_load.go`, `plasma_gate.go`,
  `plasma_behavioral.go`, `plasma_fixture.go`, `plasma_defaults.go`, `trampoline.go`.

### 3.6 Read-Only Tool Parallelism

`internal/agents/toolbatch` (`plan.go` plans, `run.go` executes) merges **consecutive** read-only tool
calls within the same step into run groups executed concurrently. There is exactly one predicate:
`tools.Adapter.IsReadOnly()`, derived from `!Spec.Mutates && !Spec.Serial`. `[agent]
max_parallel_readonly_tools` defaults to 4 (≤0 → 4, >8 → 8, 1 = strictly serial). Synchronous tools
(delegation, `ask_user_for_help`, `agent_exit`) are **serial gates**: they block until the tool
returns and produce no rollout updates in the meantime.

### 3.7 Stop and Resume: Three Layers

| Layer | Mechanism | Implementation | Key property |
|---|---|---|---|
| **A pause gate** | wait at step boundaries, ctx is not cancelled | `internal/pause` (`From(ctx).Wait(ctx)`) | resuming continues in place without losing context; HTTP `pause_task` / `continue_task`, TUI pause key |
| **B checkpoint replay** | the terminal path writes a single `agent_checkpoint` (only coordinates that cannot be derived) | `internal/agents/checkpoint.go`, `git_checkpoint.go`, `resume.go`, `resume_state.go`, `resume_delegation.go` | resuming **does not go through the model**: a second tool output with the same `call_id` wins last-wins, **zero tokens** |
| **C degraded handoff** | `assessReplay` finds nothing replayable → the program generates a handoff report + a `status=degraded` note | `resume_delegation.go` | **degradation is not an error**; the `status` vocabulary deliberately has no `paused` |

`ScanResumeCandidates(dir)` in `internal/agents/resume.go` scans the rollout directory for sessions
carrying an interruption record (the scan lives in agents, **not** in memory);
`resume_delegation.go` reuses `compression.ResolveThreshold(model, 0)` to compute the replay budget.

### 3.8 Mid-Run Steering

`internal/steering/steering.go`: the `steering.Mailbox` mailbox, capped at `MaxTextLen = 8000` runes
per entry; when full it returns `ErrInterrupt`, which triggers stream discard (TUI side:
`tui_stream_discard.go`). Delivery paths: TUI `tui_steer.go` / HTTP `POST /api/steer_task` / ACP has no
dedicated entry. Consumption happens in `planner_steer.go` + `planner_steer_interrupt.go` and
`executor_steer.go` (sub-agents can be steered as well). See `docs/steering-design.md` for the design
details.

### 3.9 Sub-Package Overview

| Sub-package / file | Responsibility |
|---|---|
| `internal/agents/activity` | delegation activity watchdog: `WithIdleTimeout` derives idle/total timeouts; must be frozen explicitly while paused |
| `internal/agents/exitpolicy` | the single `agent_exit` termination decision shared by Director and sub-agents |
| `internal/agents/toolresult` | tool-result closing gate: over `tool_result_max_tokens` lands in an artifact with a summary line returned |
| `internal/agents/toolbatch` | read-only run-group planning + parallel execution (a leaf package with no business dependencies) |
| `internal/agents/resume.go` etc. | resume candidate scanning and replay/degradation decisions (see §3.7) |

---

## 4. Tool System

### 4.1 toolspec Capability Tags

`Spec` (`internal/toolspec/spec.go`) is the **single declaration point** for tool metadata, and
`Validate()` enforces a bidirectional 1:1 mapping with `schemas.json`.

| Field | Description |
|---|---|
| `Effect` | bitmask with 23 named bits: `fs_read, search_regex, code_semantic, code_graph, context, tool_load, cog_reflect, cog_subllm, cog_deep, cog_design, fs_write, shell, browser_observe, browser_act, browser_eval, browser_artifact, checkpoint, flow, delegate, external_read, external_write, skill, ptc`; the zero value is a fatal error in `Validate()` |
| `Frequency` | `Hot` / `Warm` / `Cold` — decides whether the declaration enters the deferred catalog |
| `Mutates` / `Serial` | `IsReadOnly() = !Mutates && !Serial`, the single predicate for read-only concurrency and serial gates |
| `NeedsAuth` / `PathParams` | authorization goes through `WorkspaceGuard`; invariant: `NeedsAuth == (Effect ∈ authEffects)` |
| `Trunc` | `TruncNormal` / `TruncFirst` / `TruncProtected` → `ToPriority()` 0 / 1 / -1 |
| `Display` | `DisplayFull` / `DisplayCompact` |
| `Brief` | ≤40 runes (`maxBriefRunes`), the one-line description used in the deferred catalog |
| `Build` | `func(*Deps) (ToolFunc, error)`; nil is an error |
| `BlocksOnUser` | requires `Serial` + `Hot` (e.g. `ask_user_for_help`) |
| `Callers` | `CallerDirect` / `CallerProgrammatic` / `CallerAll` — admission for PTC callbacks |
| `ModelSlot`, `ResultPaths`, `ResultBudgetExempt`, `Audience`, `Available` / `Describe` / `Inline` | model slot, result path metadata, whether the result is budget-exempt, audience gating, dynamic availability and display |

Derived constants (`internal/toolspec/effect.go`):

- `writeEffects = FSWrite | Shell | BrowserEval | ExternalWrite`: a hit forces `Mutates=true`;
- `authEffects` is the same set: a hit forces `NeedsAuth=true`;
- `flowEffects = EffectFlow | EffectToolLoad`: **always Hot**, otherwise the model cannot finish;
- `programmaticForbiddenEffects = Shell | Delegate | BrowserEval`: direct calls only, forbidden to
  PTC scripts.

Everything else is derived from these: concurrency (`IsReadOnly`), authorization (`authEffects`),
tiering (`Frequency` + the per-step declaration budget), truncation (`Trunc`), display
(`Display`/`Brief`). **Writing a switch or whitelist by tool name is forbidden** and is guarded by
`scripts/check_no_manual_lookup.sh`.

### 4.2 The 57 Tools in schemas.json

`internal/toolspec/schemas.json` has a top-level list of **57** entries = 51 static + 6 `ptc_*`:

| Family | Tool names | Count |
|---|---|---|
| File read/write/edit + directory/regex | `read_file`, `create_file`, `search_replace_in_file`, `delete_file`, `rename_file`, `list_dir`, `print_dir_tree`, `search_by_regex` | 8 |
| codeseek semantics + call graph (`RepoAll` = `code_semantic` + `code_graph`) | `semantic_search`, `query_code_skeleton`, `query_code_snippet`, `find_function_callee`, `find_function_caller`, `query_call_graph` | 6 |
| Cognitive family (`CogAll`) | `thinking`, `micro_agent`, `deepthinking`, `design` | 4 |
| Shell | `run_bash` | 1 |
| Flow control (`flow`) | `agent_exit`, `ask_user_for_help` | 2 |
| Delegation (`delegate`) | `delegate_repo`, `delegate_coding`, `delegate_chat`, `delegate_devops`, `delegate_browser`, `delegate_meta` | 6 |
| Git snapshots (`checkpoint`) | `git_checkpoint_create`, `git_checkpoint_list`, `git_checkpoint_rollback` | 3 |
| Browser (`browser_observe` + `act` + `eval` + `artifact`) | `browser_status`, `browser_open`, `browser_inspect`, `browser_snapshot`, `browser_click`, `browser_fill`, `browser_type`, `browser_press`, `browser_scroll`, `browser_select`, `browser_tabs`, `browser_wait`, `browser_screenshot`, `browser_eval` | 14 |
| Context / evidence retrieval (`context`) | `read_note`, `list_notes`, `read_artifact`, `search_artifact`, `read_blueprint` | 5 |
| Meta tools / skills | `load_tool`, `use_skill` | 2 |
| PTC (`ptc`) | `ptc_help`, `ptc_write`, `ptc_edit`, `ptc_read`, `ptc_check`, `ptc_run` | 6 |

Implementation grouping (`internal/tools`): `specs_file.go`, `specs_code.go`, `specs_cog.go`,
`specs_flow.go`, `specs_browser.go`, `specs_ptc.go`, `specs_skill.go`, with the corresponding
implementation files `file_operations.go`, `file_edit.go`, `search_operations.go`,
`repo_operations.go`, `system_operations.go`, `flow_control.go`, `cognitive.go`, `deepthinking.go`,
`design.go`, `micro_agent.go`, `cog_budget.go`, `browser_operations.go`, `ptc_operations.go`,
`skill_operations.go`, `mcp_specs.go`.
The Specs for the delegation / git snapshot / context tools live in `internal/agents/specs.go`
(`registerDelegateSpecs`, `registerContextSpecs` and the checkpoint trio in `init`); the
`read_blueprint` Spec is in `internal/agents/blueprint_tool.go`, and the `load_tool` Spec is in
`internal/tools/surface.go`.

### 4.3 Tool Surfaces and Baseline Snapshot

- `tools.Surface` (`internal/tools/surface.go`): resolves the `Adapter` list for an agent from its
  profile; the execution loop only ever asks `Surface.Lookup`.
- `internal/toolspec/profiles.go`: `ProfileDirector` / `Coding` / `Repo` / `Chat` / `DevOps` /
  `Browser` + `BuiltinProfiles()`, declaring grant/deny and `Promote`/`Demote` re-tiering (**the
  per-tool hot/cold configuration lists have been removed**; re-tiering happens in code only).
- `internal/agents/testdata/tool_surfaces.golden`: the **tool surface snapshot** of the 6 built-in
  profiles (one line per Agent — `N tools grant=[…] deny=[…]` — followed by one line per tool with
  `tier=hot|warm|cold` plus `ro`/`auth`/`serial`/`blocks`). Changing a profile necessarily changes the
  golden, and **that diff is the review artifact**; rewrite it with `-update`. Related test:
  `internal/agents/registry_gate_test.go`. `internal/toolspec/probe.go` and `rebuildSurface` in
  `internal/agents/director_surface.go` are the only rebuild entry points.

### 4.4 External MCP Tools

Third-party MCP tools discovered at runtime do **not** enter `schemas.json`, the golden file or the
registry:

| Item | Rule |
|---|---|
| Naming | `mcp__<server>__<tool>` (`ExternalToolName` in `internal/tools/mcp_specs.go`); validation regex `^mcp__[A-Za-z0-9_-]{1,59}$`, total length ≤64 |
| Default tags | `Frequency=Cold` (goes to the deferred catalog + `load_tool`), `Trunc=TruncFirst` (large bodies are re-fetchable), `Brief` = the first sentence of the description truncated to 40 runes (`maxExternalBriefRunes`) |
| Capability bits | third-party tools without annotations **always fall into `EffectExternalWrite`** (fail-safe), so `Mutates`/`NeedsAuth` are true; only an explicit read-only annotation yields `EffectExternalRead` |
| Channel | they reach `Surface.rebuild()` only through `Deps.ExternalSpecs`, so the 1:1 reconciliation, the golden probe and the plasma tool palette stay uncontaminated |
| Accounting | `ExternalAccount{Total,Registered,Excluded,ByReason}` records discovery / registration / rejection reasons |

### 4.5 Tool Call Chain

`tools.Adapter.Call` (`internal/tools/adapter.go`) is the single execution entry point:

```
JSON parse → WorkspaceGuard.Check / RequestAuth (internal/tools/workspace_guard.go)
  → user_confirm for dangerous operations (internal/tools/user_confirm.go, via user_help_needed/response events)
  → run fn
  → Marshal → toolresult.Gate (internal/agents/toolresult/budget.go)
```

- `WorkspaceGuard.Check` dispatches by `EffectOf` with only three branches: Shell / FSWrite /
  BrowserEval; `EffectExternalWrite` is in `authEffects` but has no dedicated dispatch branch yet
  (known gap: declaration and dispatch are not fully aligned).
- **Over-budget unload**: when a single tool result exceeds `[agent] tool_result_max_tokens`
  (default 4000), the full text lands in an artifact and a `TruncationNote` is returned; the model can
  fetch it back with `read_artifact`.
- `Adapter.IsReadOnly()` is derived from `!Mutates && !Serial` and shared by the `toolbatch`
  concurrency decision and the delegation slot decision.
- `Adapter.ToToolDef()` produces the LLM declarations and **must be sorted by name**, otherwise the
  provider's prefix cache is invalidated entry by entry.

### 4.6 Delegation Tools

6 `delegate_*` tools (declared by `registerDelegateSpecs` in `internal/agents/specs.go`, executed in
`internal/agents/director_surface.go`): names map 1:1 to the built-in profiles; `delegate_meta` goes
through the plasma driver instead; `delegate_repo` / `delegate_chat` are read-only and concurrency
safe; every `delegate_*` is a **synchronous gate**. Registering a Custom Agent appends
`delegate_<name>`.

### 4.7 Browser Tools

14 `browser_*` tools (`internal/tools/specs_browser.go` + `browser_operations.go`) drive the
out-of-repo `browser-control` subprocess through `internal/browserctl` (14 entries), which in turn
controls a real Chrome (CDP): `binary.go` (binary resolution), `spawn.go` (process start),
`session.go`, `manager.go`, `policy.go` (security policy), `render.go`, `config.go`, `context.go`,
`interfaces.go`. Security constraint: `browser_eval` belongs to `authEffects` and requires user
authorization; the `[browser]` section configures the launch parameters.

### 4.8 PTC

- 6 tools `ptc_help` / `ptc_write` / `ptc_edit` / `ptc_read` / `ptc_check` / `ptc_run` (Specs in
  `internal/tools/specs_ptc.go`, implementation in `ptc_operations.go`); the host kernel lives in
  `internal/ptc` (18 entries) — **this package implements no tools and does no gating**.
- Switches: `[tools.ptc] enable` (default false = no tool surface contains any `ptc_*`; the old key
  was `enabled`) and `python` (interpreter, default `python3`). `require_auth` (code default true) and
  `timeout` are old keys that TOML no longer reads.
- Paths: `rootDir = "/tmp/ptc"` in `internal/ptc/paths.go` (a package-level var, **not a config key**)
  → `/tmp/ptc/u<euid>/<projectID>/<name>.py`, `namePattern ^[a-z0-9_]{1,40}$` (reserved name `ptc`);
  the same directory also holds `<Dir>/.lock` and the auto-generated `<Dir>/ptc.pyi` (`RenderStub` in
  `stub.go`, generating TypedDict return types from the manifest, headed with a do-not-edit notice).
- **L0–L5 static diagnostics**: L0 compile · L1 guardrails · L2 structure · L3 call sites · L4 result
  fields · L5 budget precheck; `CheckSource` only runs L0–L5 (`spawn runner --check`, **no
  execution**), and `precheckSize` in `run.go` is the L5 precheck before writing.
- Budget values (`DefaultLimits()` in `internal/ptc/check.go`, aligned item by item with the defaults
  in `internal/config/ptc.go`): `MaxScriptBytes=24576`, `MaxLines=800`, `MaxToolCalls=32`,
  `MaxEmitBytes=16384`, `MaxResultBytes=262144`, `MaxDiagnostics=20`, `MaxDiagBytes=4096`,
  `MaxCheckFailures=5`.
- Subprocess protocol: `proc.go` (JSON-lines RPC frames + `frameLimit`), `run.go`, `cache.go`
  (validation cache), `edit.go` (atomic edit), `manifest.go`, `diag.go` (`BudgetIssues`). The child
  process command is `python3 -I -S -B` plus `ptc_runner.py`.

### 4.9 Context and Evidence Retrieval Tools

5 tools (implemented inside `internal/agents`, effect=`context`):

| Tool | Implementation file | Purpose |
|---|---|---|
| `read_note` | `read_note_tool.go` | read the full text of a blackboard note (paged) |
| `list_notes` | `list_notes_tool.go` | enumerate notes (one-line summaries) |
| `read_artifact` | `read_artifact_tool.go` | page an unloaded full text back within a token budget |
| `search_artifact` | `search_artifact_tool.go` | literal search across artifact bodies |
| `read_blueprint` | `blueprint_tool.go` | read the module / prose sections of the repo blueprint (see also `blueprint_view.go`) |

### 4.10 Deferred Tools and load_tool

The `[tools.deferred]` section: `enable` (false = emit the full declaration set at every step, no
catalog, no `load_tool`; the old key was the inverted `disable`), `budget_tokens` (per-step
declaration budget, default 2500; negative = no
budget, tier only by `Frequency`). `Warm` tools over budget are demoted to `Cold` in descending order
of declaration size. Declarations of `Cold` tools are only loaded on demand through `load_tool`;
`flowEffects` are always `Hot`. Catalog entries come from `internal/config/deferred_tools.go` and
`internal/toolspec/queries.go`; the `load_tool` Spec and implementation both live in
`internal/tools/surface.go` (it must be `Hot` and `TruncProtected`, otherwise the model would have to
fetch the schema for "how to fetch a schema").

---

## 5. LLM Engine

`internal/llm` (39 entries, including `scripted/`) is the only model invocation layer.

### 5.1 Engine Interface and Decorators

| File | Purpose |
|---|---|
| `engine.go` | the single signature `Engine.GenerateContent(ctx, messages, tools, opts)` |
| `engine_openai.go` | `api_format = "openai"` compatible implementation (OpenAI / DashScope / DeepSeek / vLLM / Ollama and any OpenAI-compatible endpoint) |
| `engine_anthropic.go` | `api_format = "anthropic"`: in-house Anthropic Messages engine (Extended Thinking) |
| `tracing.go` | chat span and prompt/completion bodies — the single observability starting point |
| `messages.go` | `NormalizeMessages`, `MergeConsecutiveAssistants`, `repairToolCallPairs` (**one missing tool result means a provider 400**), `dropEmptyMessages`, `ensureValidStart` |
| `tool_arguments.go`, `toolargs_progress.go` | streaming tool-argument parsing and progress |
| `llm.go` | `Client`: `SetAgentProvider` / `GetAgentProvider` / `SetToolProvider` / `GetToolProvider` / `SwitchProvider` (a lock-protected runtime override table) |

`Logging`, `Routing` and `Fallback` are all **same-signature decorators** that can wrap each other
layer by layer; `assembly_test.go` in `app` enforces that the RoutingEngine wrapper is not dropped.

### 5.2 Dual api_format and Providers

- provider = `api_base_url` + `api_key` (or `api_key_env`, expanded once at load time); there is no
  vendor-specific client.
- `reasoning_effort`: on the openai side it is forwarded verbatim together with
  `thinking={type:enabled}`; on the anthropic side it maps to `thinking.budget_tokens` (low / medium /
  high / max = 1024 / 8192 / 24576 / 32000, and `max_tokens` is raised to budget+4096 while
  `temperature` is forced to 1.0).
- `temperature = 0` always means "not set" (the field is omitted and the server default applies).
- `max_tokens`: call-level override > provider level > omitted (required on the anthropic side,
  fallback 8192).
- the context window comes from the model catalog only (`models.ContextWindow`) — the provider-level
  `context_window` key is gone; the TUI progress bar and the compression thresholds read the same
  catalog value.

### 5.3 Automatic Routing: RoutingEngine

`internal/llm/router.go`: `TierFast` / `TierBalanced` / `TierHigh`, `ParseTier`, `WithTier` /
`TierFrom` (passing a tier through ctx). `defaultBaselines`: devops = fast; repo / chat / coding /
browser = balanced; meta / director = high (overridable via `[llm.routing.baselines]`).

`[llm.routing] mode = "auto"` (an empty value is also auto) scores all configured models against the
embedded benchmark catalog at startup and takes top = high-IQ, median = balanced, lowest = fast; every
delegation first classifies task difficulty and then selects a tier, while `deepthinking` always uses
the high-IQ tier. Scoring uses the strict intersection of the candidate model's benchmark entries,
with `ai_score = Σ(score × weight)` (DeepSWE / SWE-Bench Pro / GPQA Diamond weigh 1.5). Fewer than 3
scorable candidates or an empty intersection falls back to fixed behavior. `mode = "fixed"` disables
routing; the TUI can switch it at runtime and writes that line back to the config. `app`-side entry
points: `SetRoutingMode`, `GetRouteSnapshot`.

### 5.4 Resilience and Failover

| File | Mechanism |
|---|---|
| `fallback.go` | provider/model fallback chain: `fallback_providers` accepts the shorthand (declaration order) and the full form with `weight`; the old `[llm] enable_fallback` key is gone (see the note below) |
| `netretry.go` | transient network error classification + exponential backoff (engine-level `max_retries`, total requests = value + 1; SDK built-in retries are disabled) |
| `call_timeout.go` | per-call timeout (`[llm] timeout`, default 10m; runtime precedence: TUI Alt+M panel > config > 10m) |
| `slow_call.go` | slow-call observability |
| `stream_watchdog.go` | streaming watchdog (layered coverage of the different kinds of silence, see the streaming liveness notes under `[llm]`) |
| `provider_error.go` | provider error classification, used by the compression predicate (`CompactionReasonProviderError`) and by the Director's `planner_provider_error.go` |
| `inflight.go` | process-wide in-flight request cap `max_in_flight_requests` (default 8; retries and streams both hold a slot) |

> `[llm] enable_fallback` is gone from the schema, but `Config.LLM.EnableFallback` remains an
> **internal** field (`internal/llm/llm.go:396` uses it as the gate) with no TOML key of its own:
> `normalizeLLM` (`anyFallbackProviders` in `internal/config/raw.go`) derives it from the provider
> lists — **a non-empty `fallback_providers` on any provider turns failover on**. No extra switch is
> (or can be) written; old→new mapping: [config-guide.md](./config-guide.md) §7.

### 5.5 Model Catalog models.json

`internal/models` (`Load` / `LoadFile` / `ContextWindow` / `Benchmarks` in `catalog.go`,
`autoupdate.go`, `score.go`): load order `~/.yagent/models.json` → fall back to the embedded
`dist/data/models.json` (`//go:embed dist/data/models.json` in `embed.go`); `StartAutoUpdate`
re-downloads in the background and hot-reloads when the local file is missing or its mtime is over a
week old. Lookup is three-level: full id → bare name → fuzzy (Levenshtein). The only consumers are the
**context window** (compression thresholds and the TUI progress bar) and routing scores.

### 5.6 Three-Level Provider Override

`config.Config.ResolveProvider(agentName, toolName)` (`internal/config/config.go`):
① `resolveToolProvider` (`[llm.tools] <tool>`) → ② `resolveAgentProvider` (`[llm.agents] <agent>`,
recognizing the seven names director / coding / repo / chat / devops / browser / meta) → ③
`GetProvider` (`[llm]`'s `use_provider`). `[llm.routing]`'s automatic routing sits on top of these
static settings; a model hand-picked in the TUI sits on top of that.

### 5.7 The scripted Engine

`internal/llm/scripted` is a deterministic `Engine` (shared by production and tests): identity-keyed
step replay, `CallsFor` / `Calls` recording, `SetExhaust`. Plasma's stage 5a fixtures and the
concurrency and compression tests all run on it; its import constraints are guarded by
`scripts/check_llm_scripted.sh`.

---

## 6. Memory System

`internal/memory` (24 entries); the legacy local and shared memory abstractions have been removed
(see Appendix C.1).

| Item | Location | Notes |
|---|---|---|
| `ConversationMemory` | `memory.go`, `context.go` | one memory reused across turns; the `IsSubAgent` section distinguishes Director from sub-agents |
| rollout write side | `rollout_writer.go`, `rollout_types.go`, `rollout_stop.go` | Codex-compatible JSONL written to `~/.yagent/data/rollout/<projectID>/`; a full queue blocks rather than dropping; `rollout_types.go` holds the compression predicates and the stop_reason constants (including `CompactionReasonProviderError`) |
| rollout read side and replay | `rollout_reader.go`, `rollout_replay.go`, `rollout_convert.go`, `rollout_checkpoint.go` | `ReadRolloutForReplay(path, ReplayOptions) (*Replay, error)` |
| sessions and context | `rollout_sessions.go`, `rollout_ctx.go` | `generateSessionID`, `WithRolloutSessionID`, `DelegationIDFrom` |
| resume candidate scan | **not in memory**: `ScanResumeCandidates(dir)` in `internal/agents/resume.go`, with `resume_state.go`, `resume_delegation.go` | see §3.7 |

Task data (kept separate from rollouts) is owned by `internal/datamanager` (5 entries, `data_manager.go`
+ `index.go`): task-memory JSONL read/write plus an index, flushed with a 5s debounce
(`NewDataManager` / `Start` / `FlushAll` / `Stop`).

---

## 7. Event and Message System

### 7.1 Publish-Subscribe Mechanism

`internal/messaging` (10 entries): `message_publisher.go` (the single publishing point, uniformly
stamping `DelegationID` and `Seq`), `message_dispatcher.go` (one queue per consumer; critical events
such as `user_help_*` bypass so they are never lost), `message_consumer.go`, `message_event.go`
(`Event` + `Clone`), `consumers/`. The client integration point is
`app.Yagent.IntegrateMessaging(dispatcher)`; HTTP creates one Dispatcher + WebSocketConsumer per task
and `defer dispatcher.Shutdown()`.

### 7.2 The 22 Event Types

The `EventType` constants in `internal/protocol/agent_events.go` (plus `EventTypeRegistry` and
`EventRenderHints`):

| Group | Events |
|---|---|
| Model and session | `model_info`, `status_update`, `thinking` |
| LLM calls and streaming | `llm_call_start`, `llm_call_end`, `ai_response`, `ai_stream_start`, `ai_chunk`, `ai_stream_end` |
| Tools | `tool_call_start`, `tool_call_result`, `tool_call_error` |
| Context and external services | `context_loaded`, `commit_context_loaded`, `mcp_server_status` |
| User interaction | `user_help_needed`, `user_help_response` |
| Task lifecycle | `task_complete`, `task_paused`, `task_resumed`, `conversation_result`, `conversation_error` |

### 7.3 Consumers

`internal/messaging/consumers/` keeps only 2: `tui.go` (`TUIConsumer`, reads stdin and writes stdout)
and `websock.go` (`WebSocketConsumer`). **ACP does not register a TUIConsumer** — `internal/acp/runner.go`
calls `RegisterConsumer(s)` itself and adds `newPermissionConsumer`, because registering a TUIConsumer
would swallow the JSON-RPC channel.

### 7.4 protocol and agent-events.yaml

The `protocol/` directory contains only `README.md`, `agent-events.yaml`, `agent-events.schema.json`,
`go/agent-events.go`, `ts/agent-events.ts` and `ts/render-mapping.ts` (**there is no `schema/`
directory**). The nominal SSOT is `agent-events.yaml`, generated by `scripts/protoc-gen-yagent`; but
`agent-events.yaml` currently lags behind the code (it lacks `model_routed`,
`context_*_compressed` and `thinklink_entry`), and although `internal/protocol/agent_events.go` is
marked `DO NOT EDIT` it contains hand-written types, so **the generator cannot be re-run wholesale**.
The runtime source of truth is `internal/protocol/agent_events.go`.

---

## 8. Context Compression Engine

`internal/compression` (13 entries): `compressor.go` (tier-1 orchestration), `emergency.go` (tier 2),
`truncate.go` (`OverThreshold` and token-budget helpers), `truncate_results.go` (threshold constants),
`threshold.go` (threshold resolution), `options.go` (`DefaultOptions`).

### 8.1 Thresholds

| Item | Fact |
|---|---|
| Soft threshold | `min(model catalog limit.context × 0.75, context_compression_threshold)`; only when neither is available does it fall back to 256000. Resolution precedence: `YAGENT_COMPRESS_THRESHOLD` (debug override) → `[compression] context_compression_threshold` (config layer; 0 / omitted skips this step) → catalog → `DefaultContextCompressionThreshold` (256000) |
| Hard threshold | `min(180000, limit.context × 0.90)` (`DefaultContextCompressionHardThreshold`); raised to the soft threshold when it falls below it |
| API | `ResolveThreshold(model, configured)`, `ResolveThresholdInfo(model, configured) *ThresholdInfo{Soft,Hard,SoftSource,HardSource,Window}`, `ResolveThresholds`; `Source ∈ {env, configured, catalog, default, soft}` |
| Trigger predicate | **the single implementation is `OverThreshold(messages, prefix, threshold)` in `truncate.go` (strictly greater)**; 4 call sites: two in `internal/agents/executor.go`, two in `internal/agents/director/planner_compress.go` |
| Measurement | the previous step's `Usage.TotalInputTokens` + a local estimate |

Scope: Director and Repo / Coding / DevOps / Browser; **Chat and Meta are never compressed**.

### 8.2 Three Tiers of Compression

| Tier | Trigger | Approach | Implementation |
|---|---|---|---|
| 1: rule truncation | soft threshold | truncate over-budget tool results by `Trunc` priority (keeping `tool_result_keep_tokens`, default 200 tokens) | `compressor.go` + `truncate_results.go` |
| 2: emergency compression | hard threshold | LLM-summarize the Thinklink Thought & Plan blocks and replace the history | `emergency.go` |
| 3: ultimate compression | hard threshold + switch + non-empty thinklink store | **rebuild** the context from the thinklink journal (keeping all Thought & Plan blocks, decremented one by one by the loop guard when over budget) | `compressor.go` + `internal/thinklink` |

### 8.3 Switches and Parameters

| Config key | Notes |
|---|---|
| `[compression] level` | the **only** compression switch: `off` = no compression · `soft` = tool results only · `full` = tool results + ultimate compression (default `full`) |
| `[compression] context_compression_threshold` | soft-threshold config layer; **0 or omitted = code default** (resolved from the model catalog window). Settable from the compression row of the `alt+m` model settings panel (empty = the key is removed; takes effect on the next session) |
| `[compression] tool_result_keep_tokens` | tokens kept per tool result after tier-1 truncation; 0 or omitted = 200 (filled in by `validate`). Set from the same compression row |
| `YAGENT_COMPRESS_THRESHOLD` | debug environment variable with the highest precedence |
| `[agent] tool_result_max_tokens` | write-side budget for a single tool result (default 4000; beyond that it lands in an artifact) |

The `[enhanced_commander]` section itself is still gone (`enable_context_compression` /
`enable_ultimate_compression` are derived from `[compression] level`, see `normalizeCompression` in
`internal/config/raw.go`, together with the earlier-removed tier-3 keep-count key). The two numeric
keys now live in `[compression]` and are decoded in place into `EnhancedCommanderConfig`; 0 still
means "take the `internal/compression` code default" (soft threshold 256000, tier-1 keeps 200
tokens).

---

## 9. Thinklink Journal

`internal/thinklink` (4 entries) = `thinklink.go` (storage) + `thoughtplan.go` (Thought & Plan
parsing).

| Item | Fact |
|---|---|
| Storage | `Store`: `AddUserInput`, `AddThoughtPlan`, `Snapshot`, `Seed`, `Len`, `Count`, `NewStore(maxEntries)`; ring capacity `DefaultMaxEntries = 200` |
| Extraction | `ExtractThoughtBlocks` / `SplitThoughtBlocks`: regex-match `<thought>…</thought>` and separate the block from the surrounding prose |
| Parsing | `ParseThoughtPlan` → `ThoughtPlan{Goal, Step, Reason, Plan []PlanItem}`; plan-item states `[x]` done / `[>]` in progress / `[ ]` pending / `[-]`; `PlanStatus.Marker()` writes them back |
| Validation | `ThoughtPlan.Validate()` returns a list of problems: balanced delimiters, exactly one block per turn, non-empty `goal` and `reason`, at most one `[>]` item |
| Usage | it is the **only source of plan data** for Director and sub-agents, and the **rebuild material** of tier-3 (ultimate) compression (`RebuildPrompt(keepPlans)`) |
| Known pain point | parse failures raise no error and are silently lost — once a block is swallowed, the rebuild material is missing with it |

On the event side there is `thinklink_entry` (not registered in `protocol/agent-events.yaml`, see
§7.4).

---

## 10. Artifact Store

`internal/artifact` (10 entries): `store.go`, `format.go`, `summary.go`, `gc.go`.

| Item | Fact |
|---|---|
| Summary budget | `DefaultBudgetTokens = 500` in `summary.go` (**token-denominated**, not bytes); `Reduce(fullText, id, budgetTokens)` returns a summary plus a truncated flag |
| Format | `schemaVersion = 2`: writes are always 2, reads accept 1 and 2; v2 = front-matter (JSON) + raw body (`encodeArtifact` / `decodeArtifact` / `splitFrontMatter`) |
| ID shape | `Ref{ID, CharCount}`; IDs look like `{8-digit date}-{6-digit time}-{8-digit hex}` (`idPattern`); on-disk path `{root}/{projectID}/{id}.json`, with `projectIDPattern ^[A-Za-z0-9_]{1,128}$` to prevent directory traversal |
| Read/write | `NewStore(root)` / `DefaultStore()`, `Save` / `SaveWithKind` / `UpdateSummary` / `Load` / `LoadMeta` / `List` / `LoadFullText` / `TotalLines`; streaming reads keep large files from being loaded whole into memory |
| Retrieval | tools `read_artifact` (paged by a token budget, default 2000) and `search_artifact` (whole-answer default 2500, up to 200 hits); the whole `[artifact]` section is gone, so both budgets are the `internal/config/artifact.go` code defaults |
| GC | `gc.go`: cleans up by TTL (0 = never delete) and per-project file quota (0 = no quota), both off by default (the old `[artifact] ttl` / `max_files_per_project` keys are gone); **artifacts still referenced by a note or a message are not exempt from GC** |
| Unload points | ① a delegation result over the summary budget (`internal/agents/result.go`); ② a single tool result over `tool_result_max_tokens` (`internal/agents/toolresult/budget.go`) |

---

## 11. Blackboard Notes

`internal/blackboard` (14 entries): `board.go`, `note.go`, `handoff.go`, `index.go`, `resolve.go`,
`context.go`, `gc.go`.

| Item | Fact |
|---|---|
| One delegation = one note | the note **body is the deliverable itself**; the front-matter is the `Handoff` struct (`handoff.go`); `noteSchemaVersion = 2` |
| Derived index | `BuildIndex(boardID, opts)` in `index.go` **rescans the disk on every call**; the index never enters `ConversationMemory` and never enters the rollout — that is the only reason it survives compression |
| Index constants | anchor prefix `IndexHeaderPrefix = "## Board Index ("` (idempotent detection); `DefaultIndexMaxNotes = 12`, `DefaultIndexLineChars = 160`; `IndexOptions{MaxNotes, LineChars}`, with `IndexOptionsFromConfig` translating zero semantics (`MaxNotes == 0` means **no index is generated**) |
| Read/write API | `WriteNote(NoteInput)`, `ReadNote(boardID, ref)`, `ListNotes(boardID, agent, maxEntries)`; directories via `NotesRootDir()` / `BoardDir` / `AgentDir`; writes go through `AtomicWrite` |
| Tool surface | `read_note` / `list_notes` (`context` family, `Warm`, `Callers: CallerAll`; `read_note` results are exempt from the result budget gate, `list_notes` is not) |
| Config | TOML only reads `[blackboard] index_max_notes` (0 = no index); `index_line_chars` (160), `summary_max_runes` (1200), `ttl` (168h) and `max_notes_per_board` (200) are **removed keys** that now take code defaults |
| Cleanup | `gc.go` reclaims by ttl and per-board quota; `context.go` produces the index context used for injection |

`context_refs` in delegation arguments is **emphasis, not admission**: a reference pointing at a
non-existent note is not rejected, it is simply ignored.

---

## 12. Blueprint Repository Knowledge

`internal/blueprint` (39 entries) is the **only repository-level persistent knowledge write channel**
(the key-value repository memory cache and knowledge injection were removed entirely on 2026-10-22).

| Item | Fact |
|---|---|
| Two layers | the **derived layer** (directory skeleton / dependency edges / atoms; `scan*.go` + `derive.go` + `fold.go` + `merge.go` + `index.go` + `atom.go` + `freshness.go`) is **never persisted** and recomputed from the repository every time; the **persistent layer** (prose; `prose.go` / `section.go` / `doc.go` / `store.go`) is written to disk |
| Only write channel | `agent_exit.blueprint[]` → `internal/agents/blueprint_commit.go`; persistence happens only at the Repo/Coding completion seam |
| Revision rotation | `revisions.go`: `RevisionsKeep = 5`, file name `20060102T150405Z-<4 random hex>.md` (lexicographic order = time order); `SaveRevision` / `ListRevisions` / `RevisionsDir`; failures only warn and never panic ("if you deleted the wrong thing there must be an Undo") |
| Location | source of truth `~/.yagent/data/blueprint/{projectID}/blueprint.md`; the workspace copy is written only when `export_path` is non-empty, and that copy is an idempotent export that is **never a writable source** |
| Read channel | the `read_blueprint` tool (`internal/agents/blueprint_tool.go`, `blueprint_view.go`) + permanent injection via `[blueprint] inject_into = ["director","repo","coding"]` (`[]` = inject nowhere); `index_max_tokens` (1000) and `prose_budget_tokens` (1500) are **removed keys** that now take code defaults |
| Guards | `guard.go` (pre-write validation), `gc.go`, `display.go`, `prosepath.go` |
| Leaf-ness | depends only on `internal/projectid` and `internal/util`, guarded by `scripts/check_blueprint_leaf.sh` |

---

## 13. Plasma

Plasma = the **Go mechanism layer** (`internal/plasma`, 35 entries) + the **Python strategy layer**
(top-level `plasma/`, a stdlib-only zipapp packaged as `dist/bin/plasma.pyz`). The iron rule of the
split: **Go adjudicates, Python proposes; LLM calls and streaming always stay in Go, and Python never
touches a provider, never holds secrets and never touches the workspace**. The full design is in
[docs/plasma-architecture.md](plasma-architecture.md).

### 13.1 Key Files in internal/plasma

| File | Purpose |
|---|---|
| `compile.go` | `Compiler{Palette, EscalationApproved}`: `Compile` runs stages 1–4, `loadReport` runs 1–3; banner constants `LLMTimeoutMin/Max`, `MaxStepsMin/Max = 1/500`, `ParallelToolsMax = 8` |
| `elaborate.go` | minimal spec → IR |
| `ir.go`, `diag.go` | IR structure and the diagnostic code table (single source, `PLS-0xx…7xx`) |
| `consistency.go` | stage 4: prompt↔schema parameter-name reconciliation + `tokenutil.EstimateTokens` + `ThoughtPlan.Validate` |
| `palette.go` | `PlasmaPalette`: the palette is the read-only family, sharing its source with `ValidateDynamic`/`ValidateProfile` |
| `fixture.go`, `fixture_workspace.go` | stage 5a: auto-generate fixtures and run them with `llm/scripted` |
| `link.go`, `store.go`, `manifest.go` | `LoadLink`, store persistence/reading, the capability code list (published to Python) |
| `grade.go`, `report.go`, `suggest.go`, `proposal.go`, `telemetry.go` | grading, reports, suggestions, proposal persistence, telemetry |
| `render.go`, `workdir.go` | rendering and the trampoline work directory |

### 13.2 Six Compile Stages and Load-Time

| # | Stage | Basis of the check | Code family |
|---|---|---|---|
| 1 | **Parse** | IR schema + normalization | PLS-0xx |
| 2 | **Resolve** | live registry `MatchNames` (did-you-mean) | PLS-1xx |
| 3 | **Typecheck** | `PlasmaPalette` + the same source as dynamic validation + knob ranges | PLS-2xx |
| 4 | **Consistency** | prompt↔schema parameter names, token estimate, `ThoughtPlan.Validate` | PLS-3xx |
| 5 | **Verify** | 5a auto-generated fixtures + `llm/scripted` (offline); 5b real LLM (**offline only**) | PLS-5xx |
| 6 | **Emit** | `util.AtomicWrite` + sha256 + grade + immutable fixtures | PLS-6xx |

**Load time** (not a stage): store → recompute hash → re-check stages 2–3 → `LinkPlan` → `Surface.Add`;
load time **does not run stage 4** (no token counting), and a hash drift rejects the load (PLS-7xx).

### 13.3 Trampoline and Work Directory

`workdir.go`: the bidirectional exchange between Go and Python rides on **JSON files in a working
directory plus exit codes**. Exit code contract: `0` done, `1` business failure, `2` usage error,
`3` killed by timeout, **`4` = one LLM sample needed** (`ExitSampling`, a normal signal rather than a
protocol error). Files: `req.json` / `manifest.json` (written by Go), `state.json` /
`llm_req_NNN.json` / `bundle.json` (written by Python), `llm_resp_NNN.json` / `diagnostics.json`
(written by Go). The work directory is created in the system temp directory (`plasma-*` under
`os.TempDir`, mode 0700) and **never lands in the user's repository**. Go-side drivers:
`internal/agents/plasma_meta.go`, `trampoline.go`, `spawner.go`.

### 13.4 The plasma/ Python Strategy Layer

| File | Purpose |
|---|---|
| `__main__.py`, `cli.py` | zipapp entry point and subcommand dispatch |
| `generate.py` | generate candidate agent bundles |
| `author_fixtures.py` | auto-author structural fixtures |
| `judge.py` | judge candidate quality |
| `explain.py` | explain compile/diagnostic codes |
| `evolve.py` | offline evolution: telemetry → fitness → candidates → compile/fixtures/judge |
| `propose.py` | the runtime proposal entry point (driven by `delegate_meta`) |
| `contract.py`, `manifest.py`, `sampling.py`, `state.py` | contract validation, manifest read/write, LLM sampling request wrapping, state files |
| `prompts/generate_seed.md` | the seed prompt for the generate stage |
| `testdata/contract/`, `tests/` | contract fixtures and 6 test modules (`test_contract`, `test_evolve`, `test_generate`, `test_judge`, `test_offline`, `test_propose`) |

### 13.5 CLI

Packaged by `scripts/build_plasma.sh` → `dist/bin/plasma.pyz` (sync enforced by
`scripts/check_plasma_pyz_sync.sh`). Go-side subcommands (`cmd_plasma*.go`):
`yagent plasma compile|test|sample|manifest|list|promote|propose|evolve` (plus the in-TUI entry points
`tui_plasma.go` / `tui_proposals.go`).

---

## 14. External Service Integration

### 14.1 codeseek

| Item | Fact |
|---|---|
| Shape | Rust submodule `codeseek/` (a standalone Cargo + TypeScript project): code indexing, semantic search, call graph |
| Transport | MCP (stdio JSON-RPC). Every MCP tool on the server side **re-execs its own binary** to run the matching CLI subcommand: stdout/stderr are captured separately, on success only stdout is taken and `from_str`-parsed, then pretty-printed into a single text block; all logging goes to stderr so stdout stays pure JSON |
| Distribution | `dist/bin/codeseek` is embedded by `//go:embed dist/bin/*` and extracted to `~/.yagent/bin/codeseek` at startup |
| Config | `[llm.codeseek] binary_path` (empty = use the extracted embedded binary; if neither exists MCP is off and agents fall back to plain file tools); `mcp_args` / `request_timeout` / `ready_timeout` are removed keys that now take code defaults (argv `serve --mcp`) |
| Tools exposed to the model | 6: `semantic_search`, `query_code_skeleton`, `query_code_snippet`, `find_function_callee`, `find_function_caller`, `query_call_graph` (the `RepoAll` capability bit) |
| Index not ready | see `ErrIndexBuilding` in §14.3 |

### 14.2 browser-control

`dist/bin/browser-control` (embedded, extracted to `~/.yagent/bin/`) is a separate subprocess that
launches and controls a real Chrome (CDP). The Yagent-side wrapper is `internal/browserctl`
(`manager.go`, `session.go`, `spawn.go`, `binary.go`, `policy.go`, `render.go`, `config.go`,
`context.go`, `interfaces.go`). `[browser] enable` defaults to **true** (schema v2 renamed the old
`enabled` key to `enable` and dropped the "the boolean has no default, it must be stated explicitly"
trap); `Manager.Probe` only checks that flag and whether the browser-control binary resolves. If
either fails, `delegate_browser` degrades to "unavailable + reason + remediation hint".

### 14.3 MCP Client (internal/mcp)

`internal/mcp` (7 entries): `client.go`, `manager.go`, `protocol.go`.

| Item | Fact |
|---|---|
| Transport | JSON-RPC over stdin/stdout with a subprocess only, with handshake retry backoff; **there is no HTTP/SSE transport in the code** |
| Startup | `Manager.Start` only **spawns the subprocess synchronously**; `initialize` / `tools/list` are asynchronous, so startup never waits for MCP |
| Config | TOML only reads `[mcp] enable` (kill-switch `YAGENT_MCP=0`), `status_line` and `max_tools_per_server` (default 40, truncated by name order); `startup_timeout` / `reconnect_backoff` (5s doubling up to 5m) / `max_reconnects` (default 3, then offline) / `status_max_lines` are **removed keys** that now take code defaults |
| Per server | `[[mcp.servers]]`: `name` (becomes the tool-name prefix, `codeseek` is reserved), `command`/`args`/`env`, `enabled`, `request_timeout`, `working_dir`, `allow_write` (write tools are **not registered at all** by default), `read_only` (names trusted as read-only even without annotations), `tools`/`exclude` whitelists |
| Not-ready semantics | `IsAlive` only reflects `alive && !stopped`; with `initialized=false`, `CallTool` returns `ErrIndexBuilding` + `IndexBuildingMessage` immediately (suggesting `read_file`/`list_dir`/`search_by_regex`/`print_dir_tree` instead). Therefore **"index still building" and "initialize failed permanently" are indistinguishable at the client layer** |

---

## 15. Presentation Layer

### 15.1 TUI

`internal/tui` (123 entries) + `common/` (6) + `components/` (28) + `layout/` (1, `engine.go`). Entry
point: `StartTUI(taskFilePath, *app.Yagent, *http.TaskManager, *datamanager.DataManager,
*config.Config)` in `internal/tui/tui_helpers.go`. Bubble Tea **v2**.

| Group | Key files |
|---|---|
| Model and views | `tui_model.go`, `tui_update.go`, `tui_update_keys.go`, `tui_update_commands.go`, `tui_update_tasks.go`, `tui_update_timeline.go`, `tui_update_system.go`, `tui_update_autocomplete.go`, `tui_view.go`, `render.go`, `tui_body.go`, `tui_chrome.go`, `types.go` |
| Interaction | `tui_keymap.go`, `tui_completion.go`, `tui_fzf.go`, `tui_search.go`, `tui_tabs.go`, `tui_dialogs.go`, `tui_history.go`, `tui_tasks.go` |
| Lifecycle | `tui_resume.go` / `tui_resume_list.go` / `tui_resume_stop.go`, `tui_steer.go`, `tui_stream_discard.go` |
| Panels | `token_panel.go`, `latency_panel.go`, `compress_panel.go`, `tui_dashboard.go`, `tui_startup_cards.go` |
| Setup wizard | `setup.go`, `setup_embed.go`, `setup_keys.go`, `setup_presets.go`, `setup_render.go`, `setup_screens.go` (`tui.RunSetup`) |
| Specialized panels | `tui_plasma.go`, `tui_proposals.go` (plasma and proposals), `tui_thinklink_fork.go`, `tui_thinklink_fullscreen.go`, `tui_timeline_fullscreen.go` (thinklink and timeline) |
| Asking the user (`ask_user_for_help`) | `ask_budget.go`, `ask_keys.go`, `ask_panel.go`, `ask_reader.go`, `ask_state.go`, `ask_wrap.go` |
| Profiles | `tui_profile.go`, `tui_profile_create.go` |
| Foundations | `i18n.go`, `styles.go`, `anim.go`, `dim.go`, `common/`, `components/`, `layout/` |

Submitting again while a task is running goes through the steering mailbox (`tui_tasks.go`) instead of
being silently dropped.

### 15.2 HTTP and WebSocket Service

`internal/http` (10 entries): `server.go`, `task_manager.go`, `task_executor.go`, `task_gate.go`,
`websocket.go`, `types.go`. There are **12** endpoints in total (`internal/http/server.go`):

| Method | Path | Handler |
|---|---|---|
| GET | `/ws` | anonymous (melody broadcast) |
| POST | `/api/start_task` | `handleStartTask` |
| POST | `/api/load_task` | `handleLoadTask` |
| GET | `/api/task_status` | `handleTaskStatus` |
| POST | `/api/cancel_task` | `handleCancelTask` |
| POST | `/api/pause_task` | `handlePauseTask` |
| POST | `/api/continue_task` | `handleContinueTask` |
| POST | `/api/steer_task` | `handleSteerTask` |
| GET | `/api/memory` | `handleGetMemory` |
| DELETE | `/api/memory` | `handleClearMemory` |
| GET | `/api/memory/:type` | `handleGetMemoryByType` |
| GET | `/api/history` | `handleListHistory` |

There are **no** provider / plasma / blueprint endpoints. Besides the four task states there is
`paused`. `NewTaskContext` wires the pause gate and the steering mailbox; each task gets one
Dispatcher + WebSocketConsumer. With `--port 0` the port is auto-probed starting at 9800. The
root-level `task_timeout` only applies to HTTP mode.

### 15.3 ACP Adapter Layer

`internal/acp` (11 entries): `agent.go` (implements `acpsdk.Agent`: session table + a capacity-1
turnToken process-wide mutex + a serial `sendMu`), `session.go` (events → `session/update`,
`resetTurn`), **`runner.go`** (the only seam to the execution body), `permission.go`, `plan.go`,
`thought_markdown.go`.

```go
type Runner interface {
    Run(ctx context.Context, s *Session, text string) (string, error)
}
```

`NewAppRunner(*app.Yagent)` is the only implementation; each `appRunner.Run` turn does
`NewDefaultMessageDispatcher` → `NewMessagePublisher` → register `s` (Session) and
`newPermissionConsumer` → `IntegrateMessaging` → `app.NewTaskRequest(...)` (`WithSessionID` /
`WithProjectDir` / `WithUserMessage` / `WithMemory`) → `ProcessConversation`; in `defer` it does
`Shutdown` / `WarnDropped` / `Drain(5s)`. **It does not register a TUIConsumer** (that would swallow
the JSON-RPC channel).

> The legacy web front-end and VS Code extension directories **have been deleted** and no longer
> exist in the repository; IDE integration uniformly goes through `yagent acp`
> (see `docs/zed-acp.md`).

---

## 16. Application Bootstrap

### 16.1 main and Assembly Sequence

`main()` (`main.go`): `util.RecoverPanic` → `models.LoadFile(~/.yagent/models.json)`, falling back to
the embedded `dist/data/models.json` (`models.Load(distDataFS)`) → `models.StartAutoUpdate(...)` →
`rootCmd.Execute()` (usage errors exit with 2, everything else with 1).

The three assembly functions share one shape (`runTUI` / `runHTTP` / `runPrompt`, plus `runACP` in
`cmd_acp.go`):

```
logging.Init → initApp() (workspace root = os.Getwd(), there is no --cwd)
  → loadConfigForStartup("<tui|http|prompt>") → llm.NewClient(cfg)
  → app.NewYagent(client) → yagent.SetEmbeddedBinaries(distBinFS)
  → set DisabledAgents / YoloMode / FullYoloMode / ForceQuit
  → yagent.Init(client.Engine, repoPath)   ← sync.Once one-shot assembly
```

`Init` assembles MCP, the tool engine and guards, the sub-agents and the Director. Per-mode additions:

| Mode | Additions |
|---|---|
| TUI | `agents.InitToolLogger()` → `http.NewTaskManager(nil, config.TaskTimeout)` → `datamanager.NewDataManager()` + `Start()` → `shutdown.Install(Config{OnHardExit: tools.KillLiveProcessGroups})` → `tui.StartTUI(...)` |
| HTTP | `logs/server.log` dual-write → `NewDefaultMessageDispatcher()` + `yagent.IntegrateMessaging()` → `http.NewServer(yagent).Run(port)` |
| ACP | no TUI / HTTP / DataManager; logging uses `logging.ModeTUI` into `~/.yagent/logs`, and stdout carries only JSON-RPC |
| setup | `yagent setup` deliberately **does not assemble** agents or MCP: when the config is too broken to load, the setup wizard takes priority |
| --prompt | `promptOnce` returns an exit code, guaranteeing that `logging.Close` / `yagent.Close` / `dispatcher.Shutdown` all run |

### 16.2 cobra Subcommands

| Command | Notes |
|---|---|
| root (no subcommand) | starts the TUI; with `-p/--prompt` it runs a single shot |
| `tui` | explicit TUI |
| `http` | HTTP + WS service (`--port`, 0 = probe starting at 9800) |
| `setup` | setup wizard (does not assemble agents) |
| `acp` | ACP adapter on stdio (`cmd_acp.go`) |
| `plasma` | `compile` / `test` / `sample` / `manifest` / `list` / `promote` / `propose` / `evolve` |
| `profile` | `list` / `create` / `delete` / `path` / `use` (each profile is a complete `config.toml`) |

Global persistent flags: `-f/--taskfile`, `-p/--prompt`, `-d/--disable-agents`, `-c/--config`,
`-P/--profile`, `-y/--yolo`, `-Y/--full-yolo`, `-Q/--force-quit`.

### 16.3 Embedded Assets

```go
//go:embed dist/bin/*            → distBinFS (embed.go)
//go:embed dist/data/models.json → distDataFS (embed.go)
```

| `dist/bin/` entry | Notes |
|---|---|
| `codeseek` | Rust code indexing engine (MCP server) |
| `browser-control` | real Chrome driver (CDP) |
| `fzf` | TUI fuzzy-find backend |
| `ptc_runner.py` | PTC subprocess entry point (run as `python3 -I -S -B`) |
| `plasma.pyz` | Python strategy layer zipapp |
| `1` | a 0-byte placeholder file deliberately placed by the build script so `dist/bin` is never empty |
| `yagent-profile` | a 135 MB profiling binary, **currently still embedded by the `dist/bin/*` glob** (the repository owner must decide whether to move it out) |

Extraction: `ExtractBinaries(binFS, "dist/bin")` in `internal/embedbin` → **`~/.yagent/bin/`**,
installed incrementally by md5 checksum; permissions: `plasma.pyz` / `.py` files 0700, everything else
0755.

### 16.4 Shutdown Sequence

TUI exit path: `stopSignals()` → `datamanager.FlushAll()` → `Stop()` (`main.go`). `internal/shutdown`
(2 entries, a leaf package allowed only stdlib + supervise) wires signals into task cancellation: the
first press cancels the current task, the second hard-exits (`OnHardExit:
tools.KillLiveProcessGroups` kills leftover process groups). `internal/supervise`'s `Drain(timeout)`
returns the list of goroutines that did not exit, for warnings. `-Q/--force-quit` exits immediately
without waiting for a graceful codeseek shutdown.

---

## 17. Configuration System

`internal/config` (50 entries). Resolution order: `--config/-c` → `--profile/-P` → default.

| Item | Fact |
|---|---|
| Config struct | `Config` (`config.go`) keeps the runtime fields `Global.LLM` / `Agents.LLM` / `Tools.LLM` / `Routing` / `Agent` / `LLM` / `CodeSeek` / `MCP` / `Browser` / `Blackboard` / `Artifact` / `Resume` / `Blueprint` / `Skills` / `Plasma` / `EnhancedCommander` / `GitCheckpoint` / `TUI` / `TaskTimeout`; the **TOML surface is redefined by `raw.go`** (`[llm]` / `[agent]` / `[tools]` / `[compression]` / `[browser]` / `[mcp]` / `[skills]` / `[blackboard]` / `[resume]` / `[blueprint]` / `[plasma]` / `[git_checkpoint]` / `[tui]`) and `normalizeConfig` maps it one-to-one, filling in defaults |
| Profiles | `profile.go`, `profile_create.go`, `active_profile.go`: **each profile is a complete `config.toml` and profiles do not inherit from each other**; the active profile is recorded in `~/.yagent/active_profile` |
| Write-back kernel | `SetKeyInSection(path, section, key, renderedValue)` in `persist.go` — **the only runtime write-back kernel in the whole repo**: text-level replacement that preserves comments and ordering byte for byte (re-encoding the whole TOML file is forbidden); `PersistUseProvider` sits on top of it |
| First-run setup | `setup.go`: `ProviderDraft`, `WriteProvider`, `DeleteProvider`, `providerNameRe ^[A-Za-z0-9_-]{1,64}$`, `SetupReason` (including `SetupNotNeeded`), `NeedsSetup(cfg, path, fileCreated, loadErr)` |
| Embedded defaults | `//go:embed default_config.toml` in `default_config.go` |
| Template | the repo-root `config/config.toml` is a fully commented key catalog with the **same key set** as the embedded defaults (changing one means changing the other) |
| Provider levels | `ResolveProvider(agentName, toolName)`: tool → Agent → global (see §5.6) |
| Removed keys | keys that were parsed but had no consumer were deleted; leftovers in old configs are named at startup along with the replacement spelling |
| File split | `deferred_tools.go`, `concurrency.go`, `resume.go`, `mcp.go`, `skills.go`, `ptc.go`, `plasma.go`, `artifact.go`, `blackboard.go`, `blueprint.go`, `llm_timeout.go`, `tool_timeout.go`, `stream_timeout.go`, `defaults.go` |

---

## 18. Key Design Patterns and Layered Guards

### 18.1 Hard Constraints

| Constraint | Content |
|---|---|
| Single interaction point | only the Director faces the user; sub-agents are reachable only through delegation |
| Derivation first | concurrency / authorization / tiering / truncation / display are all derived from `Spec`; **hand-written switches or whitelists keyed by tool name are forbidden** |
| Declaration ordering | `ToToolDef()` must be sorted by name, otherwise the provider prefix cache is invalidated entry by entry |
| Tool-result pairing | every `tool_call` has one and only one tool result (one missing means a provider 400) |
| Goroutines | always `supervise.From(ctx).Go(name, fn)`; a **bare `go func()` is forbidden** |
| Atomic writes | the only implementation is `internal/util/atomic.go`; no other package may inline one |
| Leaf packages | `toolspec` / `blueprint` / `plasma` / `supervise` / `shutdown` must not depend back on business packages |
| Dependency direction | `internal/agents/director` must not import `internal/agents` |
| Director file size | non-test `.go` files in `internal/agents/director` are **≤300 lines** (`MAX_LINES=300`, the `PENDING` list is empty) |
| Lock discipline | locks never span I/O; assemble inside the lock, deliver outside it; check nil on the concrete type before putting a pointer into an interface |

### 18.2 The Fourteen Guards

The `scripts/check_all.sh` flow: `go build ./...` → `go vet ./...` → **14 guards** →
`go test ./...` (`--fast` runs only `./internal/...`) → optionally `RACE=true` for 12 concurrent
packages.

| # | Script | What it checks |
|---|---|---|
| 1 | `check_no_manual_lookup.sh` | regressions of manual lookup tables (no hand-written switch/whitelist keyed by tool name) |
| 2 | `check_toolspec_leaf.sh` | registry leaf-ness: `toolspec` must not import any internal yagent package |
| 3 | `check_no_agents_import.sh` | `internal/agents/director/` must not import `internal/agents` |
| 4 | `check_blueprint_leaf.sh` | blueprint package leaf-ness |
| 5 | `check_plasma_leaf.sh` | plasma leaf-ness (only stdlib + toolspec/util/projectid/tokenutil) |
| 6 | `check_llm_scripted.sh` | import constraints for the `llm/scripted` engine |
| 7 | `check_plasma_pyz_sync.sh` | the `plasma.pyz` artifact is in sync with its source |
| 8 | `check_supervise_leaf.sh` | concurrency domain leaf-ness |
| 9 | `check_shutdown_leaf.sh` | stop-chain leaf-ness (only stdlib + supervise) |
| 10 | `check_no_bare_go.sh` | no bare `go func()` |
| 11 | `check_file_sizes.sh` | non-test `.go` files in `internal/agents/director/` ≤300 lines |
| 12 | `check_test_hygiene.sh` | unit-test hygiene |
| 13 | `check_no_inline_atomic_write.sh` | single atomic-write implementation (only `internal/util/atomic.go`) |
| 14 | `check_agents_md_size.sh` | size ratchet for the root `AGENTS.md` |

Concurrent package list (`RACE_PKGS`): `supervise`, `shutdown`, `memory`, `messaging/...`, `mcp`,
`datamanager`, `http`, `llm`, `toolspec`, `recovery`, `agents/toolbatch`, `tools`.

### 18.3 Other Cross-Cutting Patterns

- **Adapter pattern**: a tool is a `toolspec.Spec` + `Adapter`; the execution loop only sees
  `Surface.Lookup` / `Call`.
- **Ports and adapters**: `internal/agents/ports.go` decouples agents from the global context with
  narrow interfaces.
- **Decorators**: the LLM engine's Logging / Routing / Fallback share one signature and stack.
- **Gate pattern**: `workspace_guard` (boundaries and authorization), `user_confirm` (human
  confirmation) and `toolresult.Gate` (result budget) are three gates chained onto `Adapter.Call`.
- **Evidence tiering**: notes (transient index) + artifacts (over-budget full text) + blueprint
  (persistent knowledge).

---

## 19. Data Flow Diagrams

### 19.1 Complete Task Processing Data Flow

```mermaid
flowchart TB
    U["User input"] --> IN["TUI submit / HTTP start_task / ACP session prompt / --prompt"]
    IN --> REQ["app.NewTaskRequest → ProcessConversation"]
    REQ --> DIR["Director.Run → Planner.Run main loop"]
    DIR --> LLM1["llm.Engine decorator chain Logging → Routing → Fallback"]
    LLM1 --> OUT["text or tool_calls"]
    OUT --> TB["toolbatch read-only concurrency or serial gate"]
    TB --> AD["tools.Adapter.Call"]
    AD --> G1["workspace_guard → user_confirm"]
    G1 --> FN["tool implementation"]
    FN --> G2["toolresult.Gate result budget"]
    G2 --> MEM["ConversationMemory and rollout JSONL"]
    DIR --> CMP["compression: OverThreshold"]
    CMP --> T1["tier 1 rule truncation"]
    CMP --> T2["tier 2 emergency compression"]
    CMP --> T3["tier 3 ultimate compression, thinklink rebuild"]
    FN --> EV["artifact unload / blackboard note / blueprint commit"]
    DIR --> PB["messaging.Publisher → Dispatcher → TUI and WebSocket"]
    DIR --> RES["final reply agent_exit"]
```

### 19.2 Sub-Agent Result Tiering Data Flow

```mermaid
flowchart LR
    D["Director"] --> DT["delegate_* call"]
    DT --> PK["packDelegateTask: blueprint prose + note index + context_refs"]
    PK --> SUB["sub-agent RunAgentLoop"]
    SUB --> EX["agent_exit exitpolicy.Terminate"]
    EX --> SUM["summary artifact.Reduce 500-token budget"]
    EX --> NOTE["blackboard note, body is the deliverable"]
    EX --> BP["blueprint commit, Repo/Coding seam only"]
    SUM --> INJ["FormatForDirector → injectSubAgentMemory"]
    SUM -->|over budget| ART["artifact.Store → Ref ID"]
    ART --> INJ
    NOTE --> IDX["index: derived, transient, only in this turn's messages"]
    IDX --> INJ
    BP --> BPF["~/.yagent/data/blueprint/projectID/blueprint.md"]
```

---

## 20. Glossary

| Term | Description |
|---|---|
| Profile | the capability and tool-surface combination defined by `toolspec.BuiltinProfiles()`; 6 built in |
| Director | the only user interaction point; owns analysis, planning, delegation and review |
| Planner | the Director's main-loop state machine (`internal/agents/director`) |
| Sub-Agent | a specialized agent delegated a task (repo / coding / chat / devops / browser + custom) |
| `delegate_*` | the synchronous gate tool that triggers a sub-agent; one tool per target agent |
| Surface | the `Adapter` set an agent can see in a turn; the single source is `tools.Surface` |
| Effect | the `toolspec` bitmask that derives concurrency, authorization, truncation and tiering |
| Run Group | the concurrent execution unit of consecutive read-only tool calls within one step (`toolbatch`) |
| Cognitive tools | the four self-invocation tools `thinking`, `micro_agent`, `deepthinking`, `design` |
| Tiered compression | rule truncation → emergency compression → ultimate compression |
| Thinklink | a rolling record of user inputs and Thought & Plan blocks; the rebuild material for ultimate compression |
| Note / Board | a blackboard delegation deliverable; the index is derived from disk and is transient, never stored in memory |
| Artifact | the on-disk store for over-budget full text, paged back via `read_artifact` |
| Blueprint | the only repository-level persistent knowledge (derived skeleton + prose); the only write channel is `agent_exit.blueprint[]` |
| Degraded handoff | when replay is infeasible the program generates a handoff report with `status=degraded`; **not an error** |
| Checkpoint replay | a second tool output with the same `call_id` is delivered last-wins, at zero token cost |
| Steering | the mailbox that delivers new instructions to Director / sub-agents while they run |
| PTC | Programmatic Tool Calling: the model writes a Python script that calls tools back, with L0–L5 static diagnostics |
| Plasma | the generative-agent pipeline: Go mechanism layer + Python strategy layer |
| Trampoline | the Go↔Python mechanism using work-directory JSON + exit code 4 to borrow Go for LLM calls |
| Rollout | Codex-compatible JSONL session recording and replay |
| Circuit Breaker | pause after consecutive failures and recover half-open (`internal/recovery`, off by default) |
| MCP | Model Context Protocol, the stdio JSON-RPC protocol used to integrate external services |
| Frequency | `Hot` / `Warm` / `Cold` plus the per-step declaration budget, which together decide deferred tiering |

---

## Appendix A. Key File Index

| Package | Key files |
|---|---|
| `internal/agents` | `types.go`, `executor.go`, `director.go`, `director_surface.go`, `director_adapter.go`, `executor_steer.go`, `specs.go`, `prompt_export.go`, `spawn.go`, `spawner.go`, `trampoline.go`, `resume.go`, `result.go`, `ports.go`, `module_docs.go`, `exit_payload.go`, `blueprint_commit.go`, `blueprint_tool.go`, `read_note_tool.go`, `list_notes_tool.go`, `read_artifact_tool.go`, `search_artifact_tool.go`, `*.prompt.md` |
| `internal/agents/director` | `planner.go`, `planner_run.go`, `planner_llm.go`, `planner_compress.go`, `planner_delegate.go`, `planner_delegation_budget.go`, `planner_steer.go`, `planner_steer_interrupt.go`, `planner_memory.go`, `planner_rollout.go`, `planner_provider_error.go`, `planner_diag.go`, `recovery.go`, `stop_kind.go`, `board_index.go`, `meta_handler.go`, `metrics.go`, `project_context.go` |
| `internal/agents/{activity,exitpolicy,toolresult,toolbatch}` | `activity/activity.go`, `exitpolicy/exitpolicy.go`, `toolresult/budget.go`, `toolbatch/plan.go`, `toolbatch/run.go` |
| `internal/tools` | `adapter.go`, `surface.go`, `workspace_guard.go`, `user_confirm.go`, `mcp_specs.go`, `specs_*.go` (file, code, cog, flow, browser, ptc, skill), `*_operations.go` |
| `internal/toolspec` | `spec.go`, `effect.go`, `profiles.go`, `profile.go`, `schemas.go`, `schemas.json`, `queries.go`, `probe.go`, `text.go`, `deps.go` |
| `internal/llm` | `engine.go`, `engine_openai.go`, `engine_anthropic.go`, `router.go`, `fallback.go`, `netretry.go`, `call_timeout.go`, `stream_watchdog.go`, `provider_error.go`, `inflight.go`, `tracing.go`, `messages.go`, `llm.go`, `scripted/scripted.go` |
| `internal/memory` | `memory.go`, `context.go`, `rollout_writer.go`, `rollout_types.go`, `rollout_reader.go`, `rollout_replay.go`, `rollout_checkpoint.go`, `rollout_sessions.go`, `rollout_ctx.go` |
| `internal/compression` | `threshold.go`, `truncate.go`, `truncate_results.go`, `compressor.go`, `emergency.go`, `options.go` |
| `internal/thinklink` | `thinklink.go`, `thoughtplan.go` |
| `internal/artifact` | `store.go`, `format.go`, `summary.go`, `gc.go` |
| `internal/blackboard` | `board.go`, `note.go`, `handoff.go`, `index.go`, `context.go`, `resolve.go`, `gc.go` |
| `internal/blueprint` | `scan.go`, `derive.go`, `fold.go`, `merge.go`, `index.go`, `prose.go`, `section.go`, `doc.go`, `store.go`, `revisions.go`, `commit.go`, `guard.go`, `gc.go`, `freshness.go`, `atom.go` |
| `internal/plasma` | `compile.go`, `elaborate.go`, `ir.go`, `diag.go`, `consistency.go`, `palette.go`, `fixture.go`, `link.go`, `store.go`, `manifest.go`, `grade.go`, `proposal.go`, `workdir.go` |
| `internal/ptc` | `paths.go`, `stub.go`, `check.go`, `run.go`, `proc.go`, `edit.go`, `cache.go`, `manifest.go`, `diag.go` |
| `internal/messaging` | `message_publisher.go`, `message_dispatcher.go`, `message_consumer.go`, `message_event.go`, `consumers/tui.go`, `consumers/websock.go` |
| `internal/protocol` | `agent_events.go` |
| `internal/http` | `server.go`, `task_manager.go`, `task_executor.go`, `task_gate.go`, `websocket.go`, `types.go` |
| `internal/acp` | `agent.go`, `session.go`, `runner.go`, `permission.go`, `plan.go`, `thought_markdown.go` |
| `internal/tui` | `tui_helpers.go`, `tui_model.go`, `tui_update*.go`, `tui_view.go`, `setup.go`, `tui_plasma.go`, `tui_steer.go`, `tui_resume.go`, `ask_*.go` |
| `internal/config` | `config.go`, `persist.go`, `setup.go`, `default_config.go`, `default_config.toml`, `profile.go`, `active_profile.go`, `ptc.go`, `deferred_tools.go` |
| `internal/app` | `app.go`, `blueprint_runtime.go`, `plasma.go`, `skills.go`, `mcp.go` |
| `internal/mcp` | `client.go`, `manager.go`, `protocol.go` |
| `internal/browserctl` | `manager.go`, `session.go`, `spawn.go`, `binary.go`, `policy.go`, `render.go` |
| Infrastructure | `supervise/supervise.go`, `shutdown/shutdown.go`, `pause/gate.go`, `steering/steering.go`, `recovery/circuit_breaker.go`, `logging/logger.go`, `tokenutil/tokenutil.go`, `diff/diff.go`, `embedbin/embedbin.go`, `gitinfo/gitinfo.go`, `projectid/projectid.go`, `globalctx/`, `models/{catalog,autoupdate,score}.go`, `datamanager/{data_manager,index}.go`, `skills/`, `telemetry/`, `util/atomic.go` |
| Top level | `main.go`, `cmd_acp.go`, `cmd_profile.go`, `cmd_plasma*.go`, `embed.go`, `plasma/cli.py`, `protocol/agent-events.yaml`, `scripts/check_all.sh`, `config/config.toml` |

## Appendix B. Configuration Example

> The complete, fully commented key catalog is `config/config.toml`; below we list only the common
> keys. **Key names and defaults come from `internal/config/raw.go` + `config/config.toml`
> (schema v2).**

```toml
[llm]
use_provider = "aliyun"
timeout = "10m"                           # per-call LLM budget
max_retries = 5
max_in_flight_requests = 8                # 0 = unlimited
stream_idle_timeout = "90s"
task_timeout = "30m"                      # per-task budget (was the root-level task_timeout)
[llm.providers.aliyun]
model = "qwen3-coder-plus"
api_base_url = "https://dashscope.aliyuncs.com/compatible-mode/v1"
api_key_env = "DASHSCOPE_API_KEY"
max_tokens = 28000
[llm.providers.claude]
model = "claude-sonnet-4-5"
api_format = "anthropic"
api_base_url = "https://api.anthropic.com"
api_key_env = "ANTHROPIC_API_KEY"
reasoning_effort = "high"                 # → thinking.budget_tokens = 24576
[llm.agents]                              # agent → provider (was [agents.llm.<agent>])
director = "claude"
[llm.tools]                               # tool → provider (was [tools.llm.<tool>])
deepthinking = "claude"                   # tool-level override outranks every agent-level setting
[llm.routing]
mode = "auto"                             # auto | fixed
baselines = { director = "high" }
[llm.codeseek]
binary_path = ""                          # empty = use the extracted embedded binary
[agent]
yolo_mode = "off"                         # off | workspace | full (replaces the two YOLO booleans)
lang = ""
tool_result_max_tokens = 4000             # 0 = no write-side budget
max_parallel_readonly_tools = 4
max_parallel_delegations = 2
delegate_total_timeout = "20m"
meta_retry_count = 5
[agent.max_steps]                         # replaces the six *_max_steps keys
director = 100
coding = 150
repo = 50
chat = 50
devops = 50
browser = 200
[tools.deferred]
enable = true                             # the old key was the inverted disable
budget_tokens = 2500
[tools.ptc]
enable = false                            # off → no tool surface contains ptc_*
python = "python3"
[compression]
level = "full"                            # off | soft | full (replaces the whole [enhanced_commander])
# context_compression_threshold / tool_result_keep_tokens: 0 or omitted = code default (256000 / 200)
[browser]
enable = true
mode = "headless"                         # headless | headed
denied_domains = ["localhost", "127.0.0.1", "169.254.169.254"]
[mcp]
enable = true
status_line = true
max_tools_per_server = 40
[skills]
enable = true
dirs = []
[blackboard]
index_max_notes = 12                      # 0 = do not inject an index
[resume]
enable = true
[blueprint]
enable = true
inject_into = ["director", "repo", "coding"]   # [] = inject nowhere
[plasma]
enable = true
python = ""                               # empty = the python3 on PATH
store = ""                                # empty = ~/.yagent/agents
evolve_enable = false
[git_checkpoint]
enable = true
agent_branch_prefix = "agent"
auto_merge_on_exit = false
```

## Appendix C. Differences from the Previous Version

### C.1 Removed Modules and Files

| Item mentioned in the old document | Status | Replacement |
|---|---|---|
| `internal/knowledge/` (`KnowledgeInjector`) | **removed** (knowledge injection deleted entirely on 2026-10-22) | repository-level knowledge is only `internal/blueprint`; pre-conversation injection no longer exists |
| `internal/browser/` (go-rod `BrowserManager`) | **removed** | `internal/browserctl` + the external `browser-control` subprocess driving a real Chrome |
| `internal/tools/browser/` (10-tool directory) | **removed** | `internal/tools/specs_browser.go` + `browser_operations.go` (14 tools) |
| `consolidation_worker.go`, `repo_memory.go`, `knowledge_hook.go` | **removed** | none (asynchronous memory consolidation and the repository memory cache were removed entirely) |
| `SharedMemory` / `LocalMemory` | **removed** | only `ConversationMemory` + rollout remain; cross-agent evidence goes through blackboard / artifact |
| `internal/agents/tools.json` (26 tools) | **removed** | `internal/toolspec/schemas.json` (57 entries) + the `Spec` registry |
| `vscode/`, `webui/` | **removed** | IDE integration goes through `yagent acp`; HTTP + WS only serves external integration |
| multiple messaging consumers | **reduced to 2** | `consumers/tui.go`, `consumers/websock.go`; ACP builds its own consumer |
| `protocol/schema/` directory | **does not exist** | `protocol/agent-events.schema.json` + `go/` + `ts/` |
| the built-in Meta-Agent role (the `MetaAgent` facade and the old `delegate_meta` implementation) | **removed** | `delegate_meta` is now the plasma trampoline driver; generation lives in Python |
| Config surface: `[global.llm]` / `[agents.llm.*]` / `[tools.llm.*]` / `[routing]` / `[codeseek]` | **removed** (merged by schema v2) | one `[llm]` tree: `[llm.providers.*]`, `[llm.agents]`, `[llm.tools]`, `[llm.routing]`, `[llm.codeseek]` |
| Config surface: the whole `[enhanced_commander]` section (including the `enable` double switch) | **removed** | `[compression]`: `level = "off" \| "soft" \| "full"` plus the two numeric keys `context_compression_threshold` / `tool_result_keep_tokens` (0 or empty = code default) |
| Config surface: the whole `[artifact]` section, the six `[agent] *_max_steps` keys, `[agent] full_yolo_mode` | **removed** | budgets take code defaults; steps move to `[agent.max_steps]`; YOLO folds into the `[agent] yolo_mode` enum |
| per-tool hot/cold configuration lists | **removed** | re-tiering only happens in `profiles.go`'s `Promote`/`Demote` |
| nested `internal/**/AGENTS.md` | **removed** (2026-12-27) | conventions and the pitfalls index are unified in the root `AGENTS.md` |

### C.2 Major New Subsystems

`internal/plasma` (generative-agent mechanism layer), `internal/ptc` (the PTC host kernel and the 6
`ptc_*` tools), `internal/acp` (ACP adapter layer), `internal/steering` (mid-run steering),
`internal/pause` (pause gate), `internal/blueprint` (the only repository-level persistent knowledge),
`internal/blackboard` (cross-agent notes), `internal/browserctl`, `internal/skills`,
`internal/supervise` / `internal/shutdown` (structured concurrency and the stop chain),
`internal/telemetry` (OTLP export), `internal/globalctx`,
`internal/agents/testdata/tool_surfaces.golden` (the tool surface baseline snapshot), and the 14 guard
scripts.

### C.3 Number Corrections

| Item | Old document | Now |
|---|---|---|
| Tools | 26 (the manifest removed in C.1) | **57** (51 static + 6 `ptc_*`) |
| Event types | 19 | **22** |
| Browser tools | 10 (the directory removed in C.1) | **14** `browser_*` |
| Built-in agents | 6 sub-agents + 1 orchestrator + Meta-Agent | **6 built-in profiles** (Meta is no longer a built-in agent) + plasma-generated Custom Agents |
| Top-level `internal/` packages | — | **38** |
