# internal/sandbox

把一份与机制无关的权限意图（`Policy`）编译成 OS 级沙箱前缀。设计稿：
`docs/sandbox-implementation-design.md`（§2 总览 / §3 Policy / §4 Seatbelt / §6 语义对齐 / §10 硬约束）。

## 边界（不负责什么）

- **不做应用层审查**：`WorkspaceGuard` 弹窗 / YOLO 仍在 `internal/tools`，YOLO 只免弹窗、不解沙箱（§8）。
- **不 spawn 任何工具进程**：`Wrap` 只在调用方 `cmd.Start()` 之前改 `cmd.Path/Args/Env`。
  两个调用点（`internal/tools/system_operations.go` 的前后台 `bash`、`internal/ptc/proc.go`）属后续步骤。
- **不读 `[tools.sandbox]` 的 TOML**：只有 `PolicyForWorkspace/PolicyForPTC/Wrap` 读
  `config.GlobalSandbox()`；`DefaultPolicy` 是纯函数（探针刻意不用用户配置）。

## 文件与平台标签（仓库第一处 `//go:build`）

| 文件 | 标签 | 内容 |
|---|---|---|
| `policy.go` | 无 | `Policy` / `Tier` / `HelperArg` / `SpecEnv`、缺省路径表、`DefaultPolicy`、`Normalize`、`PolicyForWorkspace`、`PolicyForPTC` |
| `wrap.go` | 无 | `Wrap`、env 白名单清洗 `scrubEnv`、`Probe` 缓存、`setProbeForTest` |
| `seatbelt.go` | `darwin` | `compileSBPL`、`escapeSBPL`、`wrapPlatform`、`platformProbe`、`RunHelper`（stub） |
| `linux_mock.go` | `linux` | 三者均为 mock：`platformProbe` 恒 `TierNone`、`wrapPlatform` 返回 error、`RunHelper` 返回 125 |

`HelperArg` / `SpecEnv` 放 `policy.go` 是为了让 `main.go` 的 `__sandbox_exec` 接缝跨平台可编译。

## 硬约束

1. **fail-closed**：探针非 `TierOS`、`Normalize` 失败、`compileSBPL` 失败一律返回 error。
   唯一降级闸门是 `[tools.sandbox] min_tier = "none"`（配置侧 `SetGlobalSandbox` 已 `slog.Warn`）。
2. **`Wrap` 只碰 `Path`/`Args`/`Env`**：`Setpgid`、`Cancel`、`WaitDelay`、`Dir`、`Stdout/Stderr`
   一个字不动 —— 那些由 `TestExecuteRunBash_ReturnedCallSurvivesLaterCancel` 等既有闸门钉住。
3. **env 清洗独立于 `enabled`**：关沙箱不等于要把 API key 递给 `bash -c`；恢复旧行为必须在
   `env_passthrough` 里显式列名字（白名单，不是黑名单）。
4. **SBPL 顺序即语义**：`Deny` 的 `(deny file-write* …)` 必须最后（last-match-wins），
   否则工作区里恰好存在的 `.ssh` / `.yagent` 子目录会被 `(allow file-write* <workspace>)` 放行。
   闸门：`TestSeatbeltProfileGolden` / `TestSeatbeltProfileDenyLastMatchWins`。
5. **`Network=false` 时 profile 里连 `network-` 字样都不出现**：闸门
   `TestSeatbeltProfileNetworkAbsentByDefault` 是纯字面量断言，注释里写 `network-` 也会让它失败。
6. **交集校验只做精确相等**：`FSRead ∩ Deny` / `FSWrite ∩ Deny` 同一路径才报错；父/子包含合法 ——
   PTC 的 `FSRead` 含 `~/.yagent/bin` 而 `Deny` 含 `~/.yagent`（读要放、写不能放）。
7. **路径转义**：`escapeSBPL` 拒绝控制字符（含换行）而不是转义 —— 那是输入被污染的信号。
8. **探针用真实 profile**：空 `(allow default)` 探不出窄 profile 回归。已知失败档位：
   `exit 71`（嵌套沙箱）与 `exit 134`（SIGABRT，窄 deny-default 精确路径策略被拒）。
   Go 的 `ExitCode()` 对被信号终止的进程返回 `-1`，所以 `exitCodeOf` 自己换算 `128+signum`
   （否则最典型的 134 会被误报成"启动失败"）。

## 测试注意点

- **全局状态**：`config.SetGlobalSandbox` 与探针缓存都是进程级，本包测试**一律不 `t.Parallel`**；
  配置写入统一走 `wrap_test.go` 的 `setSandboxConfigForTest`（`t.Cleanup` 还原缺省）。
- **探针注入**：`setProbeForTest(fn) (restore func())`（未导出，`wrap.go:60`）重置 `sync.Once` 与缓存，
  用例里 `defer restore()`。生产代码没有替换探针的理由。
- **平台相关断言的位置**：`/usr/bin/sandbox-exec` 的 argv 改写断言只在 darwin 成立，放
  `seatbelt_test.go`（`//go:build darwin`），不要放进无标签的 `wrap_test.go`。
- **golden 用不存在的绝对路径**：否则 `EvalSymlinks` 会把 `/tmp` 变成 `/private/tmp`，
  期望值随环境漂移。
- `TestPlatformProbeIsWellFormed` 允许探针返回 `TierNone`：探针失败是被支持的运行状态，
  钉的是"Tier 合法 + TierNone 必有 Reason"，不是"本机必须可用"。

## 已知环境事实（2026-12-31 实测）

- 本机 macOS 26.4.1（Darwin 25.4.0 arm64）上，`(deny default)` + 任何精确路径规则
  （`subpath` 或 `literal`）都会让 `sandbox-exec` 以 SIGABRT（134）退出；只有 `(allow file-read*)`
  这种不带路径过滤的 profile 能跑。因此本机探针返回 `TierNone`（窄 profile 回归），
  `wrap` 一律 fail-closed —— 这是设计预期行为，不是实现缺陷。行为级冒烟需要一台没有该回归的机器。
