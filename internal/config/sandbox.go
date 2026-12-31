// 本文件维护 `[tools.sandbox]` 段的运行时配置（docs/sandbox-implementation-design.md §7.1）。
//
// 结构与 ptc.go 完全同构：启动时初始化 + 全局唯一事实源。理由也一样——两个消费点
// （internal/tools 的 run_bash spawn 与 internal/ptc 的 python spawn）都拿不到 *Config，
// ToolFunc 签名与 ptc 的调用参数表里都没有它的位置；逐层穿参只会让 toolspec.Deps 与
// 每个装配点多一个字段。唯一写入口是 SetGlobalSandbox，读入口是 GlobalSandbox。
//
// 取值约定（与 ptc.go 同一套坑 13/26）：
//   - Enabled 的零值是 false 而缺省是 true —— 只能靠 TOML 键的存在性区分"没写 → 缺省 true"
//     与"显式写 false → 关掉沙箱"，因此它是唯一需要 presence 的键（逃生门，§10 第 7 条）；
//   - Network 缺省 false，写 false 与不写同义，不需要 presence；
//   - Profile / MinTier 是枚举：认不出来的值回落到缺省并告警 —— 安全边界宁可保守，
//     也不能因为拼错一个词就悄悄换成更宽的策略。
package config

import (
	"log/slog"
	"strings"
	"sync"
)

const (
	// SandboxProfileWorkspaceWrite 是缺省画像：工作区与 tmp 可写，其余只读。
	SandboxProfileWorkspaceWrite = "workspace-write"
	// SandboxProfileReadOnly 下写白名单为空（工作区也写不了）。
	SandboxProfileReadOnly = "read-only"

	// SandboxMinTierOS 要求必须有 OS 级边界（探针不过即拒绝执行，fail-closed）。
	SandboxMinTierOS = "os"
	// SandboxMinTierNone 是唯一的降级闸门：探针不过也放行，且必须 slog 留痕。
	SandboxMinTierNone = "none"
)

// SandboxConfig 对应 [tools.sandbox]（docs/sandbox-implementation-design.md §7.1）。
type SandboxConfig struct {
	// Enabled 是沙箱总开关，缺省 true：默认就该有 OS 级边界，显式写 false 才关掉
	// （presence 语义见 SandboxPresence）。
	Enabled bool `toml:"enabled"`

	// Profile 是权限画像："workspace-write"（缺省）| "read-only"。
	Profile string `toml:"profile"`

	// Network 是网络能力开关，缺省 false —— 不授予任何网络（curl / 上传默认失败）。
	Network bool `toml:"network"`

	// MinTier 是可接受的最低隔离档位："os"（缺省）| "none"。
	MinTier string `toml:"min_tier"`

	// ExtraReadPaths 追加只读白名单；ExtraWritePaths 追加写白名单（缺省写集之外的）。
	ExtraReadPaths  []string `toml:"extra_read_paths"`
	ExtraWritePaths []string `toml:"extra_write_paths"`

	// DenyPaths 追加敏感路径：Seatbelt 侧显式 deny，Linux 侧参与交集硬校验。
	DenyPaths []string `toml:"deny_paths"`

	// EnvPassthrough 是缺省透传集之外额外允许带进子进程的环境变量名。
	EnvPassthrough []string `toml:"env_passthrough"`
}

// DefaultSandboxConfig 是 §7.1 的缺省值：四个切片都是 nil（"没写"与"写了空数组"同义，
// 归一化后统一成 nil，免得比较时变成两个答案）。
func DefaultSandboxConfig() SandboxConfig {
	return SandboxConfig{
		Enabled: true,
		Profile: SandboxProfileWorkspaceWrite,
		Network: false,
		MinTier: SandboxMinTierOS,
	}
}

