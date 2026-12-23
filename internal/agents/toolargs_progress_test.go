package agents

import (
	"context"
	"testing"
	"time"

	"yagent/internal/llm"
)

// restoreToolArgsProgressInterval 把「工具参数生成期」的进度上报间隔临时调短（生产值 2s），
// 让「期间有没有 status_update」在一秒内可观测。恢复交给 t.Cleanup，与 restoreToolTimeout 同风格。
func restoreToolArgsProgressInterval(t *testing.T, d time.Duration) {
	t.Helper()
	old := toolArgsProgressInterval
	toolArgsProgressInterval = d
	t.Cleanup(func() { toolArgsProgressInterval = old })
}

// argsDrippingEngine 模拟「模型正在生成长工具参数」：整个 GenerateContent 期间一片正文
// 都不发（StreamHandler 收不到东西），唯一的动静就是 OnToolArgsDelta 的分片。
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

// 没有 Publisher 时不该挂回调：没有收件人就没有上报的意义。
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
	stop() // 幂等
}

// 端到端：真实 RunAgentLoop 跑一个「只吐参数分片、不发正文」的引擎，期间必须能看到
// status_update(phase=tool_args) 且字节数是累加的 —— 否则界面上那段时间完全静默，
// 与卡死无法区分。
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
		// elapsed_ms 也要在：它是「事件真的在动」的第二个证据（TUI 侧用渲染期时间）。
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
	// 上报的是累计值：必须长过第一片（= 12 字节），否则说明累加器没接上分片。
	if first := int64(len(engine.chunks[0])); maxByte <= first {
		t.Errorf("最大累计字节 = %d，want > 第一片的 %d（累计值没接上分片）", maxByte, first)
	}
}
