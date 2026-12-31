# 沙箱执行落地方案：run_bash 与 PTC 的 OS 级隔离（macOS Seatbelt / Linux Landlock）

yagent 里真正能执行任意代码的地方只有两处：`run_bash`（`internal/tools/system_operations.go:42`，前台
`exec.CommandContext("bash","-c",…)` 在 `:83`、后台 `exec.Command("bash","-c",…)` 在 `:53`，**`cmd.Env`
从未设置 → 继承 yagent 全环境**）与 PTC（`internal/ptc/proc.go:222` 的
`exec.CommandContext(ctx, pythonPath, "-I","-S","-B", runner, mode)`）。两者都是"与 yagent 同 uid 的子进程"，
没有任何 OS 级边界：模型写一句 `cat ~/.ssh/id_rsa` 或 `curl -d @/etc/passwd …`，唯一的拦路者是应用层的
`WorkspaceGuard`（`internal/tools/workspace_guard.go:64`）—— 而 YOLO 一键全放行（`:46` `SetYoloMode`）。
本方案新建 `internal/sandbox`，把一份**与机制无关的权限意图（Policy）**编译到两端：macOS 生成 SBPL 交
`/usr/bin/sandbox-exec`；Linux 经隐藏子命令 `__sandbox_exec` re-exec 后在锁定线程上施加**显式 ABI** 的
Landlock 再 `syscall.Exec`；能力不足一律 **fail-closed**；YOLO 只免弹窗，不解沙箱。

| 项 | 值 |
|---|---|
| 适用模块 | 新建 `internal/sandbox`（Policy / 编译器 / 探针 / Wrap / Linux helper）、新建 `internal/config/sandbox.go`、`internal/config`（`raw.go` 指针字段 + `config.go` 归一化与 `SetGlobal*`）、`internal/tools`（run_bash 两处 spawn）、`internal/ptc`（spawn 一行）、`main.go`（`__sandbox_exec` 接缝） |
| 关键类型 | `sandbox.Policy`、`sandbox.Profile`、`sandbox.Tier`、`sandbox.Wrap(cmd *exec.Cmd, pol Policy) error`、`config.SandboxConfig`、`config.SandboxPresence` |
| 关键常量 | `TierOS` / `TierNone`；`DefaultSandboxConfig()`（`Enabled=true` / `Profile="workspace-write"` / `Network=false` / `MinTier="os"`）；`sandboxExecPath = "/usr/bin/sandbox-exec"`；`HelperArg = "__sandbox_exec"`；`SpecEnv = "YAGENT_SANDBOX_SPEC"`；`minLandlockABI = 4`；`runBashWaitDelay`（`system_operations.go:22`）、`maxShellOutputBytes`（`:28`，10MB）保持不变 |
| 关键配置 | `[tools.sandbox]`：`enabled` / `profile` / `network` / `min_tier` / `extra_read_paths` / `extra_write_paths` / `deny_paths` / `env_passthrough` |
| 证据来源 | 基于仓库当前代码实测（非推断）+ 外部资料调研（见参考资料） |

## 目录

