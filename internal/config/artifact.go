// 本文件维护 `[artifact]` 段的运行时配置：read_artifact 的分页预算。
//
// 与 blackboard.go / blueprint.go 同构：read_artifact handler 在 internal/agents 深处执行，
// 逐层穿参数会让 toolspec.Deps 与每个装配点各多一个字段，所以走"启动初始化 + 全局唯一事实源"。
package config

import (
	"log/slog"
	"sync"
)

// DefaultArtifactReadMaxTokens 是 read_artifact 单次返回的默认 token 预算。
// 依据：read_artifact 声明 ResultBudgetExempt（不进写入侧结果闸门），单次返回的预算
// 必须自己守住；2000 token 是"一页够用又不爆量"的取值。
const DefaultArtifactReadMaxTokens = 2000

// DefaultArtifactSearchMaxTokens 是 search_artifact 单次返回整份文本的默认 token 预算。
// search_artifact 与 read_artifact 同属 ResultBudgetExempt，也自己守预算；
// 2500 是在一页 read 的 2000 之上给「多块 + 上下文行」留的余量。
const DefaultArtifactSearchMaxTokens = 2500

// ArtifactConfig 对应 [artifact]。
type ArtifactConfig struct {
	// ReadMaxTokens 是 read_artifact 单次返回正文的 token 预算（头部展示行与 [more:...]
	// 尾部提示不算在内）。
	// **0 有语义：退回旧的 rune 预算行为**（24000 rune / 单行 4000 rune），是应急阀门
	// （kill switch），所以它不能按零值兜底成默认值 —— 需要 ArtifactPresence.ReadMaxTokens
	// 区分"显式写 0"与"没写"。负数（脏值）→ 默认 2000。
	ReadMaxTokens int `toml:"read_max_tokens"`
	// SearchMaxTokens 是 search_artifact 单次返回整份文本的 token 预算（含块头/块尾提示）。
	// **0 有语义：关闭预算** —— 只受 200 命中上限保护，不再按 token 截断；同样需要
	// ArtifactPresence.SearchMaxTokens 区分"显式写 0"与"没写"。负数（脏值）→ 默认 2500。
	SearchMaxTokens int `toml:"search_max_tokens"`
}

// DefaultArtifactConfig 是整段缺省时的取值。
func DefaultArtifactConfig() ArtifactConfig {
	return ArtifactConfig{
		ReadMaxTokens:   DefaultArtifactReadMaxTokens,
		SearchMaxTokens: DefaultArtifactSearchMaxTokens,
	}
}

// ArtifactPresence 记录 [artifact] 里哪些值被**显式**写出（由 toml.MetaData 得出）。
// read_max_tokens / search_max_tokens 的 0 都有语义，而"没写这个键"解析出来同样是 0：
// 只看零值会把用户的显式意图当成没写、强行套上默认（与 blackboard 的 0 语义同一个坑）。
type ArtifactPresence struct {
	Section         bool
	ReadMaxTokens   bool
	SearchMaxTokens bool
}

const artifactKeyHint = "read_max_tokens, search_max_tokens"

var (
	artifactMu     sync.RWMutex
	artifactConfig = DefaultArtifactConfig()
)

// SetGlobalArtifact 写入全局配置并归一化缺省值。
func SetGlobalArtifact(c ArtifactConfig, p ArtifactPresence) {
	defaults := DefaultArtifactConfig()
	// 键没写（或整段缺省）：取默认。显式 0 不在这一支里（presence 为真）。
	if !p.Section || !p.ReadMaxTokens {
		c.ReadMaxTokens = defaults.ReadMaxTokens
	}
	if !p.Section || !p.SearchMaxTokens {
		c.SearchMaxTokens = defaults.SearchMaxTokens
	}
	if c.ReadMaxTokens < 0 {
		slog.Warn("[artifact] read_max_tokens 为负，按未配置处理（取默认 2000）",
			"read_max_tokens", c.ReadMaxTokens,
			"hint", "写 0 表示退回旧的 rune 预算行为，正数为 token 预算")
		c.ReadMaxTokens = defaults.ReadMaxTokens
	}
	if c.SearchMaxTokens < 0 {
		slog.Warn("[artifact] search_max_tokens 为负，按未配置处理（取默认 2500）",
			"search_max_tokens", c.SearchMaxTokens,
			"hint", "写 0 表示关闭 search_artifact 的 token 预算，正数为 token 预算")
		c.SearchMaxTokens = defaults.SearchMaxTokens
	}

	artifactMu.Lock()
	artifactConfig = c
	artifactMu.Unlock()

	slog.Info("artifact: read_artifact 分页与 search_artifact 预算",
		"read_max_tokens", c.ReadMaxTokens,
		"search_max_tokens", c.SearchMaxTokens)
}

// GlobalArtifact 返回当前生效的 [artifact] 配置。
func GlobalArtifact() ArtifactConfig {
	artifactMu.RLock()
	defer artifactMu.RUnlock()
	return artifactConfig
}
