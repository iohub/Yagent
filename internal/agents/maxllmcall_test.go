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

//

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

func TestRunAgentLoop_MaxLLMCallMSIsTheMaximum(t *testing.T) {
	cfg := ExecutorConfig{
		SystemPrompt: "You are a test agent.",
		UserInput:    "answer something",
		Surface:      tools.NewSurfaceFromAdapters("test-agent"),
		LLM:          &steppedDelayLLM{delays: []time.Duration{30 * time.Millisecond, time.Millisecond}},
		MaxSteps:     3,
		AgentName:    "slow-llm-max-test",
	}
	res, err := RunAgentLoop(context.Background(), cfg)
	if err != nil {
		t.Fatalf("RunAgentLoop: %v", err)
	}
	if res.MaxLLMCallMS < 30 {
		t.Errorf("MaxLLMCallMS = %d, want ≥ 30（第二步更快，最大值不能被它盖掉）", res.MaxLLMCallMS)
	}
}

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

func TestFinalizeResult_CarriesMaxLLMCallMS(t *testing.T) {
	got := FinalizeResult("coding_agent", "task", ExecutorResult{
		Text:         "hello",
		Steps:        2,
		MaxLLMCallMS: 4321,
	})
	if got.MaxLLMCallMS != 4321 {
		t.Errorf("AgentResult.MaxLLMCallMS = %d, want 4321", got.MaxLLMCallMS)
	}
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
