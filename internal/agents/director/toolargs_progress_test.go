package director

import (
	"context"
	"sync"
	"testing"
	"time"

	"yagent/internal/llm"
)

// progressPub 是线程安全的记录器：进度上报来自独立的 goroutine，capturePublisher
// 没有锁，用它读会在 -race 下报数据竞争。
type progressPub struct {
	mu       sync.Mutex
	events   []string
	payloads []map[string]interface{}
}

func (p *progressPub) Publish(event string, content interface{}, _ string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, event)
	if m, ok := content.(map[string]interface{}); ok {
		p.payloads = append(p.payloads, m)
	}
	return nil
}

func (p *progressPub) PublishWithMetadata(event string, content interface{}, _ string, _ map[string]interface{}) error {
	return p.Publish(event, content, "")
}

func (p *progressPub) snapshot() ([]string, []map[string]interface{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.events...), append([]map[string]interface{}(nil), p.payloads...)
}

// Director 侧同样要在「模型生成长工具参数」期间发 status_update（与子 Agent 侧同形）：
// 否则 Director 那一步静默时整条链上没人知道它在动。
func TestStartToolArgsProgressPublishesStatusUpdate(t *testing.T) {
	old := toolArgsProgressInterval
	toolArgsProgressInterval = 5 * time.Millisecond
	t.Cleanup(func() { toolArgsProgressInterval = old })

	pub := &progressPub{}
	opts := &llm.CallOptions{}
	stop := startToolArgsProgress(context.Background(), opts, pub, "director")
	if opts.OnToolArgsDelta == nil {
		t.Fatal("opts.OnToolArgsDelta 没挂上")
	}
	opts.OnToolArgsDelta(0, 4096)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		events, _ := pub.snapshot()
		if len(events) > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	if opts.OnToolArgsDelta != nil {
		t.Error("stop 之后 opts.OnToolArgsDelta 必须摘回 nil")
	}

	events, payloads := pub.snapshot()
	if len(events) == 0 {
		t.Fatal("参数生成期间没有发布 status_update")
	}
	if events[0] != llm.ToolArgsProgressEventType {
		t.Errorf("事件名 = %q, want %q", events[0], llm.ToolArgsProgressEventType)
	}
	p := payloads[0]
	if p["phase"] != llm.ToolArgsProgressPhase {
		t.Errorf("phase = %v, want %q", p["phase"], llm.ToolArgsProgressPhase)
	}
	if b, _ := p["bytes"].(int64); b != 4096 {
		t.Errorf("bytes = %v, want 4096", p["bytes"])
	}
	if p["agent"] != "director" {
		t.Errorf("agent = %v, want director", p["agent"])
	}
}

// Director 的 Publisher 可以是 nil（测试替身不带总线）：那时什么都不起，也不该炸。
func TestStartToolArgsProgressNilPublisher(t *testing.T) {
	opts := &llm.CallOptions{}
	stop := startToolArgsProgress(context.Background(), opts, nil, "director")
	if opts.OnToolArgsDelta != nil {
		t.Error("Publisher 为 nil 时不该挂 OnToolArgsDelta")
	}
	if stop == nil {
		t.Fatal("stop 不该是 nil")
	}
	stop()
	stop() // 幂等
}
