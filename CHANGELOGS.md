# CHANGELOGS

本文件记录 yagent 的重要功能变更与简约实现原理。最新条目在最前。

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
