# CHANGELOGS

本文件记录 yagent 的重要功能变更与简约实现原理。最新条目在最前。

## 2027-01-01 · PTC 采纳率：把「何时用」送到模型的决策点上

> 设计文档：`docs/ptc-design.md`
> 提交：`26e73ec` 漏斗埋点 → `177e936` 条件指导段 + 并行冲突修复 → `a351e5b` 描述价值优先 + `ptc_help` 引导 → `db1547a` 痛点处教学（check hint / 截断 steering）→ `4692d45` blueprint golden
> 包内约束：`internal/ptc/AGENTS.md`

### 背景：能力面完整，但从未被教给模型

六个 `ptc_*` 工具（`ptc_help` / `ptc_write` / `ptc_edit` / `ptc_read` / `ptc_check` / `ptc_run`）在**全部 6 个画像**里都是 `Hot`（每次请求全 schema 常驻，估算约 1.3k token），静态检查、真 CPython 子进程、Seatbelt 沙箱、端到端测试也全部齐备——但：

- 6 份 `.prompt.md` 对 `ptc` / `PTC` / `programmatic` **零提及**（全仓 grep 的命中都落在测试文件里）；
- 工具描述通篇是机制与失败模式（"Refused when…"、"rejected and nothing is written"、"refused as stale"），唯一的价值句被埋在第 3 句；
- 唯一产生产出的 `ptc_run` 是六个工具里唯一 `NeedsAuth=true`、默认每次交互授权；
- **没有任何 `ptc_*` 埋点**，所以「采纳率低」到底是因为功能没开还是模型不会用，完全无法归因；
- 既有 prompt 里唯一的工具经济学指令是**硬性并行批处理 MUST**（`repo.prompt.md:36-44`、`coding.prompt.md:16-18`），与 PTC 的「写 → 查 → 跑」多轮流程**正面冲突**。

于是模型面对的是「多 6 个常驻 Hot 工具、要打断用户、不知道何时该用、还与既有规则相冲」的能力——忽略它是理性的选择。本轮**不改能力，只做四件事**：给尺子、给触发条件、给价值、在痛点处教。

### 新增功能

- **PTC 漏斗埋点（`26e73ec`）**：新增 `internal/telemetry/ptc_metrics.go` —— 6 个指标、5 个白名单标签、7 个 `Record*` 函数。

| 指标 | 类型 | 说明 |
|---|---|---|
| `yagent.ptc.surface_total` | counter | 装配漏斗三态：`disabled` / `unavailable` / `exposed`，带 `ptc_profile` |
| `yagent.ptc.tool_calls_total` | counter | 六个 ptc 工具每次调用，`ptc_tool` + `ptc_outcome`（ok / error） |
| `yagent.ptc.check_failures_total` | counter | `ptc_check`/`write`/`edit` 静态检查不通过，`ptc_diag_kind`（白名单归一，未知值 → `other`） |
| `yagent.ptc.auth_total` | counter | `checkPtc` 的授权判定结果（`ptc_outcome`） |
| `yagent.ptc.run_tool_calls` | histogram | 一次 `ptc_run` 内部的回调次数（`Stats.ToolCalls`） |
| `yagent.ptc.run_emit_bytes` | histogram | 一次 `ptc_run` 的 emit 载荷字节数 |

  标签**禁止**放脚本名、脚本内容、路径、参数（基数与敏感信息两条红线）。

