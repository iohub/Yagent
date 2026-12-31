// 本文件维护 `[tools.ptc]` 段的运行时配置（docs/ptc-design.md §14）。
//
// 与 blackboard.go / artifact.go 同构：走"启动时初始化 + 全局唯一事实源"。
// 理由与前几段一样——六个 ptc_* 工具在 internal/tools 里执行（ToolFunc 签名没有
// cfg 参数可穿），WorkspaceGuard 的 EffectPtc 分支又住在同一个包的另一个文件，
// 逐层穿参数只会让 toolspec.Deps 与每个装配点多一个字段。
//
// 两套取值约定别混（坑 13/26）：
//   - 数值键 <=0 一律归一化成缺省（ptc.Limits 的零值字段本来也由 withDefaults 补齐，
//     两处口径必须一致，否则"配置里写 0"与"配置里没写"会得到两个不同答案）；
//   - RequireAuth 的零值是 false 而缺省是 true —— 只能靠 TOML 键的存在性区分
//     "没写 → 默认 true"与"显式写 false → 关掉授权"，因此它是唯一需要 presence 的键。
package config

import (
	"log/slog"
	"sync"
	"time"
)

// PTCConfig 对应 [tools.ptc]（docs/ptc-design.md §14）。
type PTCConfig struct {
	// Enabled 是 PTC 的总开关，缺省 false（关闭时六个 ptc_* 工具全部不进工具面）。
	Enabled bool `toml:"enabled"`

	// RequireAuth 决定 ptc_run 是否要用户授权。缺省 true：脚本能执行任意本地
	// Python，默认必须先问一次；显式写 false 才关掉（presence 语义见 PTCPresence）。
	RequireAuth bool `toml:"require_auth"`

	// Timeout 是单次校验/执行（ptc_check / ptc_run）的墙钟上限。缺省 60s。
	Timeout time.Duration `toml:"timeout"`

	// MaxScriptBytes 是单个脚本的字节上限（ptc_write/ptc_edit 的落盘闸门）。
	MaxScriptBytes int `toml:"max_script_bytes"`

	// MaxLines 是单个脚本的行数上限。
	MaxLines int `toml:"max_lines"`

	// MaxToolCalls 是单次 ptc_run 里脚本回调工具的次数上限。
	MaxToolCalls int `toml:"max_tool_calls"`

	// MaxEmitBytes 是单次 ptc_run 的 emit 总字节上限。
	MaxEmitBytes int `toml:"max_emit_bytes"`

	// MaxResultBytes 是单次 ptc_run 回传给模型的结果字节上限。
	MaxResultBytes int `toml:"max_result_bytes"`

	// MaxDiagnostics 是诊断条数上限（超出部分记进 elided）。
	MaxDiagnostics int `toml:"max_diagnostics"`

	// MaxDiagBytes 是诊断正文的字节上限。
	MaxDiagBytes int `toml:"max_diag_bytes"`

	// MaxCheckFailures 是连续校验失败多少次后给出"换个写法"的软提示。
	MaxCheckFailures int `toml:"max_check_failures"`

	// MemoryLimitMB 是子进程的地址空间上限（RLIMIT_AS）。**0 = 不设限**（缺省），
	// 负数按脏值回落成 0。
	MemoryLimitMB int `toml:"memory_limit_mb"`

	// Python 是执行脚本的解释器。缺省 "python3"（PATH 上找）。
	Python string `toml:"python"`
}

// DefaultPTCConfig 是 §14 的缺省值，与 internal/ptc.DefaultLimits() 逐项对齐
// （那边是 pkg 内的兜底，这边是配置缺省；改一处就要改另一处）。
func DefaultPTCConfig() PTCConfig {
	return PTCConfig{
		Enabled:          false,
		RequireAuth:      true,
		Timeout:          60 * time.Second,
		MaxScriptBytes:   24576,
		MaxLines:         800,
		MaxToolCalls:     32,
		MaxEmitBytes:     16384,
		MaxResultBytes:   262144,
		MaxDiagnostics:   20,
		MaxDiagBytes:     4096,
		MaxCheckFailures: 5,
		MemoryLimitMB:    0,
		Python:           "python3",
	}
}

// PTCPresence 记录 [tools.ptc] 段里哪些键在 TOML 里真的出现过。
//
// 只有 RequireAuth 需要它：字段零值是 false，而缺省是 true，不看键的存在性就分不出
// "这段里没写 require_auth"（要默认 true）与"显式写了 require_auth = false"（要 false）。
type PTCPresence struct {
	RequireAuth bool
}

var (
	ptcMu     sync.RWMutex
	ptcConfig = DefaultPTCConfig()
)

// SetGlobalPTC 写入全局配置并按缺省归一化。
//
// 归一化规则：RequireAuth 只在键真的出现过时采用传入值（否则取缺省 true）；
// 其余数值键 <=0 → 缺省；MemoryLimitMB 负数 → 0（0 本身表示不设限）；
// Python 空串 → "python3"。Enabled 永远保持传入值（缺省就是 false，不需要 presence）。
func SetGlobalPTC(c PTCConfig, p PTCPresence) {
	d := DefaultPTCConfig()
	if !p.RequireAuth {
		c.RequireAuth = d.RequireAuth
	}
	if c.Timeout <= 0 {
		c.Timeout = d.Timeout
	}
	if c.MaxScriptBytes <= 0 {
		c.MaxScriptBytes = d.MaxScriptBytes
	}
	if c.MaxLines <= 0 {
		c.MaxLines = d.MaxLines
	}
	if c.MaxToolCalls <= 0 {
		c.MaxToolCalls = d.MaxToolCalls
	}
	if c.MaxEmitBytes <= 0 {
		c.MaxEmitBytes = d.MaxEmitBytes
	}
	if c.MaxResultBytes <= 0 {
		c.MaxResultBytes = d.MaxResultBytes
	}
	if c.MaxDiagnostics <= 0 {
		c.MaxDiagnostics = d.MaxDiagnostics
	}
	if c.MaxDiagBytes <= 0 {
		c.MaxDiagBytes = d.MaxDiagBytes
	}
	if c.MaxCheckFailures <= 0 {
		c.MaxCheckFailures = d.MaxCheckFailures
	}
	if c.MemoryLimitMB < 0 {
		c.MemoryLimitMB = d.MemoryLimitMB
	}
	if c.Python == "" {
		c.Python = d.Python
	}

	ptcMu.Lock()
	ptcConfig = c
	ptcMu.Unlock()

	// 缺省是关闭的：只有真的开起来才值得在日志里留一行（否则每次启动都刷屏）。
	if c.Enabled {
		slog.Info("ptc enabled",
			"require_auth", c.RequireAuth, "timeout", c.Timeout, "python", c.Python)
	}
}

// GlobalPTC 返回当前生效的 PTC 配置（拷贝）。
func GlobalPTC() PTCConfig {
	ptcMu.RLock()
	defer ptcMu.RUnlock()
	return ptcConfig
}
