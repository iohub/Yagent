package app

import (
	"context"
	"sync"
	"testing"
	"time"

	"yagent/internal/messaging"
)

// aiChunkTestConsumer 走旧式 MessageConsumer 适配路径收事件 —— 与 TUI 同一条路，
// 所以它看到的 From 就是 TUI 在 ai_chunk 分支里用的那个字段（dispatcher 把 Source 映射成 From）。
type aiChunkTestConsumer struct {
	mu     sync.Mutex
	events []*messaging.MessageEvent
}

func (c *aiChunkTestConsumer) Consume(evt *messaging.MessageEvent) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, evt)
	return nil
}

func (c *aiChunkTestConsumer) snapshot() []*messaging.MessageEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := make([]*messaging.MessageEvent, len(c.events))
	copy(cp, c.events)
	return cp
}

// waitAIChunkEvent 轮询等待 ai_chunk 事件到齐（50ms 间隔，总超时 3s），不裸 sleep。
func waitAIChunkEvent(t *testing.T, c *aiChunkTestConsumer, want int) []*messaging.MessageEvent {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if got := c.snapshot(); len(got) >= want {
			return got
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %d ai_chunk events, got %d", want, len(c.snapshot()))
	return nil
}

// aiChunkStreamHandler 是 deepthinking / design / micro_agent 三处工具流式唯一的产出点：
// 抽取之后三条链路的既有形状（事件类型、载荷键、agent 名、From 名）必须逐字不变。
// From 尤其不能漂：TUI 按它建流式条目，并在该工具的 tool_call_result 上按同名收尾
// （internal/tui/tui_update_tasks.go 的 finalizeStreamingEntryForTool）。
func TestAIChunkStreamHandler_PublishesPerToolName(t *testing.T) {
	for _, name := range []string{"deepthinking", "design", "micro_agent"} {
		t.Run(name, func(t *testing.T) {
			dispatcher := messaging.NewMessageDispatcher(16)
			t.Cleanup(dispatcher.Shutdown)
			consumer := &aiChunkTestConsumer{}
			dispatcher.RegisterConsumer(consumer)
			publisher := messaging.NewMessagePublisher(dispatcher)

			h := aiChunkStreamHandler(publisher, name)
			if h == nil {
				t.Fatal("publisher 非 nil 时 handler 必须可用，否则工具会退回非流式")
			}

			// 空 chunk 不发布（否则界面上会凭空多出一条空流式条目）
			if err := h(context.Background(), nil); err != nil {
				t.Fatalf("empty chunk: %v", err)
			}
			if err := h(context.Background(), []byte("")); err != nil {
				t.Fatalf("zero-len chunk: %v", err)
			}
			if got := consumer.snapshot(); len(got) != 0 {
				t.Fatalf("空 chunk 不应发布事件，实得 %d 条", len(got))
			}

			if err := h(context.Background(), []byte("hello")); err != nil {
				t.Fatalf("chunk: %v", err)
			}
			events := waitAIChunkEvent(t, consumer, 1)
			evt := events[0]

			if evt.Type != "ai_chunk" {
				t.Errorf("Type = %q, want %q", evt.Type, "ai_chunk")
			}
			if evt.From != name {
				t.Errorf("From = %q, want %q（TUI 用它建槽并收尾）", evt.From, name)
			}
			content, ok := evt.Content.(map[string]interface{})
			if !ok {
				t.Fatalf("Content 类型 = %T, want map[string]interface{}", evt.Content)
			}
			if content["content"] != "hello" {
				t.Errorf("content = %v, want %q", content["content"], "hello")
			}
			if content["agent"] != name {
				t.Errorf("agent = %v, want %q", content["agent"], name)
			}
		})
	}
}

// publisher 为 nil（未装配总线）时必须返回 nil：抽取前是 "if publisher != nil 才赋值"，
// 现在赋值无条件进行，所以 nil 只能由这里返回 nil 来表达，否则工具会开流式却没处发。
func TestAIChunkStreamHandler_NilPublisherYieldsNilHandler(t *testing.T) {
	if h := aiChunkStreamHandler(nil, "micro_agent"); h != nil {
		t.Errorf("nil publisher 应返回 nil handler，实得非 nil")
	}
}
