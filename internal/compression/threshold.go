package compression

import (
	"log/slog"
	"os"
	"strconv"
	"sync"

	"yagent/internal/models"
)

// ContextWindowRatio 压缩阈值与模型上下文窗口的比例系数：
// token 用量超过窗口的 75%（0.75）即触发压缩，为工具结果和模型输出预留余量。
const ContextWindowRatio = 0.75

// ContextWindowRatioHard 硬阈值（第二/三档：紧急摘要、终极重建）与模型窗口的比例系数：
// 90% —— 留给模型输出与下一批工具结果回灌的余量比软阈值小，因为到这一步已经没得选了。
const ContextWindowRatioHard = 0.90

// EnvThreshold 是**调试用**的阈值覆盖：设了它就直接拿它当压缩阈值，跳过配置项。
// 注意两种解析口径的差别：ResolveThreshold（重放预算那条）连模型目录一起跳过，
// 而 ResolveThresholdInfo 里 env 只是 soft 的第一来源 —— 目录窗口 × 0.75 仍是上限
// （阈值绝不该超过模型真实容量的 75%），窗口未知时才完全等于 env 值。
//
// 存在的理由很实际：目录收录的模型动辄 1M 窗口，阈值 = 窗口 × 0.75 = 750k token，
// 想在真机上肉眼验收压缩行为（以及 TUI 的 ⧉ 面板）根本攒不到那么长。
// 生产配置不要设它 —— 它会让压缩早于模型真实容量触发，白丢上下文。
const EnvThreshold = "YAGENT_COMPRESS_THRESHOLD"

// envThresholdWarn 只管"提醒一次"，不缓存取值：
// 取值必须每次现读，否则测试里 t.Setenv 与运行期改环境都会读到旧值。
var envThresholdWarn sync.Once

func envThreshold() int {
	raw, ok := os.LookupEnv(EnvThreshold)
	if !ok || raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		envThresholdWarn.Do(func() {
			slog.Warn("ignoring invalid context compression override",
				"env", EnvThreshold, "value", raw, "want", "正整数 token 数")
		})
		return 0
	}
	envThresholdWarn.Do(func() {
		slog.Warn("context compression threshold overridden",
			"env", EnvThreshold, "threshold", n,
			"note", "调试用：压过 context_compression_threshold 与默认阈值（窗口已知时仍受目录 ×0.75 封顶）")
	})
	return n
}

// ResolveThreshold 返回触发上下文压缩的 token 阈值。两个来源都是**上限**：
// 目录回答"这个模型装得下多少"，配置回答"我愿意为延迟与成本付多少"，
// 所以两者都给值时取小；只有一个给值就用那个；都不给用兜底默认。
//
//  0. EnvThreshold（仅调试用；显式设置时压过下面一切）；
//  1. 内嵌模型目录（models.json）收录的上下文窗口 * ContextWindowRatio；
//  2. configured（配置项 context_compression_threshold，>0 时）；
//  3. 1 与 2 都给值 → min(1, 2)；都不给 → DefaultContextCompressionThreshold。
//
// model 为 LLM 引擎实际使用的模型名，空串或未收录时目录那一路不参与。
//
// ⚠️ 调用方有两种语义，改动前先读 docs/compression-trigger-design.md §5.4：
// 压缩触发传配置值，而重放预算（resume_delegation.go:187 的 ResolveThreshold(model, 0)）
// 传 0，要的是"纯模型容量"，不参与取小。
func ResolveThreshold(model string, configured int) int {
	if n := envThreshold(); n > 0 {
		return n
	}
	catalog := 0
	if window := models.ContextWindow(model); window > 0 {
		catalog = int(float64(window) * ContextWindowRatio)
	}
	switch {
	case catalog > 0 && configured > 0:
		return min(catalog, configured)
	case catalog > 0:
		return catalog
	case configured > 0:
		return configured
	default:
		return DefaultContextCompressionThreshold
	}
}

// ThresholdInfo 是一次阈值解析的全部产物：软/硬阈值、各自的来源，以及模型目录里的窗口。
//
// Source 取值：
//   - env：调试覆盖 YAGENT_COMPRESS_THRESHOLD；
//   - configured：配置项 context_compression_threshold；
//   - catalog：模型目录窗口推导（soft = 窗口×0.75，hard = 窗口×0.90）；
//   - default：兜底常量（soft 120000 / hard 180000）；
//   - soft：hard 被 soft 抬高（硬门不能比软门更早触发）。
//
// 来源是给会话启动的配置快照取证用的：事后看 rollout 就能知道"这次会话按什么阈值跑的、为什么是这个数"。
type ThresholdInfo struct {
	Soft       int
	Hard       int
	SoftSource string
	HardSource string
	Window     int
}

// ResolveThresholdInfo 解析软/硬两级阈值及其来源（压缩判定的唯一真源）。
//
// 软阈值 soft（第一档：工具结果规则截断的门）：
//  0. env YAGENT_COMPRESS_THRESHOLD（>0 生效，调试用）；
//  1. configured（context_compression_threshold，>0 生效）；
//  2. DefaultContextCompressionThreshold（120000）；
//     再与模型目录取小：窗口已知时 soft = min(soft, 窗口 × 0.75)。目录是**上限**，不是默认值 ——
//     旧口径在 configured=0 时直接拿目录值（1M 窗口 → 750k），现场 194K–237K 的会话因此永不触发。
//
// 硬阈值 hard（第二/三档：紧急摘要、终极重建的门）：
//
//	窗口已知 → min(DefaultContextCompressionHardThreshold, 窗口 × 0.90)；否则 180000；
//	若 hard < soft 则抬到 soft（硬门不能比软门更早触发）。
//
// 与 ResolveThreshold 的关系：后者语义**不变**，仍服务于重放预算（resume_delegation 传 0 要纯目录容量）。
func ResolveThresholdInfo(model string, configured int) ThresholdInfo {
	window := models.ContextWindow(model)

	env := envThreshold()
	soft, softSource := 0, "default"
	switch {
	case env > 0:
		soft, softSource = env, "env"
	case configured > 0:
		soft, softSource = configured, "configured"
	default:
		soft, softSource = DefaultContextCompressionThreshold, "default"
	}
	if window > 0 {
		if lim := int(float64(window) * ContextWindowRatio); lim > 0 && lim < soft {
			soft, softSource = lim, "catalog"
		}
	}

	hard, hardSource := DefaultContextCompressionHardThreshold, "default"
	if window > 0 {
		if lim := int(float64(window) * ContextWindowRatioHard); lim > 0 && lim < hard {
			hard, hardSource = lim, "catalog"
		}
	}
	if hard < soft {
		hard, hardSource = soft, softSource
	}

	return ThresholdInfo{Soft: soft, Hard: hard, SoftSource: softSource, HardSource: hardSource, Window: window}
}

// ResolveThresholds 是 ResolveThresholdInfo 的二元形式：判定入口只关心两个数。
func ResolveThresholds(model string, configured int) (soft, hard int) {
	info := ResolveThresholdInfo(model, configured)
	return info.Soft, info.Hard
}
