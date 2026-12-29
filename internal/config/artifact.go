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

// ArtifactConfig 对应 [artifact]。
type ArtifactConfig struct {
	// ReadMaxTokens 是 read_artifact 单次返回正文的 token 预算（头部展示行与 [more:...]
	// 尾部提示不算在内）。
	// **0 有语义：退回旧的 rune 预算行为**（24000 rune / 单行 4000 rune），是应急阀门
	// （kill switch），所以它不能按零值兜底成默认值 —— 需要 ArtifactPresence.ReadMaxTokens
	// 区分"显式写 0"与"没写"。负数（脏值）→ 默认 2000。
	ReadMaxTokens int `toml:"read_max_tokens"`
}

// DefaultArtifactConfig 是整段缺省时的取值。
func DefaultArtifactConfig() ArtifactConfig {
	return ArtifactConfig{ReadMaxTokens: DefaultArtifactReadMaxTokens}
}

// ArtifactPresence 记录 [artifact] 里哪些值被**显式**写出（由 toml.MetaData 得出）。
// read_max_tokens 的 0 是 kill switch，而"没写这个键"解析出来同样是 0：只看零值会把
// 用户的"退回旧行为"意图当成没写、强行套上默认 2000（与 blackboard 的 0 语义同一个坑）。
type ArtifactPresence struct {
	Section       bool
	ReadMaxTokens bool
}

const artifactKeyHint = "read_max_tokens"

var (
	artifactMu     sync.RWMutex
	artifactConfig = DefaultArtifactConfig()
)

// SetGlobalArtifact 写入全局配置并归一化缺省值。
func SetGlobalArtifact(c ArtifactConfig, p ArtifactPresence) {
	defaults := DefaultArtifactConfig()
	switch {
	case !p.Section || !p.ReadMaxTokens:
		// 整段缺省或键没写：取默认。显式 0 不在这一支里（presence 为真）。
		c = defaults
	case c.ReadMaxTokens < 0:
		slog.Warn("[artifact] read_max_tokens 为负，按未配置处理（取默认 2000）",
			"read_max_tokens", c.ReadMaxTokens,
			"hint", "写 0 表示退回旧的 rune 预算行为，正数为 token 预算")
		c = defaults
	}

	artifactMu.Lock()
	artifactConfig = c
	artifactMu.Unlock()

	slog.Info("artifact: read_artifact 分页预算", "read_max_tokens", c.ReadMaxTokens)
}

// GlobalArtifact 返回当前生效的 [artifact] 配置。
func GlobalArtifact() ArtifactConfig {
	artifactMu.RLock()
	defer artifactMu.RUnlock()
	return artifactConfig
}