- **条件 PTC 指导段（`177e936`）**：新增 `internal/agents/ptc_guidance.md`（28 行 / 1803 字节 ≈ 380 token）与 `ptc_prompt.go` 的 `ptcGuidanceSection(agentName, surface)`；`executor.go:356` 把它作为 system prompt 的**最后一节**追加。内容 = 一句价值 + 三条可判定的「何时用」+ 两条「何时不要用」+ 循环与授权预期。
- **并行冲突修复（`177e936`）**：`repo.prompt.md:37-38`、`coding.prompt.md:17` 在 Parallel Execution (CRITICAL) 之后加入 **EXCEPTION — Programmatic Tool Calling**，保留原 MUST 的力度，只把 PTC 写成它的显式例外。
- **六个工具描述价值优先（`a351e5b`）**：`schemas.json` 的 6 段 `description` 重写为「价值 → 触发条件 → 关键参数 → 失败模式压末句」；**总长 2413 → 2162 字符（−10.4%）**，只改 `description` 一个字段，`toolspec.Validate()` 零问题、`tool_surfaces.golden` 未动。
- **`ptc_help` 新增 `guide` 字段（`a351e5b`）**：8 行 836 字符的决策信息（何时用/不用 + 去哪查什么），**独立字段**，`ptc.pyi` 存根保持干净可复制（模型要照抄它）。
- **`UnknownResultField` 诊断变可行动（`db1547a`）**：`ptc_check` 的 hint 从「可用字段: a, b」升级为**带类型**的字段清单，并在末尾指路 `ptc_help(topic="<tool>")`；新增 `_result_field_type` / `_result_field_hint`（`dist/bin/ptc_runner.py:216,240`，调用点 `:1111`）。`ValidatorVersion` 由 `"1"` 升到 `"2"`。
- **截断处的一行 `ptc_run` 提示（`db1547a`）**：`internal/agents/toolresult/budget.go` 的 `Gate` 新增 `PtcHint`（**默认 false**）与 `PtcHintLine`（`:186`），追加发生在 keep 预算计算之前；默认零值行为逐字节不变。

### 简约实现原理

```
模型的一步
   │  system prompt = BASE(.prompt.md) + RepoContext + Surface.Catalog() + SkillCatalog
   │                                              └─+ ptc_guidance.md   ← 仅当 agent∈{coding,repo}
   │                                                                         ∧ Surface.Names() 含 ptc_run
   │
   ├─ 直接调 read_file ×30  → 30 次 round-trip，每条超 4000 token 还要被截断
   └─ ptc_run 一次          → 脚本内的 30 次回调不进上下文，只有 emit(value) 回来
        │
        └─ 结果仍撞 4000 token → TruncationNote + PtcHintLine
             （仅当 工具∈5 个只读证据工具 ∧ 画像∈{coding,repo} ∧ surface 暴露 ptc_run）
```

1. **先埋点，后教学**。漏斗三态（`disabled` / `unavailable` / `exposed`）能把「功能没开」和「模型不会用」彻底分开；没有它，任何 prompt 改动都无法归因、也无法验证。只有走到 `exposed` 之后仍然失败，才属于本轮要解决的问题。
2. **门控看工具面，不看配置开关**。`ptcAvailable`（`specs_ptc.go`）在 python3 缺失或脚本根不可用时会把六个 `ptc_*` 一起放进 `Skipped()`，此时 `[tools.ptc].enabled` 仍是 `true`。所以判据只有一条——`Surface.Names()` 里真的含有 `ptc_run`。指导段、截断提示、埋点三处共用这一判据（`ptcGuidanceApplies`）。
3. **零足迹**。PTC 不可用时，拼出来的 system prompt 与改动前**逐字节相同**（`TestPtcGuidanceZeroFootprintWhenUnavailable` 有断言），对绝大多数没开 PTC 的用户零影响。
4. **三处教学，同一套阈值**。决策在 system prompt 指导段（何时用/不用）、第一眼在工具描述与 `ptc_help.guide`（schema 常驻处）、疼点在截断处（`PtcHintLine`）。三处共享「≥3 次同种只读调用」「4000 token 截断」两个阈值和同一份「脚本调不到」清单，避免在同一次请求里自相矛盾。
5. **先修冲突，再教新规则**。既有「独立只读调用 MUST 并行」若不改成带 PTC 例外，模型执行新指导段时会在两条 MUST 之间被撕裂；所以两处 `.prompt.md` 与指导段**同一个 commit** 落地。
6. **描述不能改长**。这 6 段是 Hot 常驻、每次请求都要付费。砍掉的是参数里已经说过一遍的机制重复（`entry`/`args` 语义、缓存原理、返回结构复述），失败模式一条不丢、全部压成末句短语。
7. **诊断缓存跟着文案走**。`ptc_check` 的结果按 `(脚本内容, manifest hash, validator version)` 缓存**逐字**诊断，hint 一改就必须把 `ValidatorVersion` 从 `"1"` 提到 `"2"`，否则老脚本永远看到旧 hint。
8. **提示必须"提示了就能做到"**。截断提示只加在脚本真能回调的 5 个工具上；给 `run_bash` / `delegate_*` 加提示只会制造「照着做却做不到」的新困惑。
9. **事实校准写进文案**。脚本可回调的工具**只有 5 个**：`read_file`、`list_dir`、`print_dir_tree`、`search_by_regex`、`semantic_search`（`Callers: toolspec.CallerAll`，`specs_file.go:43/62/82/176`、`specs_code.go:22`）；调用图/骨架类工具默认 `CallerDirect`，脚本调不到。指导段与 `ptc_help.guide` 都按 5 个写，并留一句「其余以 `ptc_help` 列出为准」，防止再次漂移。

