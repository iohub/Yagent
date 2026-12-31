在 Go agent 中同时支持 macOS Seatbelt 和 Linux Landlock，核心挑战不在于分别调用两个 API，而在于**在一个统一的“权限意图模型”下，把同一份声明映射到两套语义不完全对等的内核机制上，并诚实地处理无法对等的部分**。Seatbelt 和 Landlock 的能力边界并不对称，强行追求“字节级等价”会导致要么在 Linux 上过度授权，要么在 macOS 上功能残缺。

---

## 一、跨平台抽象的核心：Tier 模型与 fail-closed

直接试图让两个平台“做同样的事”是错误的方向。正确的做法是定义一个**与机制无关的权限意图（Profile）**，然后让每个平台后端报告它**实际能达到的隔离强度（Tier）**，由调用方决定是否接受。

`greatliontech/sandbox` 的 Tier 模型是这一思路的清晰范例：它把隔离强度分为 **Strong（内核强制命名空间）→ OS（OS 策略边界，Landlock/Seatbelt）→ Minimal（仅资源限制）→ None**，并允许调用方通过 `MinTier` 声明最低可接受强度。如果你要求 Strong 而 Linux 主机不支持 user namespaces，库会**拒绝运行**，而不是静默降级到 Landlock 的 OS 边界。

`looprig/sandbox` 则采用类似的哲学：Linux 上若无法满足 target-scoped 网络授权，会 **fail closed**（直接失败），而不是放行更宽的网络权限。

对于 Python + pip agent，合理的策略通常是：

- **macOS**：接受 Seatbelt（OS tier），因为这是 macOS 上唯一无需内核扩展/虚拟化的用户态沙箱原语。
- **Linux**：如果内核支持 Landlock ABI ≥ V4（Linux 6.7+），接受 Landlock + seccomp 的组合（OS tier）；如果内核过老，则应 fail closed 或要求 bubblewrap/namespaces 作为 fallback。

---

## 二、Landlock 的关键约束与 Go 实现

### 1. 官方库：`go-landlock`

Landlock 作者维护的 `github.com/landlock-lsm/go-landlock/landlock` 是首选库，官方明确推荐 Go 用户使用它而不是直接调 syscall。典型用法：

```go
err := landlock.V11.BestEffort().RestrictPaths(
    landlock.RODirs("/usr", "/bin"),
    landlock.RWDirs("/tmp", workspace),
)
```

但 `BestEffort()` 在安全场景下需要谨慎：**它会在老内核上静默降级**，例如 ABI v1/v2 上 write mask 中的 truncate 位会被丢弃。对于 agent 沙箱，更安全的做法是**显式检查 ABI 版本并在不满足时失败**，而不是 `BestEffort`。

### 2. 线程级限制：Landlock 只作用于调用线程及其子线程

在 ABI v8 之前，Landlock 策略**只对调用 `landlock_restrict_self()` 的那个线程及其子线程生效**，不会自动覆盖进程中的兄弟线程。Go 运行时天然是多线程的，goroutine 会在 OS 线程之间迁移，这意味着：

- **如果只在一个 goroutine 中调用 `RestrictPaths`，其他 goroutine 可能仍在未受限的线程上运行**，沙箱实际无效。
- ABI v8 引入了 `LANDLOCK_RESTRICT_SELF_TSYNC` 标志，可以原子地将策略应用到进程的所有线程，但在老内核上该标志会被静默丢弃，**兄弟线程和父线程仍然不受限**。

`go-landlock` 的 `Config.Restrict` 会处理这一复杂性（它会在 Go 运行时层面做必要的同步），但 `NewRulesetFD` 的文档明确提醒：如果你要手动管理，**必须在整个相关操作期间持有 `runtime.LockOSThread()`，且之后永远不能解锁该线程**，以确保受限线程被 Go 运行时终止而不是复用于其他 goroutine。

**对 agent 的实践含义**：如果你使用 `go-landlock` 的 `RestrictPaths` 来**原地沙箱化 agent 自身**，要理解它依赖库对 Go 运行时线程模型的内部处理；更可控的模式是**re-exec 一个子进程**，让子进程在启动后立即调用 `RestrictPaths`，此时它只有一个主线程，Landlock 语义最干净。这与 macOS 上 `sandbox-exec` re-exec 的模式天然对齐。

