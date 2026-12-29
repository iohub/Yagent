package llm_test

// agent_name_test.go — agent 名归一化下沉到 genai 之后的闸门（设计文档 §8）。
//
// 子 Agent 路径上 opts.AgentName 放的是**展示名**（各 Agent 的 Name() 返回 "Coding-Agent"），
// 而白名单收的是委派目标名（"coding"）。只交给 genai.SanitizeAgentName 的话，所有内建子
// Agent 的 LLM 轮次都会在 inference_calls 上被标成同一个 "custom"，分不出谁在干活。所以
// 这里钉住：llm 侧的 agentNameOf 与 internal/agents 的 executorAgentName 走同一个入口
// （genai.NormalizeAgentName），展示名折叠后的值与 agents 侧一致。

import (
	"context"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/llm/scripted"
	"yagent/internal/telemetry/genai"
)

// TestTracingEngine_FoldsDisplayAgentName：一次真实 GenerateContent 之后读落盘的
// inference_calls，断言 agent 名标签（genai.AttrAgentName）是折叠后的枚举值而不是 "custom"。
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