1. [问题：两条任意代码执行面没有 OS 边界](#1-问题两条任意代码执行面没有-os-边界)
2. [设计总览：一份 Policy，两个编译器](#2-设计总览一份-policy两个编译器)
3. [权限意图模型：Policy / Profile / Tier](#3-权限意图模型policy--profile--tier)
4. [macOS 后端：Seatbelt](#4-macos-后端seatbelt)
5. [Linux 后端：Landlock](#5-linux-后端landlock)
6. [Seatbelt ↔ Landlock 语义对齐表](#6-seatbelt--landlock-语义对齐表)
7. [集成：run_bash、PTC 与配置](#7-集成run_bashptc-与配置)
8. [分层：WorkspaceGuard / YOLO 与沙箱](#8-分层workspaceguard--yolo-与沙箱)
9. [分期落地与验证闸门](#9-分期落地与验证闸门)
10. [硬约束与取舍](#10-硬约束与取舍)
11. [一句话总结](#11-一句话总结)
- [参考资料](#参考资料)

## 1. 问题：两条任意代码执行面没有 OS 边界

| 面 | spawn 坐标 | 进程形态 | 环境变量 | OS 级隔离 | 应用层防线 |
|---|---|---|---|---|---|
| `run_bash` 前台 | `system_operations.go:83` `exec.CommandContext(ctx,"bash","-c",command)` | `cmd.Dir = t.workingDir`（`:84`）；`WaitDelay = runBashWaitDelay`（`:91`，2s，`:22`）；`Setpgid`（`:97`）；`Cancel` 杀 `-pgid`（`:98`）；输出进 `util.CappedBuffer`（`:85`，`maxShellOutputBytes` 10MB，`:28`）；`Start` 后 `registerProcessGroup`（`:102-106`） | **未设置 `cmd.Env`** → 继承 yagent 全环境（含 API key） | 无。`cmd.Dir` 只是 cwd，不是边界 | `checkBash`（`workspace_guard.go:229`）：LLM 自评 `is_dangerous` + 命令串绝对路径扫描（`referencesOutsideWorkspace`，`:264`）→ `RequestAuth`（`:127`）弹窗 |
| `run_bash` 后台 | `system_operations.go:53` `exec.Command("bash","-c",command)` | `cmd.Dir`（`:54`）；`Setpgid`（`:58`）；`supervise.Root().Go(…reap…)`（`:71`）等 `cmd.Wait()`；**不登记 `liveGroups`**（`:56` 注释） | 同上，全继承 | 同上；且 `KillLiveProcessGroups`（`:166`）杀不到它 | 同上 |
| PTC | `internal/ptc/proc.go:222` `exec.CommandContext(ctx, pythonPath,"-I","-S","-B",runner,mode)` | `cmd.Env = minimalEnv()`（`:225`，实现 `:259`：只留 `PATH`/`HOME`/`LANG`）；`Setpgid`（`:227`）；`WaitDelay` 2s（`:228`）；`Cancel` 杀组（`:229-234`）；`Start`（`:247`） | 已裁剪（三项） | 无。`-I -S -B` 只是 Python 侧行为 | 静态护栏 L0–L5（`ptc_runner.py --check`）+ `checkPtc`（`workspace_guard.go:118`）+ `programmaticForbiddenEffects`（`internal/toolspec/effect.go:81`）挡掉脚本回调 `run_bash` |

三个要点：

- **注册声明是纯应用层元数据**：`internal/tools/specs_file.go:189` `run_bash` = `Effect: toolspec.EffectShell`、
  `NeedsAuth: true`、`Mutates: true`；`EffectShell` 定义在 `internal/toolspec/effect.go:37`，同时进
  `authEffects`（`:75`）与 `programmaticForbiddenEffects`（`:81`）。它决定"要不要弹窗"，不决定"能干什么"。
- **应用层防线是意图审查，不是能力上界**：`Adapter.Call`（`internal/tools/adapter.go:118`）在 L141
  `guard.Check` → L143 `RequestAuth` → L149 `a.fn(...)`。放行之后子进程与 yagent 同 uid、同文件系统视图、
  同网络。`[agent] yolo_mode = off|workspace|full`（`internal/config/raw.go:376 parseYoloMode`）→
  `SetYoloMode`（`workspace_guard.go:46`）→ `authBypassed`（`:57`）全绕过，`--yolo` / `--full-yolo`
  两个 flag 在 `main.go:136-137`。
- **接缝早就留好了，但没人接**：`docs/ptc-design.md:375`「沙箱后置的接缝」——「未来接沙箱时改的**只有
  这一行 spawn**」（`:377`，指 `proc.go:222`）；`docs/sandbox-design.md` 给了概念稿（Tier 模型、Landlock
  语义、ABI 表），但没有落到本项目任何一个坐标上。本文把那份概念稿落成可实施的接缝。

## 2. 设计总览：一份 Policy，两个编译器

```text
        LLM tool call (run_bash / ptc_run)
                    │
        Adapter.Call (adapter.go:118)
          ├─ guard.Check / RequestAuth     ← 应用层意图审查（弹窗 / YOLO 可绕）
          └─ a.fn(params)                  ← ExecuteRunBash / ptc.RunScript
                    │
              sandbox.Wrap(cmd, pol)       ← OS 能力上界（唯一新增的一层，YOLO 绕不过）
                ├─ darwin: cmd.Path/Args = /usr/bin/sandbox-exec -p <SBPL> -- <orig argv>
                └─ linux : cmd.Path/Args = <os.Executable()> __sandbox_exec <orig argv>
                            + YAGENT_SANDBOX_SPEC=<json>
                    │
              cmd.Start()  ──►  内核强制（Seatbelt / Landlock 域）
```

`internal/sandbox` 包职责：

| 文件 | 构建标签 | 职责 |
|---|---|---|
| `policy.go` | 无 | `Policy` / `Profile` / `Tier` 定义；`Normalize()`（展开 `~`、去重、排序、交集硬校验）；`DefaultPolicy()` 的缺省路径表 |
| `seatbelt.go` | `//go:build darwin` | SBPL 模板 + `compileSBPL(pol) (string, error)` + 路径转义 |
| `landlock_linux.go` | `//go:build linux` | `buildLandlockConfig(pol, abi)`（按 ABI 选 `landlock.V4..V10` 与规则）；`applyAndExec(spec)` |
| `probe_darwin.go` / `probe_linux.go` | 各平台 | 能力探针 + `sync.Once` 缓存 → `Tier` |
| `wrap.go` | 无（后端经同包符号分派） | `Wrap(cmd *exec.Cmd, pol Policy) error`：选后端、改写 argv、清洗 env、fail-closed |
| `helper.go` | `//go:build linux` | `__sandbox_exec` 入口：解 spec → `LockOSThread` → 施加 Landlock → `syscall.Exec` |

`Wrap` 契约：

| 项 | 约定 |
|---|---|
| 签名 | `func Wrap(cmd *exec.Cmd, pol Policy) error`，在 `cmd.Start()` **之前**调用 |
| 触碰 | 只重写 `cmd.Path` / `cmd.Args` / `cmd.Env`（清洗后）；**不动** `Setpgid` / `Cancel` / `WaitDelay` / `cmd.Dir` / `Stdout` / `Stderr` |
| 进程组语义 | `sandbox-exec` 与 helper 都是 `bash`/`python` 的**前缀**，`Setpgid` 生效在新进程本身，`Kill(-pgid)` 仍覆盖整棵子孙树 |
| 失败 | 返回 error（Tier 不足 / 探针失败 / 策略编译失败）；`ExecuteRunBash` 转成 `{"success": false, "error": …}` 且 error 文案带 `[tools.sandbox]` 配置提示 |
| 幂等 | 不幂等 —— 只在两个 spawn 点各调一次（§7.2 / §7.3） |
| 关闭 | `GlobalSandbox().Enabled == false` 时 `Wrap` 只做 env 清洗（§7.2），不包裹进程 |

Tier 模型：

| Tier | 含义 | 判据 |
|---|---|---|
| `TierOS` | 内核 / OS 强制策略 | darwin：`sandbox-exec -p <真实生成的 profile> /usr/bin/true` exit 0；linux：`LandlockGetABIVersion() >= 4` |
| `TierNone` | 无 OS 边界 | 只在 `min_tier = "none"` 时被接受，且 `slog.Warn` 留痕 |

- `min_tier` 缺省 `"os"`：探针不过 → **拒绝执行**（fail-closed），不静默降级。
- 探针结果进程内缓存（`sync.Once` + `atomic.Value`）：一次 `sandbox-exec` fork 虽只几毫秒，但每条
  `run_bash` 都探一次是浪费；配置改了要重启才重探，与 `SetGlobalPTC` 的"启动时初始化"同一条口径。

## 3. 权限意图模型：Policy / Profile / Tier

```go
// internal/sandbox/policy.go（示意）
type Policy struct {
	Profile   string   // "workspace-write"（缺省）| "read-only"
	Workspace string   // run_bash: t.workingDir；PTC: projectPath
	FSRead    []string // 精确白名单（Landlock 语义：不授予即拒绝）
	FSWrite   []string // workspace + tmp；read-only 时为空
	Deny      []string // 敏感路径（Seatbelt 侧显式 deny；Linux 侧靠"不授予"）
	Network   bool     // false = 不授予任何网络能力
}
```

预设：

| Profile | FSRead | FSWrite | Network |
|---|---|---|---|
| `workspace-write`（缺省） | 系统只读集 + 工具链缓存 + `$HOME/.gitconfig` + `Workspace` | `Workspace` + `os.TempDir()` + `/tmp` + `/var/tmp` | `pol.Network`（缺省 `false`） |
| `read-only` | 同上 | 空 | 同上 |

缺省路径表（`DefaultPolicy()` 的唯一事实源）：

| 类别 | 路径 | 说明 |
|---|---|---|
| 系统只读 | `/usr` `/bin` `/sbin` `/etc` `/lib` `/lib64` `/opt` `/System` `/Library` `/private/etc` | Linux 上不存在的（`/System`、`/Library`）由 `Normalize()` 跳过，不报错 |
| 运行时前缀 | `/usr/local` `/opt/homebrew` | darwin 的 `python3` / `git` 常在 `/opt/homebrew`；Linux 已含在 `/usr` |
| 工具链缓存 | `$HOME/go` `$HOME/.cache` `$HOME/.cargo` `$HOME/.rustup` `$HOME/.npm` `$HOME/.local` `$HOME/.pyenv` `$HOME/.nvm` | `go build` / `pip install --user` / `npm` 要写这里；**必须是精确子路径，不能整棵 `$HOME`** |
| 单文件只读 | `$HOME/.gitconfig` | `git commit` 需要读；不含 `$HOME/.git-credentials` |
| 可写 | `Workspace`、`os.TempDir()`、`/tmp`、`/var/tmp` | `read-only` 下全为空 |
| 缺省拒绝敏感集 | `~/.ssh` `~/.aws` `~/.gnupg` `~/.yagent` `~/.netrc` `~/.npmrc` `~/.pypirc` `~/.kube` `~/.docker/config.json` `~/.config/gh` | Seatbelt：SBPL 末尾 `(deny file-write* (subpath …))`，且因不在 `FSRead` 里，读也被 `(deny default)` 拒；Landlock：**不在白名单就什么都没授予** |

Landlock 的纯 allow-list 性质是这里最硬的约束：

- 内核文档原文：「Landlock is purely restrictive: it can only deny what the traditional check would have
  allowed, never grant additional privileges」，且**没有 deny / blacklist 规则** —— `Policy.Deny` 在 Linux
  侧无法表达成"拒一条"，只能靠"不授予"（或再叠一层 ruleset，规则栈上限 16 层，v1 不叠）。
- 所以 `FSRead` **必须是精确白名单**：写成 `$HOME` 就等于把 `~/.ssh` 一并放行。
- `Normalize()` 对交集做**硬校验**：`FSRead ∩ Deny` 或 `FSWrite ∩ Deny` 命中即 error（宁可让用户显式改
  配置，也不静默放宽）。
- `~/.yagent` 同时装着 PTC runner（`~/.yagent/bin/ptc_runner.py`）与配置（`~/.yagent/config/<profile>.toml`，
  含 API key）：run_bash 的 policy 完全不含它；PTC 的 policy 只授予 `~/.yagent/bin` 这一个子路径（§7.3）。

`Normalize()` 动作表：

| 动作 | 规则 |
|---|---|
| 展开 | `~/` → `os.Getenv("HOME")`；相对路径 → 相对 `Workspace` |
| 过滤不存在 | 只对**缺省集**跳过（`os.Stat` 失败即丢）；用户显式写的 `extra_*` / `deny_paths` 拼错必须报错 |
| 去重 + 排序 | 保证 `compileSBPL` 输出字节稳定（golden 测试依赖） |
| 交集校验 | `FSRead ∩ Deny`、`FSWrite ∩ Deny` → error |
| 兜底 | `Workspace == ""` → error（不知道该放行哪儿，不猜） |

## 4. macOS 后端：Seatbelt

调用形态：

| 项 | 值 |
|---|---|
| `cmd.Path` | `/usr/bin/sandbox-exec`（**绝对路径**，防 PATH 注入 —— 与 Codex 写死 `/usr/bin/sandbox-exec` 一致） |
| `cmd.Args` | `[/usr/bin/sandbox-exec, -p, <SBPL>, --, bash, -c, <command>]`（PTC 侧是 `--, python3, -I, -S, -B, <runner>, <mode>`） |
| 传参方式 | 策略经 `-p` 走 argv，不落临时文件（少一个"profile 被替换"的攻击面，也不留残留） |
| `--` | 终止 `sandbox-exec` 自身的选项解析 |

SBPL 模板（`compileSBPL` 的产物，路径由 `escapeSBPL` 逐个转义后拼入）：

```scheme
(version 1)
(deny default (with message "yagent-sandbox"))
(allow process-exec)
(allow process-fork)
(allow signal (target same-sandbox))
(allow process-info* (target same-sandbox))
(allow file-read-metadata)
(allow sysctl-read)
(allow mach-lookup (global-name "com.apple.system.logger"))
(allow iokit-open (iokit-user-client-class "RootDomainUserClient"))
(allow ipc-posix-shm)
(allow ipc-posix-sem)
(allow pseudo-tty)
(allow file-ioctl (literal "/dev/null") (literal "/dev/zero") (literal "/dev/tty") (literal "/dev/fd"))
; ---- 只读（FSRead）----
(allow file-read* (subpath "/usr") (subpath "/bin") (subpath "/System") (subpath "/Library")
                  (subpath "/private/etc") (subpath "/opt/homebrew") (subpath "/Users/me/proj")
                  (literal "/dev/null") (literal "/dev/zero") (literal "/dev/tty") (literal "/dev/fd"))
(allow file-map-executable (subpath "/usr") (subpath "/System") (subpath "/opt/homebrew"))
; ---- 可写（FSWrite）----
(allow file-write* (subpath "/Users/me/proj") (subpath "/private/tmp") (subpath "/var/tmp"))
; ---- 网络：network=false 时整段不出现 ----
; (allow network-outbound) (allow network-inbound) (allow network-bind)
; ---- 末尾 deny（last-match-wins，必须最后）----
(deny file-write* (subpath "/Users/me/.ssh") (subpath "/Users/me/.aws")
                  (subpath "/Users/me/.gnupg") (subpath "/Users/me/.yagent"))
```

要点：

- **顺序即语义**：SBPL 是 last-match-wins（sandbox-runtime 的 `(allow file-read*)` + 按
  `denyRead`/`allowRead` 覆盖正是靠这个）。所以 `Deny` 必须放在**最后**，才能压住前面
  `(allow file-write* (subpath <workspace>))` —— 例如 workspace 里恰好存在 `.ssh` / `.yagent` 子目录时。
  闸门 `TestSeatbeltProfileDenyLastMatchWins` 钉的就是这个顺序。
- `(allow file-read-metadata)` 单独给：`stat` 不该被拦，否则 `ls` / `git status` 满屏 EACCES，模型会误判
  工具坏了（与 Landlock 侧"`stat` 不受限"对等）。
- 网络：**缺省不写任何 network 规则** = 在 `(deny default)` 之下全拒；`network = true` 才追加
  `(allow network-outbound)(allow network-inbound)(allow network-bind)`（v1 不做端口 / 域名 allowlist，
  见 §9 Phase 3）。闸门 `TestSeatbeltProfileNetworkAbsentByDefault`。
- 路径转义：SBPL 字符串里 `"` 与 `\` 必须转义；含 `\n` 或控制字符的路径直接报错（配置被污染的信号）。
- **探针用真实生成的 profile**：`sandbox-exec -p <compileSBPL(pol)> /usr/bin/true`，不是
  `(allow default)` 空 profile —— 已知回归只在**窄 deny-default subpath profile** 上触发（macOS 27
  exit 134，coccinella-labs/harper#926），空 profile 探不出来。

探针退出码语义：

| exit | 含义 | 处置 |
|---|---|---|
| 0 | 可用 | `TierOS`，缓存 |
| 71 | `sandbox-exec` 在已沙箱化的环境里又被调用（嵌套） | 不可用 → fail-closed，文案「检测到嵌套沙箱」 |
| 134 (SIGABRT) | macOS 27 窄 profile 回归 | 不可用 → fail-closed，文案指向 `[tools.sandbox] min_tier = "none"` |
| 其他 / 启动失败 | 二进制缺失 | 不可用 → fail-closed |

## 5. Linux 后端：Landlock

re-exec 的形态：helper 就是**同一个二进制**（`os.Executable()`），不引入 `bwrap`、不引入第二个分发物。

接缝只有一处 —— `main.go:144 func main()` 在 `rootCmd.Execute()`（`main.go:163`）之前：

```go
// main.go（示意，本方案对 main.go 的唯一改动）
func main() {
	if len(os.Args) > 1 && os.Args[1] == sandbox.HelperArg { // "__sandbox_exec"
		os.Exit(sandbox.RunHelper(os.Args[2:])) // 成功时 syscall.Exec 替换进程，永不返回
	}
	defer util.RecoverPanic()
	...
}
```

父进程侧（`wrap.go` 的 linux 分支）：

```go
self, err := os.Executable()
spec := sandbox.Spec{Policy: pol, Argv: origArgv, Env: cleanEnv}
cmd.Path = self
cmd.Args = append([]string{self, sandbox.HelperArg}, origArgv...)
cmd.Env = append(cleanEnv, sandbox.SpecEnv+"="+jsonSpec) // YAGENT_SANDBOX_SPEC
```

helper 步骤（`helper.go`，`//go:build linux`）：

```go
func RunHelper(argv []string) int {
	spec := decodeSpec(os.Getenv("YAGENT_SANDBOX_SPEC"))          // 1
	runtime.LockOSThread()                                         // 2 永不解锁
	abi := llsyscall.LandlockGetABIVersion()                       // 3
	if abi < minLandlockABI { return reportAndExit(125, …) }       //   0=不支持，<4=无 TCP 规则
	cfg, rules, err := buildLandlockConfig(spec.Policy, abi)       // 4 按 ABI 选最高预设，禁 BestEffort
	if err != nil { return reportAndExit(125, …) }
	fd, flags, err := cfg.NewRulesetFD(rules...)                   // 5 fd<0 即失败
	if err != nil || fd < 0 { return reportAndExit(125, …) }
	defer unix.Close(fd)                                           // 6 调用方负责关闭
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil { … } // 7 调用方自己加
	if err := llsyscall.LandlockRestrictSelf(fd, flags); err != nil { … }        // 8 只作用于当前线程
	return int(syscall.Exec(spec.Argv[0], spec.Argv, spec.Env))    // 9 成功即替换进程
}
```

| # | 步骤 | 为什么 |
|---|---|---|
| 1 | 从 `YAGENT_SANDBOX_SPEC` 解 JSON | 长策略不塞 argv；spec 里只有路径与布尔，没有秘密 |
| 2 | `runtime.LockOSThread()`，**永不 `Unlock`** | Landlock 施加在**当前 OS 线程**；Go 运行时多线程，不锁则 goroutine 可能被换到未受限线程。go-landlock `NewRulesetFD` 注释明确：单线程用法必须 `LockOSThread` 且事后永不 `Unlock` |
| 3 | `LandlockGetABIVersion()` | **查 ABI 不查内核版本号**（发行版会 backport）；返回 0 = 内核不支持 |
| 4 | `buildLandlockConfig(pol, abi)` | ABI≥6 → 含 scoped signals / abstract UDS；ABI≥10 → 含 UDP bind/connect/send；ABI≥5 → 含 `IOCTL_DEV`；最低 V4；**绝不用 `BestEffort()`** |
| 5 | `cfg.NewRulesetFD(...)`（v0.11.1+） | 返回的 fd 带 close-on-exec；"无东西可强制"时 `fd = -1` → 视为失败（不能"什么都没限制"就跑） |
| 6 | `unix.Close(fd)` | 注释写明"调用方负责 Close"；正常路径 `Exec` 前也会关，`CLOEXEC` 是兜底 |
| 7 | `Prctl(PR_SET_NO_NEW_PRIVS,1,0,0,0)` | `NewRulesetFD` 返回的 flags **不含** NO_NEW_PRIVS 与 TSYNC，要调用方自己加；缺了它 `landlock_restrict_self` 直接 EPERM |
| 8 | `llsyscall.LandlockRestrictSelf(fd, flags)` | 不带 TSYNC → 只作用于当前 OS 线程 |
| 9 | `syscall.Exec(argv0, argv, env)` | execve 后进程只剩当前线程，Landlock 域随之保留，并由新程序及其 `clone(2)` 后代继承（内核文档：「Every new thread resulting from a clone(2) inherits Landlock domain restrictions from its parent」） |

为什么不用 TSYNC / libpsx 全线程逻辑：

- `Config.Restrict` 在 ABI≥8 用 `LANDLOCK_RESTRICT_SELF_TSYNC`、<8 走 libpsx（依赖 cgo）。我们**不需要**
  全线程语义：helper 除了主 goroutine 什么都不做，下一步就是 `Exec`；单线程 + `LockOSThread` 是最干净的
  语义，且不引入 cgo。
- 反过来，若把 `Restrict` 用在 yagent 主进程上，就是 `docs/sandbox-design.md` 里说的"原地沙箱化 agent
  自身"—— 会把 yagent 自己的 LLM 调用、日志写盘、TUI 全关进去，本方案不做。

网络语义（v1）：

| `Network` | Linux 侧做法 |
|---|---|
| `false`（缺省） | 不授予任何 TCP `bind`/`connect` 权限（ABI≥4 的 handled net 位默认拒）；UDP 在 ABI<10 上**无法限制**（§6 诚实清单） |
| `true` | `HandledAccessNet` 置空（不 handle 网络位）→ 内核不做任何网络限制 |

其他约束：

- Go 1.28+ 才有 `SysProcAttr{NoNewPrivs, UseLandlock, LandlockFD, LandlockFlags}`，本项目 `go 1.25.8`
  （`go.mod:3`）用不了 → 只能 re-exec。
- fd 卫生：`NewRulesetFD` 的 fd 带 `CLOEXEC`；helper 只继承标准流（`cmd.Stdout/Stderr` 由 `exec.Cmd`
  装配），**不额外传 fd** —— 内核文档：「Files or directories opened before the sandboxing are not subject
  to these restrictions」，沙箱前打开的 fd 是越狱通道。
- 仓库目前**零 `//go:build` 平台标签先例**（`internal/` 与 `main.go` 全量搜索无命中）：`helper.go` /
  `landlock_linux.go` / `seatbelt.go` 是第一处，需在 `internal/sandbox/AGENTS.md` 记一笔。
- seccomp 留到 Phase 3（UDP / raw socket / MPTCP / 信号兜底）。

## 6. Seatbelt ↔ Landlock 语义对齐表

| 能力 | Seatbelt（macOS） | Landlock（Linux，ABI） | 本方案处理 |
|---|---|---|---|
| 文件读 | `(deny default)` + `(allow file-read* (subpath …))` | `FS_READ_FILE` / `FS_READ_DIR`（V1+） | 直接映射 `FSRead` |
| 文件写 | `(allow file-write* …)` + 末尾 `(deny file-write* …)` | `WRITE_FILE` / `MAKE_*` / `REMOVE_*`（V1+）、`REFER`（V2+）、`TRUNCATE`（V3+） | 映射 `FSWrite`；truncate 缺口由 ABI 闸门（≥4）排除 |
| 文件执行 | `(allow process-exec)`，可精确到单个 binary | `FS_EXECUTE`（V1+，inode 级） | Seatbelt 侧全开 `process-exec`（否则起不了子进程）；Landlock 侧只授予白名单路径的 `EXECUTE` |
| 路径元数据 `stat` | `(allow file-read-metadata)` | **不受限**（Landlock 无法限制 stat） | Seatbelt 显式放行 → 对等 |
| TCP bind / connect | `(allow network-bind)` / `(allow network-outbound)`，可按地址端口 | 按端口（V4+），**只管 classic TCP，MPTCP 不受限** | `network=false` → 不授予 net 位；MPTCP 缺口进诚实清单 |
| UDP | `network*` 覆盖 | UDP bind/connect/send 要 **V10+** | ABI<10 无法限制 → Phase 3 seccomp |
| raw socket | `network*` 覆盖 | **不限制** | Phase 3 seccomp |
| Unix socket | `network-outbound (local unix-socket …)` | 路径名 UDS connect/sendmsg（V9+）、abstract（V6+） | 走默认拒绝 / 不授予；ABI<6 缺口进诚实清单 |
| 信号 | `(allow signal (target same-sandbox))` | scoped signals（V6+） | ABI≥6 授予 scoped signals；<6 无限制 |
| ioctl 设备 | `(allow file-ioctl (literal …))` | `IOCTL_DEV`（V5+） | 只放行 `/dev/null` `/dev/zero` `/dev/tty` `/dev/fd` |
| mount / 拓扑修改 | `file-mount` deny | **固有禁止** | 无需处理（Landlock 更强） |
| 进程 fork / exec | `(allow process-fork)` / `(allow process-exec)` | 不限制 | 两端都放行（agent 必须能起子进程） |
| 规则模型 | last-match-wins，**可 deny** | 纯 allow；同层取并（「at least one of its rules encountered on the path grants the access」）、跨层取交（「only access … if all its enforced policy layers grant the access」）；**无 deny/blacklist**；规则栈上限 16 层 | `Deny` 在 Linux 侧只表达为"不在白名单"；`Normalize()` 用交集硬校验把语义差抹平 |
| 未列举操作 | `(deny default)` 覆盖一切 | **只拒 handled 位；未列出的权限不被拒** | 见诚实清单 |
| 不可限制项 | 基本没有（覆盖 syscall 面） | `chdir` `stat` `flock` `chmod` `chown` `setxattr` `utime` `fcntl` `access` **不受限** | 文档明示，不承诺 |

诚实清单（两端不对等项 + 兜底）：

| 不对等项 | 后果 | 兜底 |
|---|---|---|
| Landlock 无 deny 规则 | 无法表达"在可写目录里再排除一个子目录" | `Normalize()` 交集硬校验；敏感路径永远不进白名单 |
| 未 handle 的操作默认开放（`chmod`/`chown`/`flock`/`utime`/`access`/`stat`/`fcntl`） | 能改权限位、能加锁、能读时间戳，但改不动内容 | Phase 3 seccomp；Seatbelt 侧无此缺口 |
| MPTCP 不受限（Go 1.24+ `net.Listen` 默认 MPTCP，Erratum 1） | `network=false` 下仍可能建 MPTCP 监听 / 连接 | Phase 3 seccomp 拦 `socket(AF_INET, SOCK_STREAM, IPPROTO_MPTCP)` |
| UDP（ABI<10）/ raw socket | 完全不受限 | Phase 3 seccomp；ABI≥10 的 UDP 已覆盖 |
| 信号（ABI<6） | 可向沙箱外同 uid 进程发信号 | Phase 3 seccomp；ABI≥6 已覆盖 scoped signals |
| 沙箱前已打开的 fd | 不受任何限制 | `Wrap` 只在 `Start` 前改 argv；不额外传 fd；`CLOEXEC` 保住 |
| `sandbox-exec` 已 DEPRECATED（man page 2017） | Apple 无替代 API、无移除时间表 | 每次进程启动探针一次；失败 fail-closed |
| macOS 27 窄 profile 回归（exit 134） | 探针报错 → `run_bash`/PTC 直接拒绝 | 文案引导 `min_tier = "none"` 显式降级并留痕 |
| `sandbox-exec` 嵌套（exit 71） | 探针识别为不可用 | 同上 |

## 7. 集成：run_bash、PTC 与配置

### 7.1 配置 schema

```toml
[tools.sandbox]
enabled = true                # 缺省 true；显式写 false 才关闭（presence 语义）
profile = "workspace-write"   # "workspace-write"（缺省）| "read-only"
network = false               # 缺省 false：不授予网络
min_tier = "os"               # "os"（缺省）| "none"（允许无沙箱运行）
extra_read_paths = []         # 追加只读
extra_write_paths = []        # 追加可写
deny_paths = []               # 追加敏感路径（Seatbelt 显式 deny；Linux 侧参与交集硬校验）
env_passthrough = []          # 追加透传的环境变量名
```

`internal/config/sandbox.go`（照 `internal/config/ptc.go` 的写法，逐项对应）：

| `ptc.go` 的构件 | `sandbox.go` 对应物 | 说明 |
|---|---|---|
| `PTCConfig`（toml tag） | `SandboxConfig` | 字段：`Enabled` `Profile` `Network` `MinTier` `ExtraReadPaths` `ExtraWritePaths` `DenyPaths` `EnvPassthrough` |
| `DefaultPTCConfig()` | `DefaultSandboxConfig()` | `Enabled: true`、`Profile: "workspace-write"`、`Network: false`、`MinTier: "os"`、三个路径切片 nil、`EnvPassthrough: nil` |
| `PTCPresence{RequireAuth}` | `SandboxPresence{Enabled}` | 只有"零值 false 而缺省 true"的 `Enabled` 需要 presence；`Network` 缺省 false，写 false 与不写同义，不需要 presence |
| `SetGlobalPTC(c,p)` | `SetGlobalSandbox(c,p)` | 归一化：`Enabled` 只在键出现时取传入值（否则 true）；`Profile` 不认识 → `"workspace-write"` + `slog.Warn`；`MinTier` 不认识 → `"os"` + warn；切片去空串 |
| `GlobalPTC()` | `GlobalSandbox()` | 返回拷贝（`sync.RWMutex` 保护） |
| `SetGlobalPTC` 末尾那条 `slog.Info("ptc enabled", …)` | `SetGlobalSandbox` 末尾 `slog.Info("sandbox configured", …)` | 只打一条，避免启动刷屏；`Enabled=false` 额外打一条 `slog.Warn`（逃生门留痕） |
| `rawTools.PTC *rawPTC`（`internal/config/raw.go:82`，`rawTools` 在 `:80`） | `rawTools.Sandbox *rawSandbox` | 指针表达 presence |
| `normalizeTools`（`internal/config/raw.go:391`）读 `rc.Tools.PTC` | 同一函数里读 `rc.Tools.Sandbox` | 与 ptc 并列，不改结构 |
| `SetGlobalPTC(cfg.Tools.PTC, PTCPresence{})`（`internal/config/config.go:641`） | `SetGlobalSandbox(cfg.Tools.Sandbox, SandboxPresence{Enabled: raw.Tools.sandboxEnabledSet()})` | 必须在 `LoadFromFile`（`config.go:594` 起）里灌：装配层不经过 `llm.LoadConfig` 那条路径（与 ptc 同一个坑，见 `config.go:639-640` 注释） |

### 7.2 run_bash 两处 spawn

| 位置 | 现状 | 改动 |
|---|---|---|
| 后台（`system_operations.go:53`） | `exec.Command("bash","-c",command)` → `:54` Dir → `:58` Setpgid → `:60` Start | Start 前一行：`if err := sandbox.Wrap(cmd, pol); err != nil { return failResult(err), nil }` |
| 前台（`system_operations.go:83`） | `exec.CommandContext(...)` → `:84` Dir → `:91` WaitDelay → `:97` Setpgid → `:98` Cancel → `:102` Start | 同上，插在 `:84` 之后、`:102` Start 之前 |

- `pol` 的来源：`Workspace: t.workingDir`（`system_operations.go:32` 结构体字段），其余由
  `sandbox.PolicyForWorkspace(t.workingDir)` 从 `GlobalSandbox()` 补齐。
- 失败形状与既有分支同形（`system_operations.go:60-65` 后台 Start 失败那条）：返回
  `{"success": false, "error": "sandbox unavailable: …；可用 [tools.sandbox] min_tier = \"none\" 显式降级后重试"}`
  且 Go 层 error 为 `nil` —— 模型看到的是工具结果，不是一个 Go 错误。
- **env 清洗**（在 `Wrap` 内）：缺省只留 `PATH` `HOME` `LANG` `LC_*` `TERM` `TMPDIR`，其余（`OPENAI_API_KEY`
  `ANTHROPIC_API_KEY` 等）全部剔除；`env_passthrough` 里的名字逐个从 `os.Environ()` 抄回。先例是 PTC 的
  `minimalEnv()`（`internal/ptc/proc.go:259`）。**清洗独立于 `enabled`**：关沙箱不等于要把 API key 递给
  `bash -c` —— 环境泄漏与 OS 边界是两件事，要恢复旧行为必须在 `env_passthrough` 里显式列出名字。
- 不动的部分：`Setpgid`（`:58`/`:97`）、`Cancel` 杀组（`:98`）、`WaitDelay`（`:91`）、`liveGroups` 登记
  （`:102-106`）、`CappedBuffer`（`:85`）、后台 `supervise.Root()` reap（`:71`）。两条既有回归闸门
  `TestExecuteRunBash_OutputCapKeepsDraining`、`TestExecuteRunBash_ReturnedCallSurvivesLaterCancel`
  必须继续过。

### 7.3 PTC

| 项 | 值 |
|---|---|
| 改动点 | `internal/ptc/proc.go:222` 之后加一行 `sandbox.Wrap(cmd, ptcPolicy)`（在 `:225` `cmd.Env = minimalEnv()` 之后、`:247` `cmd.Start()` 之前） |
| `FSRead` | Python prefix（`filepath.Dir(pythonPath)`，`pythonPath` 来自 `:212` 的 `exec.LookPath`）+ `Workspace`（projectPath）+ `~/.yagent/bin`（`RunnerPath()`，`proc.go:34`，经 `embedbin.BinPath`）+ 系统只读集 + `/tmp/ptc`；**不含 `~/.yagent/config`**（API key 在那里） |
| `FSWrite` | `/tmp/ptc/u<euid>/<projectID>`（`internal/ptc/paths.go:142` 的 `filepath.Join(rootDir,"u"+euid,projectID)`，`rootDir` 是 `paths.go:30` 的 `"/tmp/ptc"`）+ `os.TempDir()` |
| `Network` | 跟随 `[tools.sandbox] network`（缺省 false） |
| 不变 | 预算（`DefaultLimits()`）、`-I -S -B`、`minimalEnv()`、Setpgid + Cancel + WaitDelay、JSON-lines 协议、L0–L5 静态护栏 |
| 接缝 | `docs/ptc-design.md:377`「改的只有这一行 spawn」—— 正是 `proc.go:222` |

- `pythonPath` 若是 pyenv / venv / `/opt/homebrew` 路径，必须落在 `FSRead` 里，否则 `Exec` 阶段 EACCES；
  缺省由 `DefaultPolicy` 的 `~/.pyenv` 与 `/opt/homebrew` 覆盖，其余靠 `extra_read_paths`，错误文案要指到
  这个键。
- 脚本回调工具（`port.PTCCall`）走的是**父进程**（yagent 自己，未沙箱）的 `Surface.Lookup` 链路 —— 沙箱只
  约束 runner 子进程；回调仍受 `programmaticForbiddenEffects`（`effect.go:81`）约束（`EffectShell` 被排除，
  脚本回调不到 `run_bash`）。

### 7.4 main.go 接缝

| 位置 | 改动 |
|---|---|
| `main.go:144` `func main()` | 第一行之前：`if len(os.Args) > 1 && os.Args[1] == "__sandbox_exec" { os.Exit(sandbox.RunHelper(os.Args[2:])) }` |
| `main.go:145` `defer util.RecoverPanic()` | 不动；helper 分支在它之前 `os.Exit` |
| `main.go:163` `rootCmd.Execute()` | 不动 |
| `main.go:124` `func init()` | 不动（cobra flag 注册与 helper 无关） |

- helper 必须是 `os.Exit(...)` 而不是 `return`：`main` 的 `defer util.RecoverPanic()` 与后面的 models 目录
  加载都不该在 helper 路径上跑（helper 只允许标准流输出，任何日志都会污染 `bash` 的 stderr）。
- 平台标签是仓库第一处 `//go:build`（§5）。

## 8. 分层：WorkspaceGuard / YOLO 与沙箱

```text
LLM tool call (run_bash / ptc_run)
   │
   ▼  第 1 层：应用层意图审查
Adapter.Call (adapter.go:118)
   ├─ guard.Check       (adapter.go:141 → workspace_guard.go:64)
   ├─ guard.RequestAuth (adapter.go:143 → workspace_guard.go:127 弹窗)
   │      └─ YOLO: authBypassed (workspace_guard.go:57) 直接 return nil
   ▼
ToolFunc (a.fn)  ── ExecuteRunBash / ptc.RunScript
   │
   ▼  第 2 层：OS 能力上界
sandbox.Wrap(cmd, pol)   ← 唯一不受 YOLO 影响的层
   │
   ▼
cmd.Start() → Seatbelt / Landlock 强制
```

| 层 | 职责 | 被 YOLO 绕过？ | 失败时 |
|---|---|---|---|
| `WorkspaceGuard.Check` | 意图审查：`checkBash` 用 LLM 自评 `is_dangerous` + 绝对路径扫描（`workspace_guard.go:229` / `:264`）；`checkFileOp`（`:192`）判路径；`checkPtc`（`:118`） | 是（`authBypassed`，`:57`） | 只影响"要不要问用户" |
| `RequestAuth` | 弹窗（`user_help_needed` → `user_help_response`），`allow_session` / `allow_all_session` / `allow_all_project`，项目级落盘 `~/.yagent/settings.json` | 是（`SetYoloMode`，`:46`） | 用户拒绝 → 工具不执行 |
| `sandbox.Wrap` | 能力上界：能读哪些路径、能写哪些、能不能联网 | **否** | 探针 / ABI 不过 → 工具返回失败 |

- **YOLO 只跳确认，不拆沙箱**：`--yolo` / `--full-yolo`（`main.go:136-137`）改的是 `YoloMode` 字段，不进
  `sandbox`。要真跑无沙箱必须改配置（`enabled = false` 或 `min_tier = "none"`），两条都在 `SetGlobalSandbox`
  与探针降级那一刻各打一条 `slog.Warn` 留痕。
- **不新增弹窗**：沙箱不参与授权决策，它只回答"能不能执行"。想放开就改
  `~/.yagent/config/<profile>.toml`，不点第五种按钮。

## 9. 分期落地与验证闸门

| Phase | 范围 | 验收 |
|---|---|---|
| 1（macOS 优先） | `internal/config/sandbox.go`（+ `raw.go` 指针字段、`config.go:641` 旁 `SetGlobalSandbox`）+ `internal/sandbox`（Policy / Tier / 探针 / seatbelt）+ run_bash 前后台 wrap + env 清洗 + PTC wrap | darwin：越界写被拒（`echo x > ~/escape.txt` → Permission denied）；`env` 里看不到 API key |
| 2（Linux） | `__sandbox_exec` helper（`main.go:144` 接缝）+ `landlock_linux.go` + ABI 闸门（≥4）+ `//go:build linux` 测试 | linux：同三例（越界写 / curl 失败 / 工作区内写成功）；ABI<4 的主机 fail-closed |
| 3（补齐） | seccomp 兜底（UDP ABI<10 / raw / MPTCP / 信号）、本地代理域名 allowlist 网络、MCP server spawn（`internal/mcp/client.go:124`）覆盖、可选 `EnableLoggingForSubprocesses` 调试、确认框提示文案（"将以沙箱执行"） | 各自单测 + 手工 smoke |

验证闸门（表体例同 `docs/steering-design.md` §7）：

| 包 | 测试 |
|---|---|
| `internal/sandbox`（6） | `TestPolicyNormalizeExpandsHome`、`TestPolicyNormalizeRejectsDenyIntersect`、`TestSeatbeltProfileGolden`、`TestSeatbeltProfileDenyLastMatchWins`、`TestSeatbeltProfileNetworkAbsentByDefault`、`TestWrapFailsClosedWhenProbeFails` |
| `internal/config`（2） | `TestSandboxConfigDefaultsPresence`、`TestSetGlobalSandboxNormalizes` |
| `internal/tools`（6） | `TestRunBashSandboxDeniesWriteOutsideWorkspace`、`TestRunBashSandboxAllowsWorkspaceWrite`、`TestRunBashSandboxScrubsEnv`、`TestRunBashSandboxDeniesNetworkDefault`、`TestRunBashBackgroundSandboxApplies`、`TestRunBashSandboxFailClosedResultShape` |
| `internal/ptc`（1） | `TestPTCSandboxApplies` |
| `internal/sandbox`（linux，3） | `TestLandlockConfigForABI`、`TestLandlockConfigRejectsABIBelow4`、`TestSandboxExecHelperAppliesLandlock` |
| 既有回归（必过） | `TestExecuteRunBash_OutputCapKeepsDraining`、`TestExecuteRunBash_ReturnedCallSurvivesLaterCancel` |

手工 smoke：

| 平台 | 命令 | 期望 |
|---|---|---|
| darwin | `sandbox-exec -p '(version 1)(allow default)' /usr/bin/true` | exit 0（探针基线） |
| darwin | yagent 里 `run_bash: echo x > ~/escape.txt` | 失败，stderr 含 `Operation not permitted` / `Permission denied` |
| darwin | `run_bash: curl -sS https://example.com` | 失败（`network=false` 下 connect / DNS 被拒） |
| darwin | `run_bash: echo ok > ./sandbox-probe.txt` | 成功，文件落在工作区 |
| darwin | `run_bash: env \| grep -i api_key` | 无输出（env 已清洗） |
| linux | 同三例（越界写 / curl / 工作区内写） | 同上；`cat /proc/self/status \| grep NoNewPrivs` → `1` |

## 10. 硬约束与取舍

1. **fail-closed 优先于可用性**。探针不过、ABI<4、`NewRulesetFD` 返回 `-1`，一律拒绝执行而不是降级放行。
   代价：老 Linux 内核（<6.7）与 macOS 27 回归机器上 `run_bash` / PTC 直接不可用，用户必须显式写
   `min_tier = "none"`。
2. **禁用 `BestEffort()`**。官方警告原文：「a best-effort call to RestrictPaths() will succeed without
   error even when Landlock is not available at all on the current kernel」；实现里 `restrict.go` 的
   `downgrade()` 可以降到 v0（什么都不做）。安全边界不能建在一个会静默变成 no-op 的调用上。
3. **不用 sandboxec**（`go.dw1.io/x/exp/sandboxec`）：它第一个 `Command` 调用就对**整个 Go 进程所有
   goroutine** 施加限制直到进程退出 —— 与 yagent 的"每条命令独立沙箱"根本冲突（`run_bash` 是并发的，
   `liveGroups` 里可以同时挂多个前台组）。只借鉴 API 形状。
4. **Landlock 不是 Seatbelt 的对等物**。纯 allow、无 deny、只拒 handled 位（`stat` / `chmod` / `chown` /
   `flock` / `utime` / `fcntl` / `access` 不受限）、MPTCP 不受限、UDP 要 ABI≥10、raw socket 不受限、信号要
   ABI≥6。v1 接受这些缺口并写进 §6 诚实清单；Phase 3 用 seccomp 兜。
5. **re-exec helper 的单线程语义**：`runtime.LockOSThread()` + 永不解锁 + 立即 `syscall.Exec`；不用 TSYNC
   （ABI≥8）/ libpsx（cgo），因为 helper 不需要全线程语义。Go 1.28+ 的 `SysProcAttr{UseLandlock, …}` 在本项目
   `go 1.25.8` 上不存在，只能 re-exec。
6. **沙箱前已打开的文件不受限**（内核文档：「Files or directories opened before the sandboxing are not
   subject to these restrictions」），且规则施加后只能加不能减。所以 helper 不额外传 fd、
   `NewRulesetFD` 的 `CLOEXEC` 必须保住，`Wrap` 不做"先开文件再沙箱"的事。
7. **YOLO 不拆沙箱**。安全边界与"要不要问用户"解耦：前者由配置决定，后者由 YOLO 决定。唯一逃生门是
   `enabled = false` 与 `min_tier = "none"`，两条都 `slog` 留痕。
8. **`Wrap` 不触碰进程组 / 取消 / reap 语义**：`Setpgid`（`:58` / `:97`）、`Cancel`（`:98`）、`WaitDelay`
   （`:91`）、`liveGroups`（`:102-106`、`:166`）、`supervise.Root()` reap（`:71`）、`CappedBuffer`（`:85`）
   一个字不动 —— 这些是 2026-10-26 事故与 `TestExecuteRunBash_ReturnedCallSurvivesLaterCancel` 钉下来的
   行为，`sandbox-exec` / helper 只是把 argv 换成"沙箱前缀 + 原 argv"，进程组语义不变。
9. **v1 不覆盖的 spawn**：`internal/mcp/client.go:124`（MCP server，且继承全 `os.Environ()`）、
   `internal/gitinfo/gitinfo.go:88` 与 `internal/agents/git_checkpoint.go:747`（git）、
   `internal/tools/search_operations.go:93`（rg）、`internal/browserctl/spawn.go:54`（argv 直传、无 shell）、
   `internal/agents/spawner.go:89`（plasma python pyz）、TUI 的 fzf。它们大多不执行 LLM 字符串（MCP server
   自身除外），MCP 在 Phase 3 覆盖。
10. **日志与错误可读性**：错误文案必须能指到 `[tools.sandbox]` 的某个键（`min_tier` /
    `extra_read_paths` / `env_passthrough`），否则用户只看到 `Operation not permitted` 却不知道去哪儿改。
    `slog.Info("sandbox configured", …)` 启动只打一条（照 `SetGlobalPTC` 的"缺省不刷屏"口径），
    `enabled = false` 与 `min_tier = "none"` 各打一条 `slog.Warn`。
11. **`sandbox-exec` 已 DEPRECATED 但仍在**：man page（2017）标 DEPRECATED、推荐 App Sandbox，Apple 没有
    移除时间表，macOS 15 / 26 / 27 都有人证实二进制仍在跑；本机 macOS 26.4.1（Darwin 25.4.0 arm64）实测
    `sandbox-exec -p '(version 1)(allow default)' /bin/echo sandbox-ok` → `sandbox-ok`, exit 0。所以用，但
    **必须探针**。
12. **`Policy.Deny` 在两端语义不同**：Seatbelt 是真 deny（末尾 last-match-wins），Landlock 是"不授予"。
    `Normalize()` 用交集硬校验把语义差抹平到"用户写不出自相矛盾的策略"。

## 11. 一句话总结

> **新建 `internal/sandbox`，把一份与机制无关的 `Policy`（profile + 精确白名单 + 敏感拒绝集 + network
> 开关）编译到两端：macOS 生成 last-match-wins 的 SBPL 交绝对路径 `/usr/bin/sandbox-exec -p … --`，Linux
> 经 `main.go:144` 之前的 `__sandbox_exec` re-exec 到锁定线程上用显式 ABI 的 Landlock（≥V4，禁
> `BestEffort`）`NewRulesetFD` → `Prctl(NO_NEW_PRIVS)` → `LandlockRestrictSelf` → `syscall.Exec`；`Wrap`
> 只在 `Start` 前重写 argv 并清洗 env（run_bash 从此不再继承 API key），探针不过一律 fail-closed，YOLO 只
> 免弹窗不解沙箱，唯一逃生门是 `[tools.sandbox] enabled = false` / `min_tier = "none"` 且必须留痕。**

## 参考资料

- 仓库内：`docs/sandbox-design.md`（概念稿）、`docs/ptc-design.md`（§11.4 沙箱后置的接缝，`:375-382`）、
  `docs/steering-design.md`（本文体例模板）
- go-landlock：https://github.com/landlock-lsm/go-landlock （v0.11.3，2026-12-30）、releases 页、
  `config.go` / `restrict.go` / `landlock/syscall` 子包
- Linux 内核 Landlock 文档：https://docs.kernel.org/userspace-api/landlock.html 、
  https://docs.kernel.org/security/landlock.html
- sandboxec：https://pkg.go.dev/go.dw1.io/x/exp/sandboxec
- Anthropic sandbox-runtime：https://github.com/anthropics/sandbox-runtime
- OpenAI Codex sandboxing：https://github.com/openai/codex 、https://learn.chatgpt.com/docs/sandboxing
- sandbox-exec 现状：https://github.com/apple/containerization/issues/737 、
  https://github.com/coccinella-labs/harper/issues/926 、
  https://github.com/anthropics/claude-code/issues/26095
- 本机实测：macOS 26.4.1（Build 25E253，Darwin 25.4.0 arm64），`/usr/bin/sandbox-exec` 存在；
  `sandbox-exec -p '(version 1)(allow default)' /bin/echo sandbox-ok` → `sandbox-ok`, exit 0；本机无
  `bwrap`；`python3` 3.9.6

