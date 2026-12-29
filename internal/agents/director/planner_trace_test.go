package director

// planner_trace_test.go — 设计文档 §7 #8 的接线闸门：trace 坐标要在主循环的入口绑一次，
// 之后整条循环 Publish 的事件都自动带上它。
//
// 为什么值得单独一条：publish 盖章那半边在 internal/messaging 有自己的单测，但
// "Planner 有没有真的把 telemetry.TraceID(ctx) 递到 publisher 上"只能在这里测 ——
// Publisher 是 EventBus 窄接口，绑定走的是能力断言（SetTraceID），断言写错了类型名
// 不会编译不过，只会静默地一条 trace 都带不上。

import (
	"context"
	"sync"
	"testing"
	"time"

	"yagent/internal/memory"
	"yagent/internal/messaging"
	"yagent/internal/telemetry"
)

// traceEventSink 记下事件总线上的每一条事件（Types 为 nil → 订阅全部）。
type traceEventSink struct {
	mu   sync.Mutex
	seen []*messaging.Event
}

func (c *traceEventSink) ID() string                   { return "planner-trace-sink" }
func (c *traceEventSink) Types() []messaging.EventType { return nil }
func (c *traceEventSink) Consume(_ context.Context, e *messaging.Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen = append(c.seen, e)
	return nil
}

func (c *traceEventSink) snapshot() []*messaging.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*messaging.Event(nil), c.seen...)
}

func TestPlannerRunStampsTaskTraceIDOnPublisher(t *testing.T) {
	// 本包 TestMain 把遥测默认关掉（YAGENT_TELEMETRY=off）；Init 的显式字段优先于环境变量，
	// 所以这里能拿到真 span。Dir 指到 t.TempDir()，绝不写开发者真实的 ~/.yagent。
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: t.TempDir()}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	defer func() { _ = telemetry.Shutdown(context.Background()) }()

	d := messaging.NewMessageDispatcher(64)
	defer d.Shutdown()
	sink := &traceEventSink{}
	d.Subscribe(sink)
	pub := messaging.NewMessagePublisher(d)

	eng := &fakePlannerLLM{steps: []fakeLLMStep{
		{resp: toolCallResp("call-exit", "agent_exit", `{"reason":"done"}`)},
	}}
	p := newTestPlanner(5, newState(false), eng, &fakePlannerTools{}, pub, nil)

	if _, err := p.Run(context.Background(), PlanInput{
		Input: "TRACE_TASK",
		Mem:   memory.NewConversationMemory(300),
	}); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	// 事件是异步投递的（每条订阅一个 goroutine），等到至少看得见一条再断言。
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && len(sink.snapshot()) == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	events := sink.snapshot()
	if len(events) == 0 {
		t.Fatal("主循环一条事件都没发出来")
	}

	// 一次 task 一条 trace：所有事件必须带同一个 trace_id（Root span 在 Run 里起，
	// 所以这个值只能来自 Run 的 ctx，不可能是调用方预先塞的）。
	traced := map[string]int{}
	unstamped := 0
	for _, e := range events {
		if e.TraceID == "" {
			unstamped++
			continue
		}
		traced[e.TraceID]++
	}
	if unstamped > 0 {
		t.Errorf("有 %d/%d 条事件没带 trace_id（publish 落点应统一盖章）", unstamped, len(events))
	}
	if len(traced) != 1 {
		t.Fatalf("事件覆盖了 %d 条 trace（want 1）：%v", len(traced), traced)
	}
	for id := range traced {
		if len(id) != 32 {
			t.Errorf("trace_id = %q（want 32 位 hex，来自 telemetry 的 span）", id)
		}
	}
}