### 3. 网络限制：Landlock 的 TCP 限制不完整

Landlock ABI V4+ 支持按端口限制 TCP `bind` 和 `connect`，但有两个重要 caveat：

- **只限制 “classic” TCP socket，不限制 Multipath TCP（MPTCP）**。而 **Go 1.24 起 `net.Listen` 默认使用 MPTCP**，因此 **Go 程序自己发起的 MPTCP 监听/连接无法被 Landlock 的端口规则限制**。
- Landlock 网络支持“仍然不完整”，官方建议**配合额外的沙箱机制**（如 seccomp）使用。

这意味着：**不要指望 Landlock 单独实现“只允许 pypi.org:443”的网络策略**。和 macOS 上一样，最可靠的方案是 **loopback-only + 本地代理**：Landlock 允许 `connect` 到 localhost 的代理端口，代理负责域名 allowlist。`sandboxec` 的网络 API 正是这种语义——`WithNetworkRule(8080, NETWORK_BIND_TCP)` 和 `WithNetworkRule(53, NETWORK_CONNECT_TCP)` 按端口放行，默认 deny。

### 4. 多 goroutine 与 `RestrictPaths` 的时机

`go-landlock` 文档明确指出：**在启动初始化工作完成后**调用 `RestrictPaths`，此后所有 goroutine 只能以预先指定的方式访问文件。对 Python + pip agent，这意味着：

1. Agent 启动，完成环境准备（解析 Python prefix、创建工作区、启动代理）。
2. **在 exec Python 子进程之前**，对 agent 进程施加 Landlock，或让 Python 子进程在 re-exec 后自我施加。
3. 此后 pip 安装、Python 运行全部在 Landlock 域内。

---

## 三、Seatbelt 与 Landlock 的语义对齐表

这是跨平台设计中最需要仔细处理的部分。

| 能力 | macOS Seatbelt | Linux Landlock | 对齐策略 |
|---|---|---|---|
| **文件读** | `(deny file-read*)` + allow-list | ABI V1+ 支持读权限限制 | 直接映射；但 Landlock 只能限制已存在的路径句柄，**不能限制路径解析（如 `..` 逃逸）**，需配合 `seccomp` 或 `RESOLVE_BENEATH` 类机制 |
| **文件写** | `(deny file-write*)` | ABI V1+ 支持写权限限制 | 直接映射 |
| **文件执行** | `(deny process-exec)` + `(allow process-exec (literal ...))` | ABI V1+ 支持 `LANDLOCK_ACCESS_FS_EXECUTE` | 直接映射，但 Seatbelt 可精确到单个二进制，Landlock 是对 inode 的 execute 权限 |
| **TCP bind/connect** | 支持按 local/remote 地址端口限制 | ABI V4+ 按端口限制，**MPTCP 不受限，Go 1.24+ 默认 MPTCP** | macOS 更精确；Linux 需额外 seccomp 或代理兜底 |
| **UDP / raw socket** | Seatbelt `network*` 覆盖 | **Landlock 不限制 UDP 和 raw socket** | Linux 必须依赖 seccomp 或网络命名空间 |
| **Unix domain socket** | `network-outbound (local unix-socket ...)` | Landlock 不支持按路径限制 UDS | Linux 需 seccomp 或 mount namespace |
| **Mach lookup / XPC** | `(allow mach-lookup (global-name ...))` | 不适用 | 平台特有，无需对齐 |
| **进程信号** | `(allow signal (target self))` | Landlock 不限制 signal | Linux 需 seccomp 限制 `kill`/`tgkill` |
| **mount / pivot_root** | Seatbelt `file-mount` deny | Landlock **固有禁止**文件系统拓扑修改 | Landlock 天然更强 |
| **未受限操作** | `(deny default)` 覆盖所有未 allow 操作 | **Landlock 是白名单范式，但只覆盖它 “handled” 的 access rights**；未处理的权限（如 UDP、部分 ioctl）默认允许 | **这是最大的语义差异**：Seatbelt 是默认拒绝一切，Landlock 是默认允许未被它 cover 的类别 |

