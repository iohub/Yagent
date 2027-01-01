package agents

//
//

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"yagent/internal/llm"
	"yagent/internal/pause"
	"yagent/internal/tools"
)

const codingSystemPrompt = "Autonomous software engineering agent. You own the file system."

type stepBlocker struct {
	ad      *tools.Adapter
	started chan struct{}
	release chan struct{}
	once    sync.Once
	calls   int
	mu      sync.Mutex
}

func newStepBlockingAdapter(t *testing.T) *stepBlocker {
	t.Helper()
	b := &stepBlocker{started: make(chan struct{}), release: make(chan struct{})}
	b.ad = tools.NewAdapter("slow_tool", "blocks until released", func(ctx context.Context, _ map[string]interface{}) (interface{}, error) {
		b.mu.Lock()
		b.calls++
		n := b.calls
		b.mu.Unlock()
		if n == 1 {
			b.once.Do(func() { close(b.started) })
			select {
			case <-b.release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return "first-batch-committed", nil
		}
		return "second-call", nil
	})
	return b
}

func TestPauseStopsAtStepBoundary(t *testing.T) {
	g := pause.NewGate()
	ctx := pause.WithGate(context.Background(), g)
	blocker := newStepBlockingAdapter(t)

	engine := newScripted(map[string][]scriptStep{
		"coding": {
			toolCallStep("slow_tool", map[string]interface{}{}),
			toolCallStep("slow_tool", map[string]interface{}{}),
		},
	})

	done := make(chan error, 1)
	go func() {
		_, err := RunAgentLoop(ctx, ExecutorConfig{
			SystemPrompt: codingSystemPrompt,
			UserInput:    "run the slow tool twice",
			Surface:      tools.NewSurfaceFromAdapters("test-agent", blocker.ad),
			LLM:          engine,
			MaxSteps:     6,
			AgentName:    "coding",
		})
		done <- err
	}()

	<-blocker.started
	g.Pause("/pause")
	close(blocker.release)

	waitUntil(t, "loop parked at the step boundary", func() bool { return g.Blocked() })

	if calls := len(engine.CallsFor("coding")); calls != 1 {
		t.Fatalf("暂停后又发起了 %d 次 LLM 调用：闸门没落在 step 边界上", calls)
	}
	if blocker.calls != 1 {
		t.Fatalf("slow_tool 被调了 %d 次，暂停越过 step 边界多跑了一步", blocker.calls)
	}

	g.Resume()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("恢复后 RunAgentLoop 返回错误：%v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Resume 之后循环没有跑完")
	}

	calls := engine.CallsFor("coding")
	if len(calls) < 2 {
		t.Fatalf("恢复后只有 %d 次调用，没有接着往下跑", len(calls))
	}
	if text := messagesText(calls[1].Messages); !strings.Contains(text, "first-batch-committed") {
		t.Errorf("恢复后的调用里没有已提交的工具结果：\n%s", truncateForFailure(text))
	}
}

type holdFirstCall struct {
	inner   llm.Engine
	entered chan struct{}
	hold    chan struct{}
	calls   int
	mu      sync.Mutex
	once    sync.Once
}

func (h *holdFirstCall) GenerateContent(ctx context.Context, messages []llm.Message, tools []llm.ToolDef, opts *llm.CallOptions) (*llm.Response, error) {
	h.mu.Lock()
	h.calls++
	first := h.calls == 1
	h.mu.Unlock()
	if first {
		h.once.Do(func() { close(h.entered) })
		select {
		case <-h.hold:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return h.inner.GenerateContent(ctx, messages, tools, opts)
}

func (h *holdFirstCall) Model() string { return h.inner.Model() }

func (h *holdFirstCall) CloseIdleConnections() { h.inner.CloseIdleConnections() }

func TestPauseMidDelegationKeepsTheDelegationWhole(t *testing.T) {
	workDir := t.TempDir()
	g := pause.NewGate()
	ctx := pause.WithGate(context.Background(), g)

	engine := newScripted(map[string][]scriptStep{
		"director": {
			toolCallStep("delegate_coding", map[string]interface{}{"task": "跑一次慢调用"}),
			fixed(textResponse("任务完成")),
		},
		"coding": {
			fixed(makeToolCallResponse("list_dir", `{"dir_path": ".", "max_depth": 3}`)),
			fixed(makeTextThenExitResponse("coding 交付：批次已提交")),
		},
	})

	director := newFullChainDirector(t, workDir, engine)
	held := &holdFirstCall{
		inner:   engine,
		entered: make(chan struct{}),
		hold:    make(chan struct{}),
	}
	director.CodingAgent.LLM = held

	done := make(chan error, 1)
	go func() {
		_, err := director.Run(ctx, "让 coding 停一下")
		done <- err
	}()

	<-held.entered

	g.Pause("/pause")
	close(held.hold)

	waitUntil(t, "coding parked at the step boundary", func() bool { return g.Blocked() })
	if calls := len(engine.CallsFor("coding")); calls != 1 {
		t.Fatalf("暂停后 Coding 又发起了 %d 次 LLM 调用：闸门没有拦住", calls)
	}

	g.Resume()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("恢复后 Director.Run 返回错误：%v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("恢复后 Director 没有跑完")
	}

	calls := engine.CallsFor("director")
	if len(calls) < 2 {
		t.Fatalf("Director 只被调用 %d 次，委派结果没有回到上下文", len(calls))
	}
	text := messagesText(calls[len(calls)-1].Messages)
	if strings.Contains(text, "context canceled") {
		t.Errorf("恢复后的委派里混进了取消文本（§2 R1 的降级又出现了）：\n%s", truncateForFailure(text))
	}
	if !strings.Contains(text, "coding 交付") {
		tail := text
		if r := []rune(tail); len(r) > 1600 {
			tail = "…" + string(r[len(r)-1600:])
		}
		t.Errorf("委派的真实结果没有回到 Director 上下文：\n%s\n识别到的 Agent：%s",
			tail, seenAgents(engine))
	}
}
