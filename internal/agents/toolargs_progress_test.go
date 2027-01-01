package agents

import (
	"context"
	"testing"
	"time"

	"yagent/internal/llm"
)

func restoreToolArgsProgressInterval(t *testing.T, d time.Duration) {
	t.Helper()
	old := toolArgsProgressInterval
	toolArgsProgressInterval = d
	t.Cleanup(func() { toolArgsProgressInterval = old })
}

type argsDrippingEngine struct {
	chunks [][]byte
	hold   time.Duration
	calls  int
}

func (e *argsDrippingEngine) GenerateContent(ctx context.Context, _ []llm.Message, _ []llm.ToolDef, opts *llm.CallOptions) (*llm.Response, error) {
	e.calls++
	if e.calls == 1 && opts != nil && opts.OnToolArgsDelta != nil {
		for _, c := range e.chunks {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(e.hold):
			}
			opts.OnToolArgsDelta(0, len(c))
		}
	}
	return &llm.Response{Choices: []llm.Choice{{Content: "done"}}}, nil
}

func (e *argsDrippingEngine) Model() string         { return "dripping-model" }
func (e *argsDrippingEngine) CloseIdleConnections() {}

func TestStartToolArgsProgressWithoutPublisher(t *testing.T) {
	opts := &llm.CallOptions{}
	stop := startToolArgsProgress(context.Background(), opts, nil, "Coding-Agent")
	if opts.OnToolArgsDelta != nil {
		t.Error("Publisher 为 nil 时不该挂 OnToolArgsDelta")
	}
	if stop == nil {
		t.Fatal("stop 不该是 nil（调用方会 defer 它）")
	}
	stop()
	stop()

}

func TestRunAgentLoopPublishesToolArgsProgress(t *testing.T) {
	restoreToolArgsProgressInterval(t, 10*time.Millisecond)

	pub := &spyPublisher{}
	engine := &argsDrippingEngine{
		chunks: [][]byte{
			[]byte(`{"summary":"`),
			[]byte(`aaaa`),
			[]byte(`bbbb`),
			[]byte(`"}`),
		},
		hold: 20 * time.Millisecond,
	}

	cfg := ExecutorConfig{
		SystemPrompt: "You are a test agent.",
		UserInput:    "generate a very long tool argument",
		LLM:          engine,
		MaxSteps:     1,
		StopOnFinish: true,
		AgentName:    "Coding-Agent",
		Publisher:    pub,
	}
	if _, err := RunAgentLoop(context.Background(), cfg); err != nil {
		t.Fatalf("RunAgentLoop: %v", err)
	}

	if engine.calls == 0 {
		t.Fatal("引擎一次都没被调用，用例没跑到被测分支")
	}

	var (
		found   bool
		maxByte int64
	)
	for _, e := range pub.snapshot() {
		if e.evType != llm.ToolArgsProgressEventType {
			continue
		}
		m, ok := e.content.(map[string]interface{})
		if !ok {
			t.Fatalf("status_update payload 类型 = %T, want map[string]interface{}", e.content)
		}
		if m["phase"] != llm.ToolArgsProgressPhase {
			continue
		}
		if _, ok := m["elapsed_ms"].(int64); !ok {
			t.Errorf("elapsed_ms = %v, want int64 毫秒", m["elapsed_ms"])
		}
		b, _ := m["bytes"].(int64)
		if b <= 0 {
			t.Errorf("bytes = %v, want > 0", m["bytes"])
		}
		if b > maxByte {
			maxByte = b
		}
		found = true
	}
	if !found {
		t.Fatal("参数生成期间没有发布 phase=tool_args 的 status_update")
	}
	if first := int64(len(engine.chunks[0])); maxByte <= first {
		t.Errorf("最大累计字节 = %d，want > 第一片的 %d（累计值没接上分片）", maxByte, first)
	}
}
