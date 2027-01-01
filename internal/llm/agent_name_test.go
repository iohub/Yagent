package llm_test

//

import (
	"context"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/llm/scripted"
	"yagent/internal/telemetry/genai"
)

func TestTracingEngine_FoldsDisplayAgentName(t *testing.T) {
	cases := []struct{ raw, want string }{
		{"Coding-Agent", "coding"},
		{"Repo-Agent", "repo"},
		{"DevOps-Agent", "devops"},
		{"Security Auditor", "custom"},
	}
	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			dir := setupTelemetry(t)
			inner := scripted.NewForIdentity("coding", []scripted.Step{
				func(messages []llm.Message, tools []llm.ToolDef) *llm.Response {
					return &llm.Response{Choices: []llm.Choice{{Content: "ok", FinishReason: llm.FinishStop}}}
				},
			})
			eng := llm.NewTracingEngine(inner, "scripted")
			if _, err := eng.GenerateContent(context.Background(),
				[]llm.Message{{Role: llm.RoleUser, Content: "hi"}}, nil,
				&llm.CallOptions{AgentName: tc.raw}); err != nil {
				t.Fatalf("GenerateContent: %v", err)
			}

			flushTelemetry(t)
			inf := metricByName(t, readJSONLines(t, dir), genai.MetricInvokeAgentInferenceCalls)
			if got := labelsOf(t, inf)[genai.AttrAgentName]; got != tc.want {
				t.Errorf("opts.AgentName=%q → inference_calls 的 %s = %v, want %q",
					tc.raw, genai.AttrAgentName, got, tc.want)
			}
		})
	}
}
