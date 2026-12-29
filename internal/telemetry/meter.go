package telemetry

import (
	"sync"
	"sync/atomic"
)

// 低基数标签白名单（设计文档 §8）：
// 允许出现在指标标签里的只有 error.type 与 yagent.tier（本包内置），以及 GenAI 语义约定的
// 那几个键（operation / agent / tool / provider / model）—— 后者由 internal/telemetry/genai
// 在 init 里通过 RegisterLabelKeys 注册进来：本包不允许出现任何 GenAI 属性名字面量
// （全仓唯一允许的位置是 internal/telemetry/genai/pin.go）。
//
// 任何不在白名单的标签键直接丢弃（绝不导出、绝不写进 jsonl）—— 特别是 task_id / session_id /
// delegation_id / span_id / trace_id：它们是 span 维度，落进指标就是无界基数。
// 被丢弃的标签个数累加在 droppedLabel 里（DroppedLabels() 供测试断言）。
var baseLabelKeys = []string{"error.type", "yagent.tier"}

var (
	labelMu    sync.RWMutex
	labelKeys  = map[string]struct{}{}
	droppedLbl atomic.Int64
)

func init() {
	for _, k := range baseLabelKeys {
		labelKeys[k] = struct{}{}
	}
}

// RegisterLabelKeys 追加允许出现在指标标签里的键。幂等；由 genai 包在 init 里调用一次，
// 把 GenAI 语义约定的标签键（operation/agent/tool/provider/model）装进白名单。
func RegisterLabelKeys(keys ...string) {
	defer func() { _ = recover() }()
	labelMu.Lock()
	defer labelMu.Unlock()
	for _, k := range keys {
		if k != "" {
			labelKeys[k] = struct{}{}
		}
	}
}

// DroppedLabels 返回因不在白名单而被丢弃的标签总数（进程级原子计数，只增不减）。
func DroppedLabels() (n int64) {
	defer func() {
		if recover() != nil {
			n = 0
		}
	}()
	return droppedLbl.Load()
}

// filterLabels 过滤非法标签键：白名单内的保留，其余丢弃并计数。
// 返回的一定是非 nil map（空标签序列化成 {}）。
func filterLabels(labels map[string]string) map[string]string {
	out := make(map[string]string, len(labels))
	if len(labels) == 0 {
		return out
	}
	labelMu.RLock()
	defer labelMu.RUnlock()
	for k, v := range labels {
		if _, ok := labelKeys[k]; ok {
			out[k] = v
			continue
		}
		droppedLbl.Add(1)
	}
	return out
}

// AddCounter 累加一个 counter（delta 通常为正）。
// off 模式 / 队列满时都是 no-op 或丢弃计数 —— 绝不给调用方造成阻塞或 panic。
func AddCounter(name string, delta int64, labels map[string]string) {
	if name == "" {
		return
	}
	defer func() { _ = recover() }()
	st := activeStore()
	if st == nil {
		return
	}
	st.enqueue(record{TS: nowTS(), Service: serviceName, Type: "metric", Metric: &metricJSON{
		Name: name, Kind: metricKindCounter, Value: float64(delta), Labels: filterLabels(labels),
	}})
}

// RecordHistogram 记一次 histogram 观测值。
func RecordHistogram(name string, value float64, labels map[string]string) {
	if name == "" {
		return
	}
	defer func() { _ = recover() }()
	st := activeStore()
	if st == nil {
		return
	}
	st.enqueue(record{TS: nowTS(), Service: serviceName, Type: "metric", Metric: &metricJSON{
		Name: name, Kind: metricKindHistogram, Value: value, Labels: filterLabels(labels),
	}})
}

// SetGauge 设置一个 gauge 的当前值。
func SetGauge(name string, value float64, labels map[string]string) {
	if name == "" {
		return
	}
	defer func() { _ = recover() }()
	st := activeStore()
	if st == nil {
		return
	}
	st.enqueue(record{TS: nowTS(), Service: serviceName, Type: "metric", Metric: &metricJSON{
		Name: name, Kind: metricKindGauge, Value: value, Labels: filterLabels(labels),
	}})
}
