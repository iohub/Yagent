package tools

import (
	"context"
	"errors"
	"strings"
	"testing"

	"yagent/internal/llm"
)

type microAgentMockEngine struct {
	gotMessages []llm.Message
	gotTools    []llm.ToolDef
	gotOpts     *llm.CallOptions
	calls       int

	choice llm.Choice
	err    error
}

func (m *microAgentMockEngine) GenerateContent(ctx context.Context, messages []llm.Message, tools []llm.ToolDef, opts *llm.CallOptions) (*llm.Response, error) {
	m.calls++
	m.gotMessages = messages
	m.gotTools = tools
	m.gotOpts = opts
	if m.err != nil {
		return nil, m.err
	}
	c := m.choice
	if c.Content == "" {
		c.Content = "micro agent answer"
	}
	return &llm.Response{Choices: []llm.Choice{c}}, nil
}

func (m *microAgentMockEngine) Model() string         { return "micro-agent-mock-model" }
func (m *microAgentMockEngine) CloseIdleConnections() {}

func TestMicroAgentTool_Execute_BuildsMessages(t *testing.T) {
	engine := &microAgentMockEngine{}
	tool := NewMicroAgentTool(engine)

	got, err := tool.Execute(context.Background(), map[string]interface{}{
		"system_prompt": "you are a focused sub-agent",
		"task":          "summarize the failure",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	if engine.calls != 1 {
		t.Fatalf("calls = %d, want 1", engine.calls)
	}
	if len(engine.gotMessages) != 2 {
		t.Fatalf("messages = %d, want 2", len(engine.gotMessages))
	}
	if sys := engine.gotMessages[0]; sys.Role != llm.RoleSystem || sys.Content != "you are a focused sub-agent" {
		t.Errorf("first message = %+v, want system prompt 原样透传", sys)
	}
	if user := engine.gotMessages[1]; user.Role != llm.RoleUser || user.Content != "summarize the failure" {
		t.Errorf("second message = %+v, want user 任务原样透传", user)
	}
	if len(engine.gotTools) != 0 {
		t.Errorf("tools = %d, want 0（micro_agent 是裸 LLM 调用）", len(engine.gotTools))
	}

	if got != "micro agent answer" {
		t.Errorf("result = %q, want %q", got, "micro agent answer")
	}
}

func TestMicroAgentTool_Execute_StreamHandlerForwarded(t *testing.T) {
	engine := &microAgentMockEngine{}
	tool := NewMicroAgentTool(engine)

	chunks := make(chan []byte, 8)
	tool.StreamHandler = func(ctx context.Context, chunk []byte) error {
		chunks <- chunk
		return nil
	}

	if _, err := tool.Execute(context.Background(), map[string]interface{}{
		"system_prompt": "sys",
		"task":          "task",
	}); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	if engine.gotOpts == nil || engine.gotOpts.StreamHandler == nil {
		t.Fatal("StreamHandler should be forwarded via CallOptions")
	}
	if err := engine.gotOpts.StreamHandler(context.Background(), []byte("x")); err != nil {
		t.Fatalf("forwarded StreamHandler: %v", err)
	}
	select {
	case c := <-chunks:
		if string(c) != "x" {
			t.Errorf("chunk = %q, want %q", string(c), "x")
		}
	default:
		t.Error("handler not invoked")
	}

	engine2 := &microAgentMockEngine{}
	plain := NewMicroAgentTool(engine2)
	if _, err := plain.Execute(context.Background(), map[string]interface{}{
		"system_prompt": "sys",
		"task":          "task",
	}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if engine2.gotOpts == nil {
		t.Fatal("CallOptions should be non-nil（与 design/deepthinking 同形）")
	}
	if engine2.gotOpts.StreamHandler != nil {
		t.Error("StreamHandler should be nil when not set")
	}
	if engine2.gotOpts.MaxTokens != 0 || engine2.gotOpts.Temperature != 0 ||
		engine2.gotOpts.ReasoningEffort != "" || engine2.gotOpts.AgentName != "" ||
		engine2.gotOpts.OnToolArgsDelta != nil {
		t.Errorf("未设置 handler 时 CallOptions 只该是零值，实得 %+v", *engine2.gotOpts)
	}
}

func TestMicroAgentTool_Execute_ReturnsContentWithNotice(t *testing.T) {
	engine := &microAgentMockEngine{choice: llm.Choice{
		Content:      "half an answer",
		FinishReason: llm.FinishLength,
	}}
	tool := NewMicroAgentTool(engine)

	got, err := tool.Execute(context.Background(), map[string]interface{}{
		"system_prompt": "sys",
		"task":          "task",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	want := (llm.Choice{Content: "half an answer", FinishReason: llm.FinishLength}).ContentWithNotice()
	if got != want {
		t.Errorf("result = %q, want %q", got, want)
	}
	if got == "half an answer" {
		t.Error("截断的答案必须带提示，不能原样返回")
	}
}

func TestMicroAgentTool_Execute_ValidatesParams(t *testing.T) {
	cases := map[string]map[string]interface{}{
		"缺 system_prompt": {"task": "t"},
		"空 system_prompt": {"system_prompt": "", "task": "t"},
		"system_prompt 非字符串": {
			"system_prompt": 42,
			"task":          "t",
		},
		"缺 task":    {"system_prompt": "s"},
		"空 task":    {"system_prompt": "s", "task": ""},
		"task 非字符串": {"system_prompt": "s", "task": 3.14},
	}
	for name, params := range cases {
		t.Run(name, func(t *testing.T) {
			engine := &microAgentMockEngine{}
			tool := NewMicroAgentTool(engine)
			if _, err := tool.Execute(context.Background(), params); err == nil {
				t.Fatal("expected error")
			}
			if engine.calls != 0 {
				t.Errorf("LLM should not be called: calls = %d", engine.calls)
			}
		})
	}
}

func TestMicroAgentTool_Execute_WrapsEngineError(t *testing.T) {
	base := errors.New("boom")
	engine := &microAgentMockEngine{err: base}
	tool := NewMicroAgentTool(engine)

	_, err := tool.Execute(context.Background(), map[string]interface{}{
		"system_prompt": "sys",
		"task":          "task",
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if !errors.Is(err, base) {
		t.Errorf("error %v 未保留底层错误链", err)
	}
	if !strings.HasPrefix(err.Error(), "micro_agent LLM call failed: ") {
		t.Errorf("error = %q, want 前缀 %q", err.Error(), "micro_agent LLM call failed: ")
	}
}
