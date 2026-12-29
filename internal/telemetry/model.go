// Package telemetry 提供零依赖的、OTel GenAI 风格的可观测性基础设施（设计文档 §5 的
// internal/telemetry 层）。
//
// 硬约束（改任何代码前先看）：
//   - 只 import 标准库 + 两个叶子工具包（internal/supervise 用来起那条唯一的落盘 goroutine，
//     internal/util 提供全仓唯一的原子写 AtomicWrite）：不引 go.opentelemetry.io 任何模块，
//     go.mod 不许变；不 import logging/telemetry 之外的业务包。
//   - 绝不写 stdout/stderr：遥测只能写文件（TUI 独占 stdout，ACP 的 stdout 是 JSON-RPC 通道）。
//   - 全部 exported API panic-safe（defer recover 兜底）：观测出 bug 不得影响业务。
//   - nil-safe：From(ctx) 无 span 返回 nil；*Span 的每个方法在 nil receiver 上安全 no-op。
//   - 并发安全：Span 可能被多 goroutine 访问（并行工具批），全部可变状态走 mutex。
//
// 本包只出现中性结构（Span/Kind/Attrs/Metric），不出现任何 GenAI 语义约定的属性名字面量 ——
// 那一层翻译集中在 internal/telemetry/genai（pin.go），改语义版本只需改那一个文件。
package telemetry

import (
	"fmt"
	"sync"
	"time"
)

// SpanKind 是 span 的类别（照 OTel SpanKind 的五值全集）。
type SpanKind int

const (
	SpanKindInternal SpanKind = iota
	SpanKindClient
	SpanKindServer
	SpanKindProducer
	SpanKindConsumer
)

// String 返回语义约定里的 kind 小写名。
func (k SpanKind) String() string {
	switch k {
	case SpanKindInternal:
		return "internal"
	case SpanKindClient:
		return "client"
	case SpanKindServer:
		return "server"
	case SpanKindProducer:
		return "producer"
	case SpanKindConsumer:
		return "consumer"
	default:
		return fmt.Sprintf("unknown(%d)", int(k))
	}
}

// spanIDs 内嵌进 Span 承载三个 ID。为什么内嵌而不是把字段直接摊在 Span 上：
// Go 禁止同一个类型上「同名字段与方法共存」，而契约要求 Span.TraceID()/SpanID() 是方法
// （nil-safe：nil receiver 返回空串），同时又要求 Span 持有 TraceID/SpanID/ParentID。
// 内嵌后：
//   - s.ParentID 仍是提升字段（ParentID 没有同名方法）；
//   - s.TraceID() / s.SpanID() 是方法（depth 0 遮住 depth 1 的提升字段，Go 允许）；
//   - 序列化走 store.go 的 spanJSON 快照，不依赖反射也不依赖字段名。
type spanIDs struct {
	TraceID  string
	SpanID   string
	ParentID string
}

// Event 是挂在 span 上的一个时间点事件（例如 Director/子 Agent 的 step 轮次）。
// turn 级不做 span，step 级信息用 event 承载（设计文档 §6 要点 1）。
type Event struct {
	Name  string
	Time  time.Time
	Attrs map[string]any
}

// Link 把本 trace 关联到另一条 trace（暂停-恢复 / 落盘-重放产生新 trace 时用它指回原 trace，
// 设计文档 §6 要点 2：不假装同一条 trace，否则采集端会算出错误的 duration）。
type Link struct {
	TraceID string
	SpanID  string
}

// Span 是一次操作的可观测记录。
//
// 导出的字段是可读快照语义；所有修改走方法（SetAttr/AddEvent/SetError/End…），
// 方法内部持 mu 并做 ended 判断 —— End() 之后一切写入都是 no-op。
type Span struct {
	spanIDs

	Name      string
	Kind      SpanKind
	StartTime time.Time
	EndTime   time.Time
	Attrs     map[string]any
	Events    []Event
	Links     []Link
	Status    string // "" | "ok" | "error"
	ErrorType string

	mu    sync.Mutex
	ended bool
	// store 是 End() 把快照交给谁入队；nil 表示丢弃（off 模式或已 Shutdown），
	// 此时 Start 直接返回 nil span，不会走到这里。
	store *store
	// sessionID 是 Start 时从 ctx 上读到的 session_id（telemetry.WithSessionID）：
	// 只用于落盘时决定 trace 文件名（<session_id>.jsonl），不进 spanJSON 快照 ——
	// 落盘 JSON 的形状保持不变。
	sessionID string
}

// snapshotLocked 在持有 s.mu 的前提下把 Span 拷成可 JSON 序列化的快照（store.go 的 spanJSON）。
// 复制 Attrs/Events/Links 是为了 End() 入队后调用方再改原 map 不产生竞态。
func (s *Span) snapshotLocked() *spanJSON {
	end := s.EndTime
	if end.IsZero() {
		end = time.Now()
	}
	attrs := make(map[string]any, len(s.Attrs))
	for k, v := range s.Attrs {
		attrs[k] = v
	}
	events := make([]eventJSON, 0, len(s.Events))
	for _, e := range s.Events {
		ev := eventJSON{Name: e.Name, Time: e.Time.Format(time.RFC3339Nano)}
		if len(e.Attrs) > 0 {
			ev.Attrs = make(map[string]any, len(e.Attrs))
			for k, v := range e.Attrs {
				ev.Attrs[k] = v
			}
		}
		events = append(events, ev)
	}
	links := make([]linkJSON, 0, len(s.Links))
	for _, l := range s.Links {
		links = append(links, linkJSON{TraceID: l.TraceID, SpanID: l.SpanID})
	}
	return &spanJSON{
		TraceID:    s.spanIDs.TraceID,
		SpanID:     s.spanIDs.SpanID,
		ParentID:   s.spanIDs.ParentID,
		Name:       s.Name,
		Kind:       s.Kind.String(),
		Start:      s.StartTime.Format(time.RFC3339Nano),
		End:        end.Format(time.RFC3339Nano),
		DurationMS: float64(end.Sub(s.StartTime)) / float64(time.Millisecond),
		Status:     s.Status,
		ErrorType:  s.ErrorType,
		Attrs:      attrs,
		Events:     events,
		Links:      links,
	}
}
