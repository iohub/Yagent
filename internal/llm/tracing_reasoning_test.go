package llm_test

// tracing_reasoning_test.go — reasoning token 用量指标（设计文档 §8 的
// "reasoning.output_tokens"，从 provider 响应补齐）的端到端断言。
//
// 遥测是进程级单例：本文件用例串行执行（不写 t.Parallel），每个用例自建自清。

import (
	"context"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/llm/scripted"
	"yagent/internal/telemetry/genai"
)

// reasoningEngine 按给定的 ReasoningOutputTokens 回一条响应。
func reasoningEngine(reasoningTokens int64) *scripted.Engine {
	return scripted.NewForIdentity("coding", []scripted.Step{
		func(_ []llm.Message, _ []llm.ToolDef) *llm.Response {
			return &llm.Response{
				Choices: []llm.Choice{{Content: "done", FinishReason: llm.FinishStop}},
				Usage: &llm.TokenUsage{
					PromptTokens:          5,
					CompletionTokens:      9,
					ReasoningOutputTokens: reasoningTokens,
				},
			}
		},
	})
}

// TestTracingEngine_ReasoningOutputTokens：provider 报了 reasoning token → 记一条 Histogram；
// 没报（0）→ 该指标一条都不出现（0 是"不知道"，不是"消耗 0"）。
func TestTracingEngine_ReasoningOutputTokens(t *testing.T) {
	t.Run("报了 reasoning token", func(t *testing.T) {
		dir := setupTelemetry(t)
		eng := llm.NewTracingEngine(reasoningEngine(4), "scripted")

		if _, err := eng.GenerateContent(context.Background(),
			[]llm.Message{{Role: llm.RoleUser, Content: "hi"}}, nil, &llm.CallOptions{AgentName: "coding"}); err != nil {
			t.Fatalf("GenerateContent: %v", err)
		}

		flushTelemetry(t)
		lines := readJSONLines(t, dir)
		if !hasMetric(lines, genai.MetricUsageReasoningOutputTokens) {
			t.Fatalf("缺少 %s 指标（已落盘 %d 行）", genai.MetricUsageReasoningOutputTokens, len(lines))
		}
		m := metricByName(t, lines, genai.MetricUsageReasoningOutputTokens)
		if m["kind"] != "histogram" {
			t.Errorf("%s kind = %v, want histogram", genai.MetricUsageReasoningOutputTokens, m["kind"])
		}
		if m["value"] != float64(4) {
			t.Errorf("%s value = %v, want 4", genai.MetricUsageReasoningOutputTokens, m["value"])
		}
		labels := labelsOf(t, m)
		for k, want := range map[string]any{
			genai.AttrOperationName: genai.OperationChat,
			genai.AttrProviderName:  "scripted",
			genai.AttrRequestModel:  "scripted-mock",
		} {
			if labels[k] != want {
				t.Errorf("reasoning 指标标签 %s = %v, want %v", k, labels[k], want)
			}
		}
	})

	t.Run("provider 没报", func(t *testing.T) {
		dir := setupTelemetry(t)
		eng := llm.NewTracingEngine(reasoningEngine(0), "scripted")

		if _, err := eng.GenerateContent(context.Background(),
			[]llm.Message{{Role: llm.RoleUser, Content: "hi"}}, nil, &llm.CallOptions{AgentName: "coding"}); err != nil {
			t.Fatalf("GenerateContent: %v", err)
		}

		flushTelemetry(t)
		lines := readJSONLines(t, dir)
		if hasMetric(lines, genai.MetricUsageReasoningOutputTokens) {
			t.Error("ReasoningOutputTokens == 0 时不该记该指标（绝不写 0 值）")
		}
	})
}