### 新增 / 变更文件

- 新增 `internal/telemetry/ptc_metrics.go`（+ 测试）
- 变更 `internal/tools/surface.go`（`ptcStage` 漏斗）、`internal/tools/ptc_operations.go`（`traced` 包裹六个工具 + `ptcHelpGuide`）、`internal/tools/specs_ptc.go`（挂 traced）、`internal/tools/workspace_guard.go`（`checkPtc` 计数）
- 新增 `internal/agents/ptc_guidance.md`、`internal/agents/ptc_prompt.go`、`internal/agents/ptc_prompt_test.go`
- 变更 `internal/agents/executor.go`（指导段追加）、`internal/agents/tool_budget.go`（`newToolResultGate` 置 `PtcHint`）、`internal/agents/toolresult/budget.go`（`PtcHint` + `PtcHintLine`）
- 变更 `internal/agents/repo.prompt.md`、`internal/agents/coding.prompt.md`（并行 MUST 的 PTC 例外）
- 变更 `internal/toolspec/schemas.json`（6 段 description）、新增 `internal/tools/ptc_help_guide_test.go`
- 变更 `dist/bin/ptc_runner.py`（`_result_field_type` / `_result_field_hint`）、`internal/ptc/manifest.go`（`ValidatorVersion` → `"2"`）、`docs/ptc-design.md`
- 变更 `internal/blueprint/scan_golden_test.go`（module 图 golden：新增 `internal/tools` → `internal/telemetry` 一条边，204 → 205）

### 验证

- `go build ./...`、`go vet ./...` 通过；`go test ./... -count=1` **全仓零 FAIL**
- PTC 端到端：`go test ./internal/agents/ -run Ptc -count=1 -v` → 6 个用例全 PASS（真实工具面 + 真实子进程 + 真实 `read_file`）
- 新增断言：指导段门控（coding/repo 的多种写法进，director/devops/browser/chat/custom/空全不进）、注入位置（必须是 system prompt 最后一节，既有小节顺序不变）、零足迹、`ptc_help.guide` 排在 `stub` 之前且不进入存根、截断提示三重门控正反各一例
- `gofmt -l ./internal ./dist` 仅剩 7 个**历史遗留**未格式化文件（非本批，未触碰）

### 已知边界

