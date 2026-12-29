package telemetry

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"sync/atomic"
	"time"
)

// spanKey 是存入 context.Value 的非导出 key 类型（照 internal/pause/gate.go 的 gateKey 约定：
// 非导出 struct 而非字符串，避免与其他包的 key 冲突）。
type spanKey struct{}

// From 取回 ctx 上当前活动的 span；ctx == nil 或未携带 span 时返回 nil。
//
// 返回 nil 是常态（未初始化遥测、off 模式、单测里的裸 context.Background()），
// 所以 *Span 的每个方法都必须对 nil receiver 安全 —— 接入点一律写成
// span.SetAttr(...) 而不用先判空。
func From(ctx context.Context) (s *Span) {
	defer func() {
		if recover() != nil {
			s = nil
		}
	}()
	if ctx == nil {
		return nil
	}
	s, _ = ctx.Value(spanKey{}).(*Span)
	return s
}

// TraceID 是便捷函数：取当前 span 的 TraceID，无则 ""。
// 消息 / rollout / 日志要盖 trace 坐标时用它，不必先 From 再判空。
func TraceID(ctx context.Context) (id string) {
	defer func() {
		if recover() != nil {
			id = ""
		}
	}()
	if s := From(ctx); s != nil {
		return s.TraceID()
	}
	return ""
}

// SpanID 是便捷函数：取当前 span 的 SpanID，无则 ""。
func SpanID(ctx context.Context) (id string) {
	defer func() {
		if recover() != nil {
			id = ""
		}
	}()
	if s := From(ctx); s != nil {
		return s.SpanID()
	}
	return ""
}

// SpanOption 定制 Start 产出的 span。
type SpanOption func(*spanOptions)

type spanOptions struct {
	root  bool
	attrs map[string]any
	links []Link
}

// WithRoot 标记这是一条新 trace 的根 span：忽略 ctx 上已有的父 span，另起 trace_id。
// 主要用于 genai.StartInvokeAgent（只有根 agent 调用是根 span）。
func WithRoot() SpanOption {
	return func(o *spanOptions) { o.root = true }
}

// WithAttrs 在 Start 时一次挂上若干属性。map 在调用 WithAttrs 时拷贝，
// 之后调用方再改原 map 不会和后台序列化赛跑。
func WithAttrs(attrs map[string]any) SpanOption {
	cp := make(map[string]any, len(attrs))
	for k, v := range attrs {
		cp[k] = v
	}
	return func(o *spanOptions) {
		if o.attrs == nil {
			o.attrs = make(map[string]any, len(cp))
		}
		for k, v := range cp {
			o.attrs[k] = v
		}
	}
}

// WithLink 在 Start 时加一条指向另一条 trace 的 Link。
func WithLink(traceID, spanID string) SpanOption {
	return func(o *spanOptions) {
		if traceID == "" && spanID == "" {
			return
		}
		o.links = append(o.links, Link{TraceID: traceID, SpanID: spanID})
	}
}

// Start 开启一个 span，返回携带新 span 的 ctx 与 span 本身。
//
//   - off 模式（或已 Shutdown / store 不可用）→ 返回 (原 ctx, nil)，不分配 span、不起 goroutine；
//   - ctx 上已有父 span（From 得到）→ 继承父 TraceID、ParentID = 父 SpanID；
//   - 否则（或带 WithRoot）→ 新 TraceID、ParentID = ""。
//
// ctx 上存的是「当前活动 span」的 *Span；之后下游 From(ctx) 取到的就是它。
func Start(ctx context.Context, name string, kind SpanKind, opts ...SpanOption) (out context.Context, span *Span) {
	out = ctx
	if out == nil {
		out = context.Background()
	}
	// 观测出 bug 绝不能拖垮业务：任何 panic 都吞掉并退化为 nil span（后续方法全 no-op）。
	defer func() {
		if recover() != nil {
			span = nil
		}
	}()

	st := activeStore()
	if st == nil {
		// off 模式 / 已 Shutdown：零分配零 goroutine，ctx 原样返回。
		return out, nil
	}

	var o spanOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}

	traceID, parentID, spanID := newSpanIDs(From(out), o.root)
	s := &Span{
		spanIDs:   spanIDs{TraceID: traceID, SpanID: spanID, ParentID: parentID},
		Name:      name,
		Kind:      kind,
		StartTime: time.Now(),
		Attrs:     make(map[string]any, len(o.attrs)),
		store:     st,
		// session_id 在 Start 时从 ctx 抓一次（Span 不持 ctx）：之后 End 入队时
		// 靠它把这条 span 分派到 <session_id>.jsonl。没注入 session 的 ctx 得到 ""，
		// 落盘侧回退为按日期命名（旧行为）。
		sessionID: SessionIDFrom(out),
	}
	for k, v := range o.attrs {
		if k == "" || v == nil {
			continue
		}
		s.Attrs[k] = v
	}
	if len(o.links) > 0 {
		s.Links = append(s.Links, o.links...)
	}
	span = s
	return context.WithValue(out, spanKey{}, s), s
}

// newSpanIDs 生成 (traceID, parentID, spanID)。
// trace_id = 16 字节随机转 32 位 hex；span_id = 8 字节转 16 位 hex。
func newSpanIDs(parent *Span, root bool) (traceID, parentID, spanID string) {
	spanID = randomHex(8)
	if root {
		return randomHex(16), "", spanID
	}
	if parent != nil {
		if pt := parent.TraceID(); pt != "" {
			return pt, parent.SpanID(), spanID
		}
	}
	return randomHex(16), "", spanID
}

