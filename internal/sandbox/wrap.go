// Wrap 是 internal/tools 与 internal/ptc 唯一需要调用的入口：在 cmd.Start() 之前
// 清洗环境变量、按配置决定是否包裹 OS 沙箱，并把进程重写交给平台实现。
//
// 不挂构建标签：后端经同包符号分派（probe.go 的 platformProbe / wrapPlatform），
// 平台差异全部收在 seatbelt.go（darwin）与 linux_mock.go（linux）里。
package sandbox

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"

	"yagent/internal/config"
)

// ProbeResult 是一次能力探针的结果。Reason 只在 Tier != TierOS 时有意义，
// 且必须能让人知道去哪儿改配置（§10 第 10 条）。
type ProbeResult struct {
	Tier   Tier
	Reason string
}

var (
	// probeMu 只保护测试注入（setProbeForTest）的写入，不在探针热路径上。
	probeMu     sync.Mutex
	probeOnce   sync.Once
	probeCached atomic.Value       // 始终存 ProbeResult
	probeFn     func() ProbeResult = platformProbe
)

// Probe 返回进程内的探针结果（sync.Once 缓存）。
//
// 每条 run_bash 都 fork 一次 sandbox-exec 探一次虽然只几毫秒，但没有必要；
// 缓存口径与 SetGlobalPTC 的"启动时初始化"一致：配置改了要重启才重探。
func Probe() ProbeResult {
	probeOnce.Do(func() {
		probeMu.Lock()
		fn := probeFn
		probeMu.Unlock()
		if fn == nil {
			fn = platformProbe
		}
		probeCached.Store(fn())
	})
	if v, ok := probeCached.Load().(ProbeResult); ok {
		return v
	}
	// 走不到：Do 里必然 Store 过一次。留着是为了不 panic。
	return ProbeResult{Tier: TierNone, Reason: "探针未初始化"}
}

// setProbeForTest 替换进程级探针并清掉缓存，返回还原函数。
//
// 同包测试需要能构造"探针失败 / 探针通过"两种世界而不真的依赖本机内核能力；
// 不导出到包外 —— 生产代码没有理由替换探针。
func setProbeForTest(fn func() ProbeResult) func() {
	probeMu.Lock()
	prev := probeFn
	probeFn = fn
	probeOnce = sync.Once{}
	probeCached = atomic.Value{}
	probeMu.Unlock()

	return func() {
		probeMu.Lock()
		probeFn = prev
		probeOnce = sync.Once{}
		probeCached = atomic.Value{}
		probeMu.Unlock()
	}
}

// Engaged 报告沙箱是否真的会包裹进程：enabled 且 min_tier != "none"（两个早退闸门的合取）。
//
// 两个 spawn 点（run_bash 与 PTC 的 startSession）先问它再装策略：关掉沙箱时
// [tools.sandbox] 里写坏的显式路径（拼错、目录已删）不该让命令整个不可用。
// 刻意不看探针 —— 探针失败要由 Wrap 报 fail-closed 的错，不是静默不包装。
func Engaged() bool {
	g := config.GlobalSandbox()
	return g.Enabled && g.MinTier != config.SandboxMinTierNone
}

// Wrap 在 cmd.Start() 之前调用：清洗 env，然后在配置要求时把 cmd 包上 OS 沙箱前缀。
//
// 契约（§2 "Wrap 契约"）：
//   - 只重写 cmd.Path / cmd.Args / cmd.Env；Setpgid、Cancel、WaitDelay、Dir、
//     Stdout/Stderr 一个字不动（进程组语义靠"前缀进程"保持不变）；
//   - env 清洗独立于 enabled —— 关沙箱不等于要把 API key 递给 bash -c；
//   - 不幂等：两个 spawn 点各调一次，不要对同一个 cmd 调两次（会套两层前缀）。
//
// 返回 error 时 cmd 的 Path/Args 未被改写（只有 Env 已清洗），调用方应直接放弃执行。
func Wrap(cmd *exec.Cmd, pol Policy) error {
	if cmd == nil {
		return errors.New("sandbox: Wrap 收到 nil *exec.Cmd")
	}
	g := config.GlobalSandbox()

	// 先清洗再看开关：环境泄漏与 OS 边界是两件事（§7.2）。
	cmd.Env = scrubEnv(cmd.Env, g.EnvPassthrough)

	// enabled=false 与 min_tier="none" 是同一件事：不包进程。配置侧 SetGlobalSandbox
	// 已 slog.Warn 留痕，这里不再重复告警。
	if !Engaged() {
		return nil
	}

	if res := Probe(); res.Tier != TierOS {
		return fmt.Errorf("sandbox unavailable: %s；可用 [tools.sandbox] min_tier = \"none\" 显式降级后重试", probeReason(res))
	}
	if err := pol.Normalize(); err != nil {
		return fmt.Errorf("sandbox unavailable: %w（可用 [tools.sandbox] min_tier = \"none\" 显式降级后重试）", err)
	}
	return wrapPlatform(cmd, pol)
}

// probeReason 保证 error 文案里永远有内容 —— 空 Reason 会让用户只看到
// "sandbox unavailable: "。
func probeReason(res ProbeResult) string {
	if strings.TrimSpace(res.Reason) != "" {
		return res.Reason
	}
	return fmt.Sprintf("探针未给出原因（tier=%q）", res.Tier)
}

// keepEnvName 是缺省透传集：只有跑命令必需的定位与本地化变量。
//
// 判据是白名单而不是黑名单：`OPENAI_API_KEY` 之类的新名字每天都在增加，
// 黑名单永远慢一步 —— 先例是 PTC 的 minimalEnv()（internal/ptc/proc.go:259）。
func keepEnvName(name string) bool {
	switch name {
	case "PATH", "HOME", "LANG", "TERM", "TMPDIR":
		return true
	}
	return strings.HasPrefix(name, "LC_")
}

// scrubEnv 按白名单清洗子进程环境。
//
// base 为 nil 时以 os.Environ() 为基集（run_bash 从来不设 cmd.Env，于是继承了 yagent
// 全环境）；非 nil 时以 cmd.Env 为基集（PTC 已传了 minimalEnv()）。passthrough 里的
// 名字若不在保留集里，再从 os.Environ() 抄回一份。基集顺序保持不变。
func scrubEnv(base []string, passthrough []string) []string {
	if base == nil {
		base = os.Environ()
	}
	kept := make([]string, 0, len(base)+len(passthrough))
	seen := make(map[string]bool, len(base)+len(passthrough))
	for _, kv := range base {
		name, _, ok := strings.Cut(kv, "=")
		if !ok || name == "" || seen[name] || !keepEnvName(name) {
			continue
		}
		seen[name] = true
		kept = append(kept, kv)
	}
	for _, name := range passthrough {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] || keepEnvName(name) || strings.ContainsAny(name, "=\x00") {
			continue
		}
		val, ok := os.LookupEnv(name)
		if !ok {
			continue
		}
		seen[name] = true
		kept = append(kept, name+"="+val)
	}
	if len(kept) == 0 {
		return nil
	}
	return kept
}
