//go:build linux

// Linux 后端当前只有 mock：macOS 优先落地（Phase 1），Landlock 是 Phase 2。
//
// 保留 mock 而不是不建这些符号，是为了让 `GOOS=linux go build` 通过、让 main.go 的
// __sandbox_exec 接缝与 wrap.go 的平台分派能跨平台编译（HelperArg / SpecEnv 两个常量
// 在 policy.go，所以 main.go 在 darwin 上也能引用它们）。
//
// Phase 2 要按 docs/sandbox-implementation-design.md §5 在这里补上真实实现：
//   - 父进程侧把 cmd.Path/Args 改写成 <os.Executable()> __sandbox_exec <原 argv>，
//     并把序列化后的 Spec 放进 YAGENT_SANDBOX_SPEC；
//   - RunHelper 解 spec → runtime.LockOSThread()（永不解锁）→ 查 ABI（≥4，查 ABI
//     不查内核版本号）→ 建 ruleset fd（禁 BestEffort：它会静默降级成 no-op）→
//     Prctl(PR_SET_NO_NEW_PRIVS) → 只作用于当前线程的 restrictSelf → syscall.Exec。
//
// 在那之前 Linux 上一律 fail-closed：探针报 TierNone，Wrap 返回带 [tools.sandbox]
// 提示的 error，用户必须显式 min_tier = "none" 才能跑 run_bash / PTC。
package sandbox

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
)

// platformProbe 在 Linux 上恒为 TierNone：mock 阶段没有任何 OS 级边界可言，
// 谎报 TierOS 会比不可用更危险 —— 那会让 fail-closed 的闸门失效。
func platformProbe() ProbeResult {
	return ProbeResult{Tier: TierNone, Reason: "linux sandbox 尚未实现（mock）：Landlock helper 属 Phase 2"}
}

// wrapPlatform 不该被调到（Wrap 在探针那里就 fail-closed 了），但同包测试可以注入
// TierOS 探针 —— 所以这里仍要返回 error 而不是假装成功。
func wrapPlatform(cmd *exec.Cmd, pol Policy) error {
	return errors.New("sandbox unavailable: linux sandbox 尚未实现（mock）；可用 [tools.sandbox] min_tier = \"none\" 显式降级后重试")
}

// RunHelper 是 Linux 上 __sandbox_exec 的入口占位：Phase 2 才在这里施加 Landlock 并
// syscall.Exec。返回 125 的约定与设计 §5 的 reportAndExit(125, …) 一致。
func RunHelper(argv []string) int {
	fmt.Fprintln(os.Stderr, "yagent-sandbox: __sandbox_exec 在 Linux 上是 mock（Phase 2 才实现 Landlock）")
	return 125
}