// idFallbackCounter 只在 crypto/rand 失败（实际几乎不可能）的降级路径上用，保证 ID 不重复。
var idFallbackCounter atomic.Uint64

// randomHex 生成 nBytes 字节的随机数据的 hex 字符串。
// crypto/rand.Read 在受支持平台上不会失败；万一失败退化为「时间戳 + 原子计数」，
// 绝不 panic，也绝不返回全零（全零 ID 会让所有 span 挂到同一条假 trace 上）。
func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		n := idFallbackCounter.Add(1)
		binary.BigEndian.PutUint64(b[:8], uint64(time.Now().UnixNano())^n)
		for i := 8; i < len(b); i++ {
			b[i] = byte(n >> (8 * uint(i-8)))
		}
	}
	return hex.EncodeToString(b)
}

// End 结束 span：置 EndTime，把完整快照交给 store 入队。一次性，重复调用幂等。
func (s *Span) End() {
	if s == nil {
		return
	}
	defer func() { _ = recover() }()
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended = true
	if s.EndTime.IsZero() {
		s.EndTime = time.Now()
	}
	snap := s.snapshotLocked()
	st := s.store
	sessionID := s.sessionID
	s.mu.Unlock()
	if st != nil {
		st.enqueue(record{TS: nowTS(), Service: serviceName, Type: "span", Span: snap, Session: sessionID})
	}
}

// SetAttr 设置一个属性；key 为空或 v 为 nil 时忽略；End 之后是 no-op。
func (s *Span) SetAttr(key string, v any) {
	if s == nil {
		return
	}
	defer func() { _ = recover() }()
	if key == "" || v == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	if s.Attrs == nil {
		s.Attrs = make(map[string]any, 4)
	}
	s.Attrs[key] = v
}

// SetAttrs 批量设置属性（一次加锁）。
func (s *Span) SetAttrs(attrs map[string]any) {
	if s == nil {
		return
	}
	defer func() { _ = recover() }()
	if len(attrs) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	if s.Attrs == nil {
		s.Attrs = make(map[string]any, len(attrs))
	}
	for k, v := range attrs {
		if k == "" || v == nil {
			continue
		}
		s.Attrs[k] = v
	}
}

// AddEvent 往 span 上挂一个时间点事件（attrs 浅拷贝）。
func (s *Span) AddEvent(name string, attrs map[string]any) {
	if s == nil {
		return
	}
	defer func() { _ = recover() }()
	if name == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	ev := Event{Name: name, Time: time.Now()}
	if len(attrs) > 0 {
		ev.Attrs = make(map[string]any, len(attrs))
		for k, v := range attrs {
			if k == "" {
				continue
			}
			ev.Attrs[k] = v
		}
	}
	s.Events = append(s.Events, ev)
}

// AddLink 加一条指向另一条 trace 的 Link。
func (s *Span) AddLink(traceID, spanID string) {
	if s == nil {
		return
	}
	defer func() { _ = recover() }()
	if traceID == "" && spanID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.Links = append(s.Links, Link{TraceID: traceID, SpanID: spanID})
}

// SetError 把 span 标为错误：Status = "error"；ErrorType 为空时填 err 的类型名。
// err == nil 是 no-op（不要用「err 为 nil 也置错误」这种反直觉行为）。
func (s *Span) SetError(err error) {
	if s == nil || err == nil {
		return
	}
	defer func() { _ = recover() }()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.Status = "error"
	if s.ErrorType == "" {
		s.ErrorType = errorTypeOf(err)
	}
}

// SetErrorType 显式设置错误分类（业务侧有更精确的分类值时用它覆盖 SetError 的默认值）。
// 只写 ErrorType 字段，不自动把 Status 改成 "error" —— Status 由 SetError 负责。
func (s *Span) SetErrorType(t string) {
	if s == nil || t == "" {
		return
	}
	defer func() { _ = recover() }()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.ErrorType = t
}

// IsRecording 报告这个 span 是否还在记录（未 End 且挂在有效 store 上）。
func (s *Span) IsRecording() (ok bool) {
	if s == nil {
		return false
	}
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.ended && s.store != nil
}

// TraceID 返回 span 的 trace_id；nil receiver 返回 ""。
// （TraceID/SpanID 是方法而不是字段：见 model.go 的 spanIDs 注释。）
func (s *Span) TraceID() (id string) {
	if s == nil {
		return ""
	}
	defer func() {
		if recover() != nil {
			id = ""
		}
	}()
	return s.spanIDs.TraceID
}

// SpanID 返回 span 的 span_id；nil receiver 返回 ""。
func (s *Span) SpanID() (id string) {
	if s == nil {
		return ""
	}
	defer func() {
		if recover() != nil {
			id = ""
		}
	}()
	return s.spanIDs.SpanID
}

// errorTypeOf 取错误类型名（%T）。极端情况下（反射异常）退化为 "error"。
// 需要更精确的分类（如 provider 的错误码）时由业务侧调 SetErrorType 覆盖。
func errorTypeOf(err error) (t string) {
	defer func() {
		if recover() != nil || t == "" {
			t = "error"
		}
	}()
	return fmt.Sprintf("%T", err)
}
