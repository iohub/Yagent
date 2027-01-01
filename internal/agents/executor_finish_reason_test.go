package agents

import (
	"context"
	"errors"
	"strings"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/tools"
)

func TestRunAgentLoop_NoChoiceResponseIsError(t *testing.T) {
	mock := &mockLLM{responses: []*llm.Response{{}}}
	cfg := ExecutorConfig{
		SystemPrompt: "You are a test agent.",
		UserInput:    "say something",
		Surface:      tools.NewSurfaceFromAdapters("test-agent", newFastAdapter("echo", "echo back", "ECHOED")),
		LLM:          mock,
		MaxSteps:     2,
		AgentName:    "no-choice",
	}

	_, err := RunAgentLoop(context.Background(), cfg)
	if err == nil {
		t.Fatal("零 choice 的响应被当成成功（旧形状是在这里 resp.Choices[0] 崩掉）")
	}
	if !errors.Is(err, llm.ErrEmptyCompletion) {
		t.Errorf("err = %v, want errors.Is(llm.ErrEmptyCompletion)", err)
	}
}

func TestRunAgentLoop_TruncatedTurnCarriesNotices(t *testing.T) {
	mock := &mockLLM{responses: []*llm.Response{
		{Choices: []llm.Choice{{
			Content:      "写到一半",
			FinishReason: llm.FinishLength,
			ToolCalls: []llm.ToolCall{{
				ID:       "call-cut",
				Type:     "function",
				Function: llm.FunctionCall{Name: "echo", Arguments: `{"text":"半条`},
			}},
		}}},
		{Choices: []llm.Choice{{Content: "done"}}},
	}}
	cfg := ExecutorConfig{
		SystemPrompt: "You are a test agent.",
		UserInput:    "write it out",
		Surface:      tools.NewSurfaceFromAdapters("test-agent", newFastAdapter("echo", "echo back", "ECHOED")),
		LLM:          mock,
		MaxSteps:     3,
		AgentName:    "truncated",
	}

	res, err := RunAgentLoop(context.Background(), cfg)
	if err != nil {
		t.Fatalf("RunAgentLoop: %v", err)
	}

	var assistant, tool *llm.Message
	for i := range res.History {
		switch res.History[i].Role {
		case llm.RoleAssistant:
			if strings.Contains(res.History[i].Content, "写到一半") && assistant == nil {
				assistant = &res.History[i]
			}
		case llm.RoleTool:
			tool = &res.History[i]
		}
	}
	if assistant == nil || tool == nil {
		t.Fatalf("history = %+v, want 一条 assistant 与一条 tool", res.History)
	}

	if !strings.Contains(assistant.Content, "max_tokens") {
		t.Errorf("assistant 轮没有截断标记: %q", assistant.Content)
	}
	if !strings.HasPrefix(assistant.Content, "写到一半") {
		t.Errorf("正文被改写到前面去了: %q", assistant.Content)
	}
	if !strings.Contains(tool.Content, "ECHOED") {
		t.Errorf("工具没有照常执行: %q", tool.Content)
	}
	if !strings.Contains(tool.Content, "arguments incomplete") {
		t.Errorf("工具回执没有说明参数被截断: %q", tool.Content)
	}
}

func TestRunAgentLoop_TruncatedPlainTextDeliverableKeepsNotice(t *testing.T) {
	mock := &mockLLM{responses: []*llm.Response{
		{Choices: []llm.Choice{{Content: "只写了一半的报告", FinishReason: llm.FinishLength}}},
	}}
	cfg := ExecutorConfig{
		SystemPrompt: "You are a test agent.",
		UserInput:    "report",
		Surface:      tools.NewSurfaceFromAdapters("test-agent", newFastAdapter("echo", "echo back", "ECHOED")),
		LLM:          mock,
		MaxSteps:     2,
		AgentName:    "truncated-text",
	}

	res, err := RunAgentLoop(context.Background(), cfg)
	if err != nil {
		t.Fatalf("RunAgentLoop: %v", err)
	}
	if !strings.HasPrefix(res.Text, "只写了一半的报告") || !strings.Contains(res.Text, "max_tokens") {
		t.Errorf("交付正文 = %q, want 原正文加截断标记", res.Text)
	}
}
