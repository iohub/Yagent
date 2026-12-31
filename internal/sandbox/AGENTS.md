# internal/sandbox

把一份与机制无关的权限意图（`Policy`）编译成 OS 级沙箱前缀。设计稿：
`docs/sandbox-implementation-design.md`（§2 总览 / §3 Policy / §4 Seatbelt / §6 语义对齐 / §10 硬约束）。

> **本机适配（用户已决策，2026-12-31）**：darwin 模板与设计稿 §4 的"过滤式读白名单"不同 ——
> 读改成 **deny-list 根目录隔离 + `FSRead` re-allow**（写 / 网络 / `Deny` 仍是严格白名单）。
> 判据是实测事实而不是口味，见文末「已知环境事实」。

## 边界（不负责什么）

- **不做应用层审查**：`WorkspaceGuard` 弹窗 / YOLO 仍在 `internal/tools`，YOLO 只免弹窗、不解沙箱（§8）。
- **不 spawn 任何工具进程**：`Wrap` 只在调用方 `cmd.Start()` 之前改 `cmd.Path/Args/Env`。
  两个调用点已接线：`internal/tools/system_operations.go` 的前后台 `bash`（:63 / :108）与
  `internal/ptc/proc.go` 的 `startSession`（:247）；两边都先问 `Engaged()`（wrap.go:82）再装策略
  （关沙箱时写坏的显式路径不该让命令不可用）。`main.go:149` 是 Linux helper 的 `__sandbox_exec` 接缝。
  闸门：`TestRunBashSandbox*`（internal/tools）、`TestPTCSandbox*`（internal/ptc）。
- **不读 `[tools.sandbox]` 的 TOML**：只有 `PolicyForWorkspace/PolicyForPTC/Wrap` 读
  `config.GlobalSandbox()`；`DefaultPolicy` 是纯函数（探针刻意不用用户配置）。

## 文件与平台标签（仓库第一处 `//go:build`）

| 文件 | 标签 | 内容 |
|---|---|---|
| `policy.go` | 无 | `Policy` / `Tier` / `HelperArg` / `SpecEnv`、缺省路径表、`DefaultPolicy`、`Normalize`、`PolicyForWorkspace`、`PolicyForPTC` |
| `wrap.go` | 无 | `Wrap`、`Engaged`（enabled && min_tier!=none，两个调用点的预判）、env 白名单清洗 `scrubEnv`、`Probe` 缓存、`setProbeForTest` |
| `seatbelt.go` | `darwin` | `compileSBPL`、`deniedReadRoots`、`escapeSBPL`、`wrapPlatform`、`platformProbe`、`RunHelper`（stub） |
| `linux_mock.go` | `linux` | 三者均为 mock：`platformProbe` 恒 `TierNone`、`wrapPlatform` 返回 error、`RunHelper` 返回 125 |

`HelperArg` / `SpecEnv` 放 `policy.go` 是为了让 `main.go` 的 `__sandbox_exec` 接缝跨平台可编译。

## 硬约束

1. **fail-closed**：探针非 `TierOS`、`Normalize` 失败、`compileSBPL` 失败一律返回 error。
   唯一降级闸门是 `[tools.sandbox] min_tier = "none"`（配置侧 `SetGlobalSandbox` 已 `slog.Warn`）。
2. **`Wrap` 只碰 `Path`/`Args`/`Env`**：`Setpgid`、`Cancel`、`WaitDelay`、`Dir`、`Stdout/Stderr`
   一个字不动 —— 那些由 `TestExecuteRunBash_ReturnedCallSurvivesLaterCancel` 等既有闸门钉住。
3. **env 清洗独立于 `enabled`**：关沙箱不等于要把 API key 递给 `bash -c`；恢复旧行为必须在
   `env_passthrough` 里显式列名字（白名单，不是黑名单）。
4. **SBPL 顺序即语义**（四段顺序都不能换；闸门 `TestSeatbeltProfileGolden` /
   `TestSeatbeltProfileDenyLastMatchWins` / `TestSeatbeltProfileReadIsolationStructure`）：
   - 读：**未过滤**的 `(allow file-read*)` 最前 → `(deny file-read* (subpath <deniedReadRoots>))` →
     `(allow file-read* (subpath <FSRead>) + 四个 /dev 字面量)` re-allow。未过滤那条排最前是
     本机适配的硬要求（见文末环境事实）；deny 根必须排在 re-allow 之前，靠 last-match-wins 才
     能把 workspace / 工具链缓存 / `~/.gitconfig` 从被 deny 的根里放回来。
   - 写：blanket `(deny file-write*)` → `(allow file-write* <FSWrite> + 四个 /dev 字面量)`。
     `/dev` 字面量一直带着（read-only 画像下 `FSWrite` 为空时也要），否则 `> /dev/null` 全挂。
   - 网络：只有 `Network=true` 才出现（约束 5）。
   - 末尾 `(deny file-write* <Deny>)` 必须最后（last-match-wins），否则工作区里恰好存在的
     `.ssh` / `.yagent` 子目录会被 `(allow file-write* <workspace>)` 放行。
   - **刻意没有末尾 `(deny file-read* …)`**：PTC 的 `FSRead` 含 `~/.yagent/bin` 而 `Deny` 含
     `~/.yagent`，末尾读 deny 会把它盖掉；读隔离已由 deny 根承担。
5. **`Network=false` 时 profile 里连 `network-` 字样都不出现**：闸门
   `TestSeatbeltProfileNetworkAbsentByDefault` 是纯字面量断言，注释里写 `network-` 也会让它失败。
6. **交集校验只做精确相等**：`FSRead ∩ Deny` / `FSWrite ∩ Deny` 同一路径才报错；父/子包含合法 ——
   PTC 的 `FSRead` 含 `~/.yagent/bin` 而 `Deny` 含 `~/.yagent`（读要放、写不能放）。
7. **路径转义**：`escapeSBPL` 拒绝控制字符（含换行）而不是转义 —— 那是输入被污染的信号。
8. **探针用真实 profile**：空 `(allow default)` 探不出回归。已知失败档位：`exit 71`（嵌套沙箱）
   与 `exit 134`（SIGABRT）。Go 的 `ExitCode()` 对被信号终止的进程返回 `-1`，所以 `exitCodeOf`
   自己换算 `128+signum`（否则最典型的 134 会被误报成"启动失败"）。
9. **读保护来自 `deniedReadRoots`，不再是"不在 FSRead 里"**：读被全域放行后，`~/.ssh` /
   `~/.yagent/config` 之类的读保护全靠 `/Users`、`/private/var` 这些 deny 根（`seatbelt.go:74`），
   少一项就是真漏 —— 闸门 `TestDeniedReadRootsTable` 钉表内容、`TestSeatbeltProfileEnforcesPolicy`
   钉行为。表是 `var` 只为 golden 能把系统路径换成假路径（`setDeniedReadRootsForTest`，否则
   `EvalSymlinks` 把 `/home` 解析成 `/System/Volumes/Data/home`，期望值随环境漂移）；生产代码不得改写它。
10. **golden 不钉系统路径**：真表是系统绝对路径，经过 `EvalSymlinks` 会随机器漂；金样只钉模板结构
    （假路径），真表由 `TestDeniedReadRootsTable` 钉。

## 测试注意点

- **全局状态**：`config.SetGlobalSandbox` 与探针缓存都是进程级，本包测试**一律不 `t.Parallel`**；
  配置写入统一走 `wrap_test.go` 的 `setSandboxConfigForTest`（`t.Cleanup` 还原缺省）。
- **探针注入**：`setProbeForTest(fn) (restore func())`（未导出，`wrap.go:60`）重置 `sync.Once` 与缓存，
  用例里 `defer restore()`。生产代码没有替换探针的理由。
- **平台相关断言的位置**：`/usr/bin/sandbox-exec` 的 argv 改写断言只在 darwin 成立，放
  `seatbelt_test.go`（`//go:build darwin`），不要放进无标签的 `wrap_test.go`。
- **golden 用不存在的绝对路径**：否则 `EvalSymlinks` 会把 `/tmp` 变成 `/private/tmp`，
  期望值随环境漂移。`deniedReadRoots` 同理，金样用例里用 `setDeniedReadRootsForTest` 换假路径。
- `TestPlatformProbeIsWellFormed` 允许探针返回 `TierNone`（钉的是"Tier 合法 + TierNone 必有 Reason"）；
  **本机当前必须 `TierOS`** 这件事由 `TestDarwinProbeReturnsOSTier` 单独钉，且不跳过。
- **行为闸门 `TestSeatbeltProfileEnforcesPolicy`**：`DefaultPolicy(t.TempDir())` → `Normalize` →
  `compileSBPL` 真跑 `/usr/bin/sandbox-exec -p <profile> /bin/sh -c …`，断言写 workspace 成功、
  写/读 `$HOME` 探针文件失败、读系统文件与 workspace 文件成功。`$HOME` 探针文件用唯一名
  （pid+纳秒）并在 `t.Cleanup` 里 `os.Remove`。它依赖本机 `sandbox-exec` 可用；134 回归时
  这里会连同 `TestDarwinProbeReturnsOSTier` 一起红。

## 已知环境事实（2026-12-31 实测）

- 本机 macOS 26.4.1（Darwin 25.4.0 arm64）上，`(deny default)` + **任何过滤式规则**
  （`subpath` 或 `literal` 的 allow，哪怕只有 `(allow file-read* (subpath "/usr"))` 一条）都会让
  `sandbox-exec` 以 SIGABRT（exit 134，无 stderr）退出。设计稿 §4 的"过滤式读白名单"因此在本机
  确定性不可用。
- 实测可行的等价配方（本包现在就是它，全部 exit 0 且语义生效）：`(deny default)` 之上
  `(allow process-exec)` + `(allow process-fork)`（fork 在 deny default 下默认被拒，缺它 shell 类
  负载 exit 128）+ **未过滤** `(allow file-read*)` → 过滤式 `(deny file-read* (subpath …))` →
  过滤式 `(allow file-read* (subpath …))` re-allow；写是 blanket `(deny file-write*)` + 白名单
  allow（含 `/dev` 字面量）。未过滤的 `(allow file-read*)` 一旦缺席就退回 134。
- 因此本机探针返回 `TierOS`，`wrap` 正常生效；`min_tier = "none"` 的降级闸门与 134/71 的文案
  分支保留着 —— macOS 更新仍可能再次收紧。
