package llm_test

//

import (
	"context"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/llm/scripted"
	"yagent/internal/telemetry/genai"
)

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