// SandboxPresence 记录 [tools.sandbox] 段里哪些键在 TOML 里真的出现过。
//
// 只有 Enabled 需要它：字段零值是 false，而缺省是 true，不看键的存在性就分不出
// "这段里没写 enabled"（要默认 true）与"显式写了 enabled = false"（要 false）。
type SandboxPresence struct {
	Enabled bool
}

var (
	sandboxMu     sync.RWMutex
	sandboxConfig = DefaultSandboxConfig()
)

// SetGlobalSandbox 写入全局配置并按缺省归一化。
//
// 归一化规则：Enabled 只在键真的出现过时采用传入值（否则取缺省 true）；
// Profile / MinTier 做 TrimSpace + ToLower，认不出来的值告警并回落缺省；
// 四个切片逐项 TrimSpace、丢空串、克隆一份，结果为空置 nil。
func SetGlobalSandbox(c SandboxConfig, p SandboxPresence) {
	d := DefaultSandboxConfig()
	if !p.Enabled {
		c.Enabled = d.Enabled
	}
	c.Profile = normalizeSandboxProfile(c.Profile)
	c.MinTier = normalizeSandboxMinTier(c.MinTier)
	c.ExtraReadPaths = cleanSandboxPaths(c.ExtraReadPaths)
	c.ExtraWritePaths = cleanSandboxPaths(c.ExtraWritePaths)
	c.DenyPaths = cleanSandboxPaths(c.DenyPaths)
	c.EnvPassthrough = cleanSandboxPaths(c.EnvPassthrough)

	sandboxMu.Lock()
	sandboxConfig = c
	sandboxMu.Unlock()

	// 只打一条汇总，避免启动刷屏；两条逃生门各自再留一条 warn（§10 第 7 条：
	// 关沙箱可以，但要留下"谁关了它"的痕迹）。
	slog.Info("sandbox configured",
		"enabled", c.Enabled, "profile", c.Profile, "network", c.Network, "min_tier", c.MinTier)
	if !c.Enabled {
		slog.Warn("[tools.sandbox] enabled = false：run_bash 与 PTC 将以无沙箱方式执行", "profile", c.Profile)
	}
	if c.MinTier == SandboxMinTierNone {
		slog.Warn("[tools.sandbox] min_tier = none：探针不过时不再拒绝执行，无 OS 级边界", "profile", c.Profile)
	}
}

// GlobalSandbox 返回当前生效的沙箱配置（深拷贝：切片另起一份，调用方改不脏全局）。
func GlobalSandbox() SandboxConfig {
	sandboxMu.RLock()
	defer sandboxMu.RUnlock()
	c := sandboxConfig
	c.ExtraReadPaths = cloneStrings(c.ExtraReadPaths)
	c.ExtraWritePaths = cloneStrings(c.ExtraWritePaths)
	c.DenyPaths = cloneStrings(c.DenyPaths)
	c.EnvPassthrough = cloneStrings(c.EnvPassthrough)
	return c
}

func normalizeSandboxProfile(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", SandboxProfileWorkspaceWrite:
		return SandboxProfileWorkspaceWrite
	case SandboxProfileReadOnly:
		return SandboxProfileReadOnly
	default:
		slog.Warn("[tools.sandbox] profile 取值不认识，按 workspace-write 处理",
			"value", v, "expected", "workspace-write / read-only")
		return SandboxProfileWorkspaceWrite
	}
}

func normalizeSandboxMinTier(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", SandboxMinTierOS:
		return SandboxMinTierOS
	case SandboxMinTierNone:
		return SandboxMinTierNone
	default:
		slog.Warn("[tools.sandbox] min_tier 取值不认识，按 os 处理",
			"value", v, "expected", "os / none")
		return SandboxMinTierOS
	}
}

// cleanSandboxPaths 归一化一个路径/变量名列表：TrimSpace、丢空串、克隆一份
// （不共享调用方的底层数组），结果为空置 nil。
func cleanSandboxPaths(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// cloneStrings 复制一份切片；空与 nil 一律返回 nil（与 cleanSandboxPaths 的落点一致）。
func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}
