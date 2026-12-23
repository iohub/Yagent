package agents

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"yagent/internal/llm"
	"yagent/internal/plasma"
	"yagent/internal/tools"
)

// MaxLLMCallMS 的可观测链路：RunAgentLoop 记录本轮最慢的一次 LLM 调用 →
// ExecutorResult → FinalizeResult 盖章到 AgentResult → emitDelegationMetrics 进
// DelegationMetrics → PlasmaTelemetrySink 写进 telemetry.jsonl 的 max_llm_call_ms。
//
// 为什么要它：steps/tokens 只能说明这次委派花了多少，说明不了是不是卡在某个慢调用上
// （一次 8 分钟的调用与八次 1 分钟的调用在总量上完全同形）。这条链任何一环漏填都是
// "字段恒 0 且不报错"，所以逐环各钉一条。

// delayedLLM 在每次 GenerateContent 前睡 delay：把"慢调用"变成确定性的时长。
type delayedLLM struct {
	*mockLLM
	delay time.Duration
}

func (d *delayedLLM) GenerateContent(ctx context.Context, messages []llm.Message, tools []llm.ToolDef, opts *llm.CallOptions) (*llm.Response, error) {
	time.Sleep(d.delay)
	return d.mockLLM.GenerateContent(ctx, messages, tools, opts)
}

func TestRunAgentLoop_RecordsMaxLLMCallMS(t *testing.T) {
	const delay = 25 * time.Millisecond
	cfg := ExecutorConfig{
		SystemPrompt: "You are a test agent.",
		UserInput:    "answer something",
		Surface:      tools.NewSurfaceFromAdapters("test-agent"),
		LLM:          &delayedLLM{mockLLM: textOnlyThenText("done"), delay: delay},
		MaxSteps:     2,
		AgentName:    "slow-llm-test",
	}
	res, err := RunAgentLoop(context.Background(), cfg)
	if err != nil {
		t.Fatalf("RunAgentLoop: %v", err)
	}
	if res.MaxLLMCallMS < delay.Milliseconds() {
		t.Errorf("MaxLLMCallMS = %d, want ≥ %d（本轮最慢的那次调用没被记下来）",
			res.MaxLLMCallMS, delay.Milliseconds())
	}
}

// 多步里取的是最大值，不是最后一次。
func TestRunAgentLoop_MaxLLMCallMSIsTheMaximum(t *testing.T) {
	cfg := ExecutorConfig{
		SystemPrompt: "You are a test agent.",
		UserInput:    "answer something",
		Surface:      tools.NewSurfaceFromAdapters("test-agent"),
		// 第一步慢、第二步快：取最大值就必须 ≥ 慢的那一步。
		LLM:       &steppedDelayLLM{delays: []time.Duration{30 * time.Millisecond, time.Millisecond}},
		MaxSteps:  3,
		AgentName: "slow-llm-max-test",
	}
	res, err := RunAgentLoop(context.Background(), cfg)
	if err != nil {
		t.Fatalf("RunAgentLoop: %v", err)
	}
	if res.MaxLLMCallMS < 30 {
		t.Errorf("MaxLLMCallMS = %d, want ≥ 30（第二步更快，最大值不能被它盖掉）", res.MaxLLMCallMS)
	}
}

// steppedDelayLLM 按调用序号取不同的延时（超出表长的序号不睡）；第一步回 tool_call
// 让循环继续，第二步回纯文本收尾。
type steppedDelayLLM struct {
	delays []time.Duration
	calls  int
}

func (s *steppedDelayLLM) GenerateContent(_ context.Context, _ []llm.Message, _ []llm.ToolDef, _ *llm.CallOptions) (*llm.Response, error) {
	i := s.calls
	s.calls++
	if i < len(s.delays) {
		time.Sleep(s.delays[i])
	}
	// 第一步回一条 tool_call（继续跑），第二步回纯文本（收尾）。
	if i == 0 {
		return &llm.Response{Choices: []llm.Choice{{ToolCalls: []llm.ToolCall{{
			ID:       "call_1",
			Type:     "function",
			Function: llm.FunctionCall{Name: "noop", Arguments: `{}`},
		}}}}}, nil
	}
	return &llm.Response{Choices: []llm.Choice{{Content: "done"}}}, nil
}

func (s *steppedDelayLLM) Model() string         { return "mock-model" }
func (s *steppedDelayLLM) CloseIdleConnections() {}

// FinalizeResult 是 ADR-13 指标的"唯一盖章处"：四个返回分支都得带上 MaxLLMCallMS。
func TestFinalizeResult_CarriesMaxLLMCallMS(t *testing.T) {
	got := FinalizeResult("coding_agent", "task", ExecutorResult{
		Text:         "hello",
		Steps:        2,
		MaxLLMCallMS: 4321,
	})
	if got.MaxLLMCallMS != 4321 {
		t.Errorf("AgentResult.MaxLLMCallMS = %d, want 4321", got.MaxLLMCallMS)
	}
	// Full 变体只是把 Text 换回原文，指标必须同样在。
	full := FinalizeResultFull("coding_agent", "task", ExecutorResult{
		Text:         "hello",
		MaxLLMCallMS: 4321,
	})
	if full.MaxLLMCallMS != 4321 {
		t.Errorf("FinalizeResultFull: AgentResult.MaxLLMCallMS = %d, want 4321", full.MaxLLMCallMS)
	}
}

func TestEmitDelegationMetrics_CarriesMaxLLMCallMS(t *testing.T) {
	a := &DirectorAgent{}
	var got DelegationMetrics
	a.SetDelegationMetricsHook(func(m DelegationMetrics) { got = m })

	a.emitDelegationMetrics("delegate_coding", "call_1", "", "", nil, AgentResult{
		Steps:        3,
		MaxLLMCallMS: 600000,
	})
	if got.MaxLLMCallMS != 600000 {
		t.Errorf("DelegationMetrics.MaxLLMCallMS = %d, want 600000", got.MaxLLMCallMS)
	}
}

// 最后一段：sink 必须把 MaxLLMCallMS 真的写进 telemetry.jsonl 的 max_llm_call_ms。
func TestPlasmaTelemetrySink_WritesMaxLLMCallMS(t *testing.T) {
	root := t.TempDir()
	sink := PlasmaTelemetrySink(root)
	sink(DelegationMetrics{
		Agent:        "coding",
		StopReason:   StopKindAgentExit,
		Steps:        2,
		TokensIn:     100,
		TokensOut:    20,
		MaxLLMCallMS: 601000,
	})

	raw, err := os.ReadFile(filepath.Join(root, "telemetry.jsonl"))
	if err != nil {
		t.Fatalf("telemetry.jsonl: %v", err)
	}
	var rec plasma.TelemetryRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("unmarshal telemetry: %v（%s）", err, raw)
	}
	if rec.MaxLLMCallMS != 601000 {
		t.Errorf("TelemetryRecord.MaxLLMCallMS = %d, want 601000", rec.MaxLLMCallMS)
	}
}