- **授权摩擦未消除**：`[tools.ptc].require_auth` 仍默认 `true`，`ptc_run` 仍要用户确认。原方案的「L5 静态检测写模式 → 允许免授权」被否决（`__import__` / `pathlib` / `subprocess` 可绕过，不能作为授权依据）；「收紧沙箱 `FSWrite` 到脚本根 + 按 project 首次确认」需先确认是否存在依赖脚本写文件的合法用例，留待下一批。
- **未做的三项结构优化**：画像降级（`ptc_*` 在 devops/browser/chat 降 Cold，需 profile 级 `Frequency` 覆盖）、六工具合并为 `ptc(action=…)`（会破 golden 与 e2e）、把 `CallerProgrammatic` 扩到 `run_bash` / 写工具（改授权边界）。全部等 1–2 周埋点数据支持后再决策。
- **director 侧的截断提示未接入**（`director.ToolRunner` 目前只暴露 `Specs` / `Call`，未暴露 `Surface`）。
- 采纳率效果需**真实模型 A/B** 才能定论：比对 `yagent.ptc.surface_total{ptc_stage=exposed}` 与 `yagent.ptc.tool_calls_total` 的比值，同时盯 `check_failures_total`（首检失败率过高说明还要继续修教学，而不是继续推销）。

## 2026-12-31 · macOS OS 级沙箱（Seatbelt）：run_bash 与 PTC 隔离

> 设计文档：`docs/sandbox-implementation-design.md`（概念稿 `docs/sandbox-design.md`）
> 提交：`5ebb30f` 配置层 → `70b69bf` Seatbelt 包 → `5cd1190` macOS 26.4.1 适配 → `66571d0` 接入 run_bash / PTC
> 包内约束：`internal/sandbox/AGENTS.md`

### 新增功能

- **OS 级沙箱执行**：`run_bash`（前台 / 后台）与 PTC（`ptc_run` / `ptc_check`）的 python 子进程默认在 macOS Seatbelt 沙箱内运行——不再只靠应用层的 `WorkspaceGuard` 意图审查（YOLO 可绕过），而是内核级的能力上界。
- **一份权限意图（Policy）**：`profile`（`workspace-write` 缺省 / `read-only`）、只读白名单 `FSRead`、可写白名单 `FSWrite`、敏感拒绝集 `Deny`、`Network` 开关。
- **新配置段 `[tools.sandbox]`**（8 个键）：

```toml
[tools.sandbox]
enabled = true                # 缺省 true；显式写 false 才关闭（presence 语义）
profile = "workspace-write"   # "workspace-write"（缺省）| "read-only"
network = false               # 缺省 false：不授予网络
min_tier = "os"               # "os"（缺省，fail-closed）| "none"（允许无沙箱运行）
extra_read_paths = []         # 追加只读
extra_write_paths = []        # 追加可写
deny_paths = []               # 追加敏感路径
env_passthrough = []          # 追加透传的环境变量名
```

- **环境变量清洗**：run_bash 的子进程不再继承 yagent 全环境——默认只保留 `PATH` `HOME` `LANG` `LC_*` `TERM` `TMPDIR`，`OPENAI_API_KEY` 等 API key 全部剔除；`env_passthrough` 可显式列回。**清洗独立于 `enabled`**：关闭沙箱不等于把 API key 递给 `bash -c`。
- **能力探针 → fail-closed**：用**真实生成的 profile** 跑 `/usr/bin/sandbox-exec -p <SBPL> /usr/bin/true`；exit 0 → `TierOS` 可用；exit 71（嵌套 / exec 被拒）/ exit 134（窄 profile 回归 SIGABRT）等 → 拒绝执行，错误文案指向 `[tools.sandbox] min_tier = "none"`。
- **逃生门（留痕）**：`enabled = false` 或 `min_tier = "none"` 是唯一解除沙箱的方式，均在 `SetGlobalSandbox` 打 `slog.Warn`。**YOLO 只免弹窗、不解沙箱**。
- **Linux 为 mock**：`main.go` 已留 `__sandbox_exec` helper 接缝（`sandbox.HelperArg`）；`internal/sandbox/linux_mock.go` 探针恒 `TierNone`（fail-closed），Landlock 实现留待 Phase 2。