**最关键的对齐结论**：在 Linux 上，**Landlock 单独使用不足以构建与 macOS Seatbelt 等价的“默认拒绝”沙箱**。Seatbelt 的 `(deny default)` 会拒绝所有未显式允许的操作；Landlock 只限制它声明处理的那组 access rights，**UDP、raw socket、Unix socket、部分 ioctl、信号等默认仍然开放**。因此 Linux 后端必须采用 **Landlock（文件 + 部分网络）+ seccomp（系统调用 allowlist）** 的组合，才能接近 Seatbelt 的安全边界。`looprig/sandbox` 的 Linux 后端正是 **namespaces + Landlock + seccomp + nftables** 的分层阶梯。

---

## 四、ABI 版本与兼容性

Landlock 的 ABI 版本与内核版本绑定，且新功能通过新 ABI 引入。Go agent 必须在运行时**探测 ABI 版本**并据此决定策略：

| ABI | 内核 | 新增能力 | 对 agent 的意义 |
|---|---|---|---|
| V1 | 5.13+ | 基础文件系统限制 | 最低可用门槛；只有文件读/写/执行 |
| V2 | 5.19+ | `LANDLOCK_ACCESS_FS_REFER`（跨目录 rename/link） | 影响 venv 内文件移动类操作 |
| V3 | 6.2+ | `LANDLOCK_ACCESS_FS_TRUNCATE` | pip 写文件可能触发 truncate，老内核对 truncate 的写限制会**静默丢弃** |
| V4 | 6.7+ | TCP bind/connect 按端口限制 | 网络端口级策略的最低门槛 |
| V7 | 6.10+? | `EnableLoggingForSubprocesses`（exec 后记录拒绝） | 调试沙箱拒绝事件时需要 |
| V8 | 7.0+ | `all_threads` / `TSYNC` 原子线程级限制 | 多线程 Go 进程原地沙箱化的关键 |

`go-landlock` 的 `landlock.V11` 等常量对应“要求至少该 ABI”，`BestEffort()` 则在老内核上降级。对于 agent 沙箱，**建议策略**：

- **硬性最低要求 ABI V4**（Linux 6.7+），因为低于 V4 无法做端口级网络限制，与 Seatbelt 的差距过大。
- 在 V4–V7 上，**使用 `go-landlock` 的显式版本调用而非 `BestEffort`**，并在启动时通过 `landlock.ABIVersion()`（或直接读 `/sys`）确认版本；不满足则 fail closed。
- 如果必须支持老内核（如 RHEL 9 系列），则退回到 **bubblewrap** 作为 Linux 后端——它不依赖 Landlock，用 user namespace + mount namespace 提供隔离，但需要 `bwrap` 二进制存在且 user namespaces 启用。

---

## 五、Go 运行时与子进程的特殊考量

### 1. Go 自身作为被沙箱对象：MPTCP 陷阱

如前所述，**Go 1.24+ 的 `net.Listen` 默认使用 MPTCP，Landlock 无法限制**。如果你的 agent 在 Linux 上**被 Landlock 沙箱化后**还要自己发起网络监听（而不仅仅是 exec Python），必须显式禁用 MPTCP 或依赖 seccomp 拦截 `socket(AF_INET, SOCK_STREAM, IPPROTO_MPTCP)`。对于 Python + pip agent，如果网络完全交给本地代理、agent 自身只连 localhost，这个陷阱的影响较小，但仍需知晓。

### 2. re-exec 模式在 Linux 上同样适用

macOS 上用 `sandbox-exec` re-exec 让子进程在 `main()` 之前进入沙箱。Linux 上可以设计对称的模式：

- **父 agent（未沙箱）** 通过 `exec.Command(self, ...)` 启动子进程，环境变量标记 `_SANDBOXED=1`。
- **子进程** 在 `main()` 早期检测到标记后，立即调用 `landlock` 施加策略，然后执行 Python/pip 逻辑。
- 子进程在施加 Landlock 前只有主 goroutine 启动，线程模型最干净，**完全回避了 ABI v8 之前的多线程 TSYNC 问题**。

这与 `sandboxec` 的模式一致：它“restricts the current process and all goroutines, then runs commands using `exec.Cmd`”，并要求 `CGO_ENABLED=0`。

