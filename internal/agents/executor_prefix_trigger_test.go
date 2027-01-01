package agents

import (
	"context"
	"strings"
	"testing"

	"yagent/internal/compression"
	"yagent/internal/llm"
	"yagent/internal/thinklink"
	"yagent/internal/tokenutil"
	"yagent/internal/tools"
)

//
//

func prefixTriggerFixture(toolLocal int) (bigResult string, reported int64, threshold int) {
	reported = 4000
	bigResult = strings.Repeat("observed output line that is quite long. ", toolLocal/10)
	threshold = int(reported) + toolLocal/2
	return
}

func compressionEvent(t *testing.T, pub *spyPublisher) map[string]interface{} {
	t.Helper()
	for _, e := range pub.snapshot() {
		if e.evType != "context_compressed" {
			continue
		}
		m, ok := e.content.(map[string]interface{})
		if !ok {
			t.Fatalf("context_compressed payload type = %T", e.content)
		}
		return m
	}
	return nil
}

func TestRunAgentLoop_TriggerUsesProviderMeasurement(t *testing.T) {
	bigResult, reported, threshold := prefixTriggerFixture(3000)
	toolLocal := tokenutil.EstimateTokens(bigResult)
	if toolLocal < 2000 {
		t.Fatalf("工具结果只有 %d token, want ≥ 2000（截断量不够就区分不了两个口径）", toolLocal)
	}

	pub := &spyPublisher{}
	mock := &mockLLM{responses: []*llm.Response{
		{
			Choices: []llm.Choice{{ToolCalls: []llm.ToolCall{{
				ID: "call_p1", Type: "function",
				Function: llm.FunctionCall{Name: "probe_tool", Arguments: `{}`},
			}}}},
			Usage: &llm.TokenUsage{PromptTokens: reported, TotalInputTokens: reported},
		},
		{Choices: []llm.Choice{{Content: "done"}}},
	}}

	cfg := ExecutorConfig{
		SystemPrompt: "You are a test agent.",
		UserInput:    "read something big then report",
		Surface:      tools.NewSurfaceFromAdapters("test-agent", newFastAdapter("probe_tool", "probe", bigResult)),
		LLM:          mock,
		MaxSteps:     2,
		StopOnFinish: true,
		AgentName:    "prefix-trigger-test",
		Publisher:    pub,
		Compression: compression.Options{
			Enabled:    true,
			Threshold:  threshold,
			KeepTokens: 8,
		},
	}
	if _, err := RunAgentLoop(context.Background(), cfg); err != nil {
		t.Fatalf("RunAgentLoop: %v", err)
	}
	if mock.callCount != 2 {
		t.Errorf("主循环 LLM 调用 = %d, want 2（多了说明第二/三档被拖进来了）", mock.callCount)
	}

	content := compressionEvent(t, pub)
	if content == nil {
		t.Fatalf("第一档没触发：本地口径 ≈ %d token、阈值 %d、计量口径 ≈ %d —— 只有后者超阈值",
			toolLocal, threshold, int(reported)+toolLocal)
	}
	if hasEvent(pub, "context_emergency_compressed") {
		t.Error("第二档被触发了：第一档压完应当已经落回阈值之下")
	}
	orig, ok := content["original_tokens"].(int)
	if !ok {
		t.Fatalf("original_tokens = %T, want int", content["original_tokens"])
	}
	if orig >= int(reported) {
		t.Errorf("stats.OriginalTokens = %d, want 本地口径（< 计量基数 %d）—— provider 基数混进了面板数字",
			orig, reported)
	}
	if saved, _ := content["saved_tokens"].(int); saved <= 0 {
		t.Errorf("saved_tokens = %v, want > 0", content["saved_tokens"])
	}
}

func TestRunAgentLoop_MeasurementInvalidatedAfterRewrite(t *testing.T) {
	bigResult, _, _ := prefixTriggerFixture(1500)
	const reported = int64(compression.DefaultContextCompressionHardThreshold) + 1000
	pub := &spyPublisher{}

	mock := &mockLLM{responses: []*llm.Response{
		{
			Choices: []llm.Choice{{ToolCalls: []llm.ToolCall{{
				ID: "call_r1", Type: "function",
				Function: llm.FunctionCall{Name: "probe_tool", Arguments: `{}`},
			}}}},
			Usage: &llm.TokenUsage{PromptTokens: reported, TotalInputTokens: reported},
		},
		{Choices: []llm.Choice{{Content: "done"}}},
	}}

	cfg := ExecutorConfig{
		SystemPrompt: "You are a test agent.",
		UserInput:    "read big things",
		Surface:      tools.NewSurfaceFromAdapters("test-agent", newFastAdapter("probe_tool", "probe", bigResult)),
		LLM:          mock,
		MaxSteps:     2,
		StopOnFinish: true,
		AgentName:    "measurement-invalidate-test",
		Publisher:    pub,
		Compression: compression.Options{
			Enabled:         true,
			Threshold:       2000,
			KeepTokens:      8,
			UltimateEnabled: true,
		},
		UltimateThinkLink: thinklink.NewStore(0),
	}
	if _, err := RunAgentLoop(context.Background(), cfg); err != nil {
		t.Fatalf("RunAgentLoop: %v", err)
	}

	if !hasEvent(pub, "context_emergency_compressed") {
		t.Fatalf("第二档没触发，夹具不成立（基数 %d、硬阈值 %d）", reported, compression.DefaultContextCompressionHardThreshold)
	}
	if n := len(ultimateEvents(t, pub)); n != 0 {
		t.Errorf("第三档触发 %d 次, want 0 —— 刚被第二档重写的列表又贴上了作废的计量基数", n)
	}
	if mock.callCount != 2 {
		t.Errorf("主循环 LLM 调用 = %d, want 2", mock.callCount)
	}
}

func TestRunAgentLoop_NoMeasurementFallsBackToLocalEstimate(t *testing.T) {
	bigResult, reported, threshold := prefixTriggerFixture(3000)
	pub := &spyPublisher{}
	mock := &mockLLM{responses: []*llm.Response{
		{Choices: []llm.Choice{{ToolCalls: []llm.ToolCall{{
			ID: "call_p2", Type: "function",
			Function: llm.FunctionCall{Name: "probe_tool", Arguments: `{}`},
		}}}}},

		{Choices: []llm.Choice{{Content: "done"}}},
	}}

	cfg := ExecutorConfig{
		SystemPrompt: "You are a test agent.",
		UserInput:    "read something big then report",
		Surface:      tools.NewSurfaceFromAdapters("test-agent", newFastAdapter("probe_tool", "probe", bigResult)),
		LLM:          mock,
		MaxSteps:     2,
		StopOnFinish: true,
		AgentName:    "no-measurement-test",
		Publisher:    pub,
		Compression: compression.Options{
			Enabled:    true,
			Threshold:  threshold,
			KeepTokens: 8,
		},
	}
	if _, err := RunAgentLoop(context.Background(), cfg); err != nil {
		t.Fatalf("RunAgentLoop: %v", err)
	}
	if content := compressionEvent(t, pub); content != nil {
		t.Errorf("没报 usage 却触发了第一档：original_tokens = %v, want 回落到本地口径（阈值 %d，基数 %d 不该出现）",
			content["original_tokens"], threshold, reported)
	}
}