### 简约实现原理

```
LLM tool call (run_bash / ptc_run)
   │  Adapter.Call: guard.Check / RequestAuth   ← 应用层意图审查（YOLO 可绕）
   │  ToolFunc: ExecuteRunBash / ptc.RunScript
   │
   ├─ sandbox.PolicyForWorkspace / PolicyForPTC   ← 权限意图
   └─ sandbox.Wrap(cmd, pol)                     ← 唯一新增的 OS 能力上界
        ├─ darwin: cmd.Path/Args = /usr/bin/sandbox-exec -p <SBPL> -- <原绝对路径 argv…>
        │          + env 清洗
        └─ linux : <os.Executable()> __sandbox_exec <orig argv…> + YAGENT_SANDBOX_SPEC（mock）
   │
   cmd.Start() → 内核强制（Seatbelt）
```

1. **一份 Policy，两个编译器**。`internal/sandbox` 把与机制无关的 `Policy` 编译到两端：macOS 生成 SBPL 交 `/usr/bin/sandbox-exec`（绝对路径，防 PATH 注入）；Linux 设计为 `main.go` 的 `__sandbox_exec` re-exec → `LockOSThread` → Landlock（ABI≥4，禁用 BestEffort）→ `syscall.Exec`，当前仅 mock。
2. **Wrap 契约极窄**：只在 `cmd.Start()` 之前重写 `cmd.Path / cmd.Args / cmd.Env`；**不动** `Setpgid` / `Cancel` / `WaitDelay` / `cmd.Dir` / `Stdout` / `Stderr`。`sandbox-exec` 只是 `bash`/`python` 的前缀，进程组语义不变（`Kill(-pgid)` 仍覆盖整棵子孙树），既有回归闸门（`TestExecuteRunBash_OutputCapKeepsDraining`、`TestExecuteRunBash_ReturnedCallSurvivesLaterCancel`）继续通过。
3. **失败形状与工具一致**：Wrap / 策略失败 → `{"success": false, "error": "sandbox unavailable: …；可用 [tools.sandbox] min_tier = \"none\" 显式降级后重试"}`，Go 层 error 为 nil（模型看到的是工具结果，不是 Go 错误）。
4. **Policy.Normalize()**：`~` 展开、相对路径按 `Workspace` 解析、去重排序（保证 SBPL 输出字节稳定，golden 测试依赖）、`Deny` 与 `FSRead`/`FSWrite` 的**精确相等**交集硬校验（冲突即 error）、`Workspace` 为空报错；用户显式写的 `extra_*` / `deny_paths` 路径拼错必须报错。
5. **SBPL 模板（顺序即语义，last-match-wins）**：

```scheme
(version 1)
(deny default (with message "yagent-sandbox"))
; 基础 allow：process-exec / process-fork（缺 fork 会被拒）/
;   signal (target same-sandbox) / process-info* / file-read-metadata /
;   sysctl-read / mach-lookup system.logger / iokit-open RootDomainUserClient /
;   ipc-posix-shm / ipc-posix-sem / pseudo-tty /
;   file-ioctl (/dev/null /dev/zero /dev/tty /dev/fd)
(allow file-read*)                              ; ① 全域读放行（必须先于过滤式规则）
(deny  file-read* (subpath …敏感根…))           ; ② 读隔离：/Users /private/var /private/tmp …
(allow file-read* (subpath <FSRead…>))          ; ③ 白名单 re-allow：workspace、工具链缓存…
(allow file-map-executable (subpath <FSRead 除 workspace…>))
(deny  file-write*)                             ; ④ 写严格白名单
(allow file-write* (subpath <FSWrite…>) (literal "/dev/null") (literal "/dev/zero")
                   (literal "/dev/tty") (literal "/dev/fd"))
; 网络：network=false 时不写任何 network 规则（deny default 下全拒）；
;        true 才追加 (allow network-outbound)(allow network-inbound)(allow network-bind)
(deny  file-write* (subpath <Deny…>))           ; ⑤ 末尾 deny（必须最后）
```