### 3. `no_new_privs` 与权限

Landlock 的强制执行要求 `no_new_privs` 属性或 `CAP_SYS_ADMIN`。`go-landlock` 的 `RestrictPaths` 会处理这一点，但如果你手动使用 `NewRulesetFD` + `syscall.Exec`，需要自己调用 `prctl(PR_SET_NO_NEW_PRIVS)`。对于非特权 agent，`no_new_privs` 是标准路径。

---

## 六、现成的跨平台库：选型建议

有多个库已经处理了部分对齐问题，但成熟度不同：

**`sandboxec`（`go.dw1.io/x/exp/sandboxec`）** 是目前 API 最直接贴合需求的：`os/exec`-like API，同时支持 Linux Landlock 和 macOS Seatbelt，且**在 Darwin 上通过 `sandbox_init` 而非 `sandbox-exec`**，在 Linux 上限制所有 goroutine。它的网络 API 在两端都是 deny-by-default + 端口规则。局限：Darwin 不支持 `WithABI`、`WithIgnoreIfMissing`、`WithRestrictScoped`，且仍是 `x/exp`。

**`hollis-labs/go-sandbox`** 的 `Profile`/`Apply` API 在 macOS 上生成 SBPL，在 Linux 上走 bubblewrap。它**在 Linux 上不直接用 Landlock**，而是用 bwrap 提供更强的命名空间隔离，适合愿意依赖 `bwrap` 二进制的场景。

**`looprig/sandbox`** 是更完整的方案：显式 `Profile` + `Access` 枚举 + 每平台后端（Seatbelt / namespaces+Landlock+seccomp / Windows），且贯彻 fail-closed。但 Linux 端目前**不强制 target-scoped 网络访问**，会 fail closed 而不是放宽。

**`greatliontech/sandbox`** 的 Tier 模型在概念上最严谨，Linux 后端优先尝试 namespaces（Strong），不可用时降级到 Landlock（OS）。适合“有 Strong 就用 Strong，没有则明确告知”的场景。

**如果从零构建**，更可控的组合是：

- **macOS**：沿用你已有的 `sandbox-exec` re-exec 模式（`mkke/seatbelt` 或 `go-sandbox`）。
- **Linux**：`go-landlock` 显式 ABI 检查 + `seccomp`（用 `libseccomp-golang` 或手写 BPF）限制 UDP/raw socket/signal/UDS，网络走 loopback 代理。
- **统一接口**：定义一个与机制无关的 `Policy` 结构体，各平台后端将其编译为 SBPL 或 Landlock ruleset + seccomp filter；后端在启动时报告 `Tier` 和 `ABI`，调用方根据 `MinTier` 决定是否继续。

---

## 七、架构建议：一份 Policy，两个编译器

```go
type Policy struct {
    FSRead    []string  // 只读路径（含 Python prefix、系统目录）
    FSWrite   []string  // 可写路径（workspace、venv site-packages、私有缓存）
    FSExec    []string  // 可执行二进制
    NetAllow  []NetRule // 端口级或走代理
    DenyPaths []string  // ~/.ssh 等（Seatbelt 上作为 deny 规则末尾，Landlock 上不加入 allow 集即可）
}
```

- **macOS 后端**：`Policy` → SBPL 字符串（`(deny default)` + allow-list + 末尾 deny 敏感路径），通过 `/usr/bin/sandbox-exec` re-exec。
- **Linux 后端**：`Policy` → `landlock` ruleset（显式 ABI V4+，不用 `BestEffort`） + `seccomp` allowlist（限制 UDP/raw/signal/UDS）。**`DenyPaths` 在 Landlock 上不需要显式 deny**——因为 Landlock 是白名单范式，不加入 allow 集的路径天然不可访问（除了解析逃逸类问题需额外处理）。
- **启动时探测**：Linux 侧调用 ABI 探测，低于 V4 则报告 `Tier=Unavailable`；调用方若 `MinTier` 高于此值，**拒绝运行**而非静默降级。

这样，macOS 和 Linux 共享同一份权限意图，但各自在自身语义边界内实现最强的隔离，并把无法对等的差距（UDP、MPTCP、UDS）通过 seccomp 或代理在 Linux 侧补齐，而不是假装它们不存在。