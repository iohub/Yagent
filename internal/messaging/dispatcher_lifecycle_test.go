package messaging

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type panicConsumer struct {
	id      string
	mu      sync.Mutex
	got     []*Event
	panicOn EventType
}

func (c *panicConsumer) ID() string         { return c.id }
func (c *panicConsumer) Types() []EventType { return nil }
func (c *panicConsumer) Consume(_ context.Context, e *Event) error {
	if e.Type == c.panicOn {
		panic("消费者故意 panic")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got = append(c.got, e)
	return nil
}
func (c *panicConsumer) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.got)
}

type signalGateConsumer struct {
	id      string
	gate    chan struct{}
	started chan struct{}
	once    sync.Once
	mu      sync.Mutex
	got     []*Event
}

func (c *signalGateConsumer) ID() string         { return c.id }
func (c *signalGateConsumer) Types() []EventType { return nil }
func (c *signalGateConsumer) Consume(_ context.Context, e *Event) error {
	c.once.Do(func() { close(c.started) })
	<-c.gate
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got = append(c.got, e)
	return nil
}

type errConsumer struct {
	mu     sync.Mutex
	got    int
	errRet error
}

func (c *errConsumer) ID() string         { return "err" }
func (c *errConsumer) Types() []EventType { return nil }
func (c *errConsumer) Consume(context.Context, *Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got++
	return c.errRet
}
func (c *errConsumer) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.got
}

type legacyConsumer struct {
	mu       sync.Mutex
	got      []*MessageEvent
	err      error
	attempts int32
}

func (c *legacyConsumer) Consume(e *MessageEvent) error {
	atomic.AddInt32(&c.attempts, 1)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got = append(c.got, e)
	return c.err
}
func (c *legacyConsumer) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.got)
}

func TestDispatcherConsumerPanicIsRecoveredAndLoopSurvives(t *testing.T) {
	d := NewMessageDispatcher(64)
	defer d.Shutdown()

	c := &panicConsumer{id: "panicky", panicOn: EventType("boom")}
	d.Subscribe(c)

	if err := d.Publish(newEvt(EventType("boom"), 1)); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if err := d.Publish(newEvt(EventType("info"), 2)); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	waitFor(t, "post-panic event to still be delivered", func() bool { return c.count() == 1 })
	if got := c.snapshotLike(); len(got) != 1 || got[0].Content != 2 {
		t.Errorf("收到的事件 = %+v, want 只有 panic 之后那条", got)
	}
}

func (c *panicConsumer) snapshotLike() []*Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*Event(nil), c.got...)
}

func TestDispatcherConsumerErrorDoesNotStopDelivery(t *testing.T) {
	d := NewMessageDispatcher(64)
	defer d.Shutdown()

	c := &errConsumer{errRet: errors.New("消费者拒绝")}
	d.Subscribe(c)

	for i := 0; i < 5; i++ {
		_ = d.Publish(newEvt(EventType("info"), i))
	}
	waitFor(t, "all 5 events attempted", func() bool { return c.count() == 5 })
	if got := c.count(); got != 5 {
		t.Errorf("收到 %d 条, want 5（返回 error 之后仍要继续投递）", got)
	}

	leg := &legacyConsumer{err: errors.New("legacy 拒绝")}
	d.RegisterConsumer(leg)
	_ = d.Publish(newEvt(EventType("info"), "x"))
	waitFor(t, "legacy consumer to keep receiving", func() bool { return leg.count() == 1 })
	if got := leg.count(); got != 1 {
		t.Errorf("旧接口收到 %d 条, want 1", got)
	}
	if n := atomic.LoadInt32(&leg.attempts); n != 1 {
		t.Errorf("Consume 被调用 %d 次, want 1（当前实现不重试）", n)
	}
}

func TestLegacyConsumerReceivesAdaptedCopy(t *testing.T) {
	d := NewMessageDispatcher(8)
	defer d.Shutdown()

	leg := &legacyConsumer{}
	d.RegisterConsumer(leg)

	original := &Event{
		ID:       "evt-42",
		Type:     EventType("ai_chunk"),
		Source:   "director",
		Target:   "tui",
		Content:  "hello",
		Priority: PriorityHigh,
		TraceID:  "trace-1",
		Metadata: map[string]interface{}{"request_id": "r-1"},
	}
	_ = d.Publish(original)
	waitFor(t, "legacy delivery", func() bool { return leg.count() == 1 })

	leg.mu.Lock()
	got := leg.got[0]
	leg.mu.Unlock()

	if got.Content != "hello" || got.Type != EventType("ai_chunk") {
		t.Errorf("内容/类型没有传达到旧接口: %+v", got)
	}
	if got.From != "director" {
		t.Errorf("From = %q, want Source 被映射成 deprecated 的 From 字段", got.From)
	}
	if rid, _ := got.Metadata["request_id"].(string); rid != "r-1" {
		t.Errorf("Metadata = %v, want 保留 request_id（授权回路靠它配对）", got.Metadata)
	}
	if got.ID != "" {
		t.Errorf("ID = %q, want 旧接口副本不带 ID（现状：toMessageEvent 只搬 5 个字段）", got.ID)
	}
	if got == original {
		t.Error("旧接口拿到了原始指针, want toMessageEvent 造的副本")
	}

	rec := &recConsumer{id: "new"}
	d.Subscribe(rec)
	_ = d.Publish(original)
	waitFor(t, "new consumer delivery", func() bool { return rec.count() == 1 })
	if snap := rec.snapshot(); snap[0] != original {
		t.Error("新式消费者拿到了副本, want 与发布方共享同一 *Event（所以消费者必须只读）")
	}
}

func TestPublishFillsDefaultsAndPreservesExplicit(t *testing.T) {
	d := NewDispatcher(DispatcherOptions{BufferSize: 8, MaxRetries: 7})
	defer d.Shutdown()

	c := &recConsumer{id: "defaults"}
	d.Subscribe(c)

	_ = d.Publish(&Event{Type: EventType("info"), Content: "auto"})
	stamp := time.Now().Add(-time.Hour)
	_ = d.Publish(&Event{
		ID:         "keep-me",
		Type:       EventType("info"),
		Content:    "explicit",
		Priority:   PriorityCritical,
		Timestamp:  stamp,
		MaxRetries: 1,
	})

	waitFor(t, "two events", func() bool { return c.count() == 2 })
	got := c.snapshot()

	first := got[0]
	if first.ID == "" {
		t.Error("ID 没有被补齐")
	}
	if first.Timestamp.IsZero() {
		t.Error("Timestamp 没有被补齐")
	}
	if first.Priority != PriorityNormal {
		t.Errorf("Priority = %v, want 零值补成 PriorityNormal", first.Priority)
	}
	if first.MaxRetries != 7 {
		t.Errorf("MaxRetries = %d, want 取调度器默认 7", first.MaxRetries)
	}

	second := got[1]
	if second.ID != "keep-me" {
		t.Errorf("显式 ID 被改写 = %q", second.ID)
	}
	if !second.Timestamp.Equal(stamp) {
		t.Errorf("显式 Timestamp 被改写 = %v", second.Timestamp)
	}
	if second.Priority != PriorityCritical {
		t.Errorf("显式 Priority = %v, want 保留 critical", second.Priority)
	}
	if second.MaxRetries != 1 {
		t.Errorf("显式 MaxRetries = %d, want 保留 1", second.MaxRetries)
	}

	if err := d.Publish(nil); err == nil {
		t.Error("Publish(nil) = nil error, want 报错")
	}
}

func TestDispatcherOptionsNormalizeZeroValues(t *testing.T) {
	d := NewDispatcher(DispatcherOptions{})
	defer d.Shutdown()

	c := &recConsumer{id: "buf"}
	d.Subscribe(c)
	for i := 0; i < 50; i++ {
		_ = d.Publish(newEvt(EventType("info"), i))
	}
	waitFor(t, "50 events through a default-sized buffer", func() bool { return c.count() == 50 })

	if got := d.defaultMaxRetries; got != 3 {
		t.Errorf("defaultMaxRetries = %d, want 3", got)
	}
	if got := d.perConsumerBuf; got != 1000 {
		t.Errorf("perConsumerBuf = %d, want 1000", got)
	}
	neg := NewDispatcher(DispatcherOptions{BufferSize: -5, MaxRetries: -1})
	defer neg.Shutdown()
	if neg.perConsumerBuf != 1000 || neg.defaultMaxRetries != 3 {
		t.Errorf("负值未归一: buf=%d retries=%d", neg.perConsumerBuf, neg.defaultMaxRetries)
	}
}

func TestDispatcherBuffersArePerConsumer(t *testing.T) {
	d := NewMessageDispatcher(8)
	defer d.Shutdown()

	blocked := &gateConsumer{id: "slow", gate: make(chan struct{})}
	fast := &recConsumer{id: "fast"}
	d.Subscribe(blocked)
	d.Subscribe(fast)

	for i := 0; i < 8; i++ {
		_ = d.Publish(newEvt(EventType("info"), i))
	}
	waitFor(t, "fast consumer to receive all 8", func() bool { return fast.count() == 8 })
	if got := fast.count(); got != 8 {
		t.Errorf("健康订阅者只收到 %d/8 条, want 全部（另一个订阅者卡住不该波及它）", got)
	}

	close(blocked.gate)
	waitFor(t, "blocked consumer to drain its own queue", func() bool { return blocked.count() >= 1 })
	if got := blocked.count(); got == 0 {
		t.Error("卡住的订阅者解开后一条都没收到")
	}
	if got := fast.count(); got != 8 {
		t.Errorf("慢订阅者解开之后，健康订阅者变成 %d/8, want 仍是 8", got)
	}
}

func TestCriticalEventSurvivesFullNormalQueue(t *testing.T) {
	d := NewMessageDispatcher(1)
	defer d.Shutdown()

	blocked := &gateConsumer{id: "blocked", gate: make(chan struct{})}
	d.Subscribe(blocked)

	for i := 0; i < 200; i++ {
		_ = d.Publish(newEvt(EventType("info"), i))
	}

	for i := 0; i < 20; i++ {
		_ = d.Publish(newEvt(EventType("user_help_needed"), i))
	}

	close(blocked.gate)
	waitFor(t, "all 20 critical events to arrive", func() bool {
		blocked.mu.Lock()
		defer blocked.mu.Unlock()
		n := 0
		for _, e := range blocked.got {
			if e.Type == EventType("user_help_needed") {
				n++
			}
		}
		return n == 20
	})

	blocked.mu.Lock()
	defer blocked.mu.Unlock()
	if len(blocked.got) == 220 {
		t.Error("普通事件一条没丢 —— 满载路径没有被走到")
	}
}

func TestCriticalBypassDropsOldestOverLimit(t *testing.T) {
	d := NewMessageDispatcher(1)
	defer d.Shutdown()

	blocked := &signalGateConsumer{id: "blocked", gate: make(chan struct{}), started: make(chan struct{})}
	d.Subscribe(blocked)

	_ = d.Publish(newEvt(EventType("user_help_needed"), 0))
	select {
	case <-blocked.started:
	case <-time.After(3 * time.Second):
		t.Fatal("消费 goroutine 没有进入第一条关键事件")
	}
	const total = criticalBypassLimit + 50
	for i := 1; i < total; i++ {
		_ = d.Publish(newEvt(EventType("user_help_needed"), i))
	}

	close(blocked.gate)
	waitFor(t, "blocked consumer to finish draining", func() bool {
		blocked.mu.Lock()
		defer blocked.mu.Unlock()
		return len(blocked.got) >= criticalBypassLimit
	})

	blocked.mu.Lock()
	defer blocked.mu.Unlock()
	if len(blocked.got) != criticalBypassLimit+1 {
		t.Fatalf("收到 %d 条, want %d（在途 1 条 + 旁路保住的 %d 条）",
			len(blocked.got), criticalBypassLimit+1, criticalBypassLimit)
	}
	if first, _ := blocked.got[1].Content.(int); first != total-criticalBypassLimit {
		t.Errorf("旁路首条 = %d, want %d（drop-oldest 保新弃旧）", first, total-criticalBypassLimit)
	}
}

func TestRegistrationAfterShutdownIsIgnored(t *testing.T) {
	d := NewMessageDispatcher(8)
	d.Shutdown()

	c := &recConsumer{id: "late"}
	d.Subscribe(c)
	leg := &legacyConsumer{}
	d.RegisterConsumer(leg)

	_ = d.Publish(newEvt(EventType("info"), "x"))
	if err := d.Publish(newEvt(EventType("info"), "y")); err != nil {
		t.Errorf("Publish after shutdown 返回错误 %v, want nil（丢弃是合法收尾）", err)
	}
	time.Sleep(50 * time.Millisecond)
	if c.count() != 0 || leg.count() != 0 {
		t.Errorf("Shutdown 后注册的消费者收到了事件: new=%d legacy=%d, want 0/0", c.count(), leg.count())
	}
	if n := len(d.entries); n != 0 {
		t.Errorf("entries = %d, want 0（注册被拒绝而不是留下一个没有 goroutine 的条目）", n)
	}
}