6. **为什么读是 deny-list 而不是设计稿的纯白名单**：本机 macOS 26.4.1 实测 `(deny default)` + 任何过滤式 `(allow file-read* (subpath …))` 都会让 `sandbox-exec` SIGABRT（exit 134，无 stderr）；实测可行配方为「unfiltered `(allow file-read*)` → 敏感根 `(deny file-read* (subpath …))` → `FSRead` re-allow」。写 / 网络 / `Deny` 仍是严格白名单（blanket `(deny file-write*)` + `(deny default)` 下不写 network）。该适配经用户确认（2026-12-31），详见 `internal/sandbox/AGENTS.md`。
7. **探针**：用真实生成的 profile 探测（不是空 `(allow default)`，窄 profile 回归只在真实规则上暴露），结果 `sync.Once` + `atomic.Value` 进程内缓存；`min_tier = "os"`（缺省）时探针不过即拒绝，绝不静默降级。
8. **PTC 的 Policy 不同点**：`FSWrite` 只给 `/tmp/ptc/u<euid>/<projectID>` 工作目录 + `os.TempDir()`；`FSRead` 追加 python 所在目录、runner 所在目录（`~/.yagent/bin` 或绝对化的 `dist/bin`）、工作目录与 `/tmp/ptc` 根；**不含 `~/.yagent/config`**（API key 在那里）。脚本回调工具走父进程（未沙箱），仍受 `programmaticForbiddenEffects` 约束。
9. **配置层接线**：`rawSandbox.Enabled *bool` 表达 presence（零值 false 而缺省 true，与 `PTCPresence` 同构）；`SetGlobalSandbox` 归一化（非法 `profile`/`min_tier` 回落缺省 + warn，切片去空串并克隆）；`LoadFromFile` 与 `SetGlobalPTC` 同处灌载。`sandbox.Engaged()` = `enabled && min_tier != "none"`，两个 spawn 点先问它再装策略（保证逃生门有效）。

### 新增 / 变更文件

- 新增 `internal/sandbox/`：`policy.go`、`wrap.go`、`seatbelt.go`（`//go:build darwin`）、`linux_mock.go`（`//go:build linux`）、`AGENTS.md`、3 个测试文件（26 个用例）
- 新增 `internal/config/sandbox.go` + `sandbox_test.go`
- 变更 `internal/config/raw.go`（`rawSandbox` + `normalizeTools`）、`internal/config/config.go`（`SetGlobalSandbox` 灌载）
- 变更 `internal/tools/system_operations.go`（run_bash 前后台两处 wrap）+ darwin 集成测试（7 例）
- 变更 `internal/ptc/{proc,paths,check,run}.go`（`startSession` wrap + runner 绝对化）+ darwin 集成测试（2 例）
- 变更 `main.go`（`__sandbox_exec` helper 接缝，`defer util.RecoverPanic()` 之前）
- 变更 `internal/blueprint/scan_golden_test.go`（module 图 golden：53 片 / 202 边）

### 验证

- `go test ./... -count=1`：46 个包全 ok；`go build ./...`、`go vet ./...`、`GOOS=linux GOARCH=arm64 go build ./...` 全过
- 行为闸门（darwin，真实执行）：越界写 `$HOME` 被拒 / 工作区写成功 / `curl` 默认断网失败 / `printenv` 看不到注入的 secret / 后台 bash 同样受沙箱约束 / 失败结果形状
- 已知边界：Linux 未实现（fail-closed mock）；PTC 脚本因 runner 静态护栏本就禁 `open`/`os`，越界写断言用假 python 探测；本机适配下读隔离为 deny-list 式（弱于纯白名单，个别未列入根目录的系统路径可能可读）。