func TestShutdownDrainsCriticalBypass(t *testing.T) {
	d := NewMessageDispatcher(4)
	c := &recConsumer{id: "drain-crit"}
	d.Subscribe(c)

	for i := 0; i < 30; i++ {
		_ = d.Publish(newEvt(EventType("user_help_response"), i))
	}
	d.Shutdown()

	if got := c.count(); got != 30 {
		t.Fatalf("Shutdown 后排空只交付了 %d/30 条关键事件", got)
	}
	snap := c.snapshot()
	for i, e := range snap {
		if v, _ := e.Content.(int); v != i {
			t.Fatalf("关键事件顺序在收尾时被打破: index %d → %#v", i, e.Content)
		}
	}
}

func TestDropWarningIsRateLimited(t *testing.T) {
	h := &countHandler{}
	prev := slog.Default()
	slog.SetDefault(slog.New(h))
	t.Cleanup(func() { slog.SetDefault(prev) })

	d := NewMessageDispatcher(1)
	blocked := &gateConsumer{id: "blocked", gate: make(chan struct{})}
	d.Subscribe(blocked)

	for i := 0; i < 500; i++ {
		_ = d.Publish(newEvt(EventType("ai_chunk"), i))
	}
	h.mu.Lock()
	drops := h.dropped
	h.mu.Unlock()

	close(blocked.gate)
	d.Shutdown()

	if drops == 0 {
		t.Fatal("队列满载却没有一条丢弃日志 —— 丢弃路径静默失效")
	}
	if drops > 5 {
		t.Errorf("丢弃日志 %d 条, want 限频后是个位数（500 次丢弃）", drops)
	}
}

type countHandler struct {
	mu      sync.Mutex
	dropped int
}

func (h *countHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *countHandler) Handle(_ context.Context, r slog.Record) error {
	if strings.Contains(r.Message, "queue full, event dropped") {
		h.mu.Lock()
		h.dropped++
		h.mu.Unlock()
	}
	return nil
}

func (h *countHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *countHandler) WithGroup(string) slog.Handler      { return h }

// ---------- Publisher ----------

func TestPublisherSetDispatcherTakesEffect(t *testing.T) {
	first := NewMessageDispatcher(8)
	second := NewMessageDispatcher(8)

	a := &recConsumer{id: "on-first"}
	b := &recConsumer{id: "on-second"}
	first.Subscribe(a)
	second.Subscribe(b)

	p := NewMessagePublisher(first)
	if err := p.Publish("info", "1", "src"); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	p.SetDispatcher(second)
	if err := p.Publish("info", "2", "src"); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	waitFor(t, "first dispatcher got exactly one", func() bool { return a.count() == 1 })
	waitFor(t, "second dispatcher got exactly one", func() bool { return b.count() == 1 })

	if got := a.snapshot()[0]; got.Source != "src" || got.Content != "1" {
		t.Errorf("第一条事件 = %+v, want Source=src Content=1", got)
	}
	if got := b.snapshot()[0]; got.Content != "2" {
		t.Errorf("重指之后的事件 = %+v, want Content=2", got)
	}

	first.Shutdown()
	second.Shutdown()
}

func TestPublisherWithMetadata(t *testing.T) {
	d := NewMessageDispatcher(8)
	defer d.Shutdown()

	c := &recConsumer{id: "meta"}
	d.Subscribe(c)

	p := NewMessagePublisher(d)
	md := map[string]interface{}{"request_id": "r-9", "tool": "run_bash"}
	if err := p.PublishWithMetadata("user_help_needed", "content", "coding", md); err != nil {
		t.Fatalf("PublishWithMetadata: %v", err)
	}
	waitFor(t, "metadata event", func() bool { return c.count() == 1 })

	got := c.snapshot()[0]
	if got.Type != EventType("user_help_needed") || got.Source != "coding" {
		t.Errorf("事件形状 = %+v", got)
	}
	if rid, _ := got.Metadata["request_id"].(string); rid != "r-9" {
		t.Errorf("Metadata = %v, want 原样带上 request_id", got.Metadata)
	}
}

func TestPublisherNilDispatcherIsNoOp(t *testing.T) {
	p := NewMessagePublisher(nil)
	if err := p.Publish("info", "x", "src"); err != nil {
		t.Errorf("Publish with nil dispatcher = %v, want nil", err)
	}
	if err := p.PublishWithMetadata("info", "x", "src", nil); err != nil {
		t.Errorf("PublishWithMetadata with nil dispatcher = %v, want nil", err)
	}
	d := NewMessageDispatcher(4)
	defer d.Shutdown()
	d.PublishCompat(nil)
}
