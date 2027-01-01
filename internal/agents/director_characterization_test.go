package agents

//
//
//

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	director "yagent/internal/agents/director"
	"yagent/internal/config"
	"yagent/internal/llm"
	"yagent/internal/memory"
)

func newCharDirectorAgent(t *testing.T, engine llm.Engine, workDir string) *DirectorAgent {
	t.Helper()
	gctx := newTestGlobalCtx(workDir)
	return newDirectorAgentForTest(gctx, engine, nil, nil, nil, nil, nil, nil, 10, nil, 3, config.Config{}, nil)
}

func charAssistantMessages(n int, prefix string) []llm.Message {
	msgs := make([]llm.Message, 0, n)
	for i := 0; i < n; i++ {
		msgs = append(msgs, llm.Message{
			Role:    llm.RoleAssistant,
			Content: prefix + " " + string(rune('A'+i)),
		})
	}
	return msgs
}

func TestCharacterizationApplyEmergencyCompression(t *testing.T) {
	const (
		systemPrompt  = "SYSTEM_PROMPT_KEEP"
		originalTask  = "原始任务XYZ"
		inlineUserMsg = "USER_TASK_INLINE"
		summaryText   = "MOCK_SUMMARY_TEXT"
	)

	tests := []struct {
		name           string
		assistantCount int
		llmErr         bool

		wantLLMCalls         int
		wantSummarizedByLLM  bool
		wantSummarizedBlocks int
		wantKeptBlocks       int
		wantContentContains  []string
		wantContentExcludes  []string
	}{
		{
			name:           "few blocks keeps all without LLM",
			assistantCount: 2,
			wantLLMCalls:   0,
			wantKeptBlocks: 2,
			wantContentContains: []string{
				"### 原始任务",
				originalTask,
				"assistant block A",
				"assistant block B",
			},
		},
		{
			name:                 "many blocks summarized by LLM keeping last N",
			assistantCount:       4,
			wantLLMCalls:         1,
			wantSummarizedByLLM:  true,
			wantSummarizedBlocks: 1,
			wantKeptBlocks:       3,
			wantContentContains: []string{
				"### 原始任务",
				originalTask,
				summaryText,
				"assistant block B",
				"assistant block C",
				"assistant block D",
			},
			wantContentExcludes: []string{
				"assistant block A",
			},
		},
		{
			name:                 "LLM failure falls back to truncation",
			assistantCount:       4,
			llmErr:               true,
			wantLLMCalls:         1,
			wantSummarizedByLLM:  false,
			wantSummarizedBlocks: 1,
			wantKeptBlocks:       3,
			wantContentContains: []string{
				"### 原始任务",
				originalTask,
				"assistant block A",

				"assistant block B",
				"assistant block D",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			llmCalls := 0
			engine := &mockEngine{
				generateContent: func(ctx context.Context, messages []llm.Message, tools []llm.ToolDef, opts *llm.CallOptions) (*llm.Response, error) {
					llmCalls++
					if tt.llmErr {
						return nil, errors.New("forced llm failure for characterization test")
					}
					return &llm.Response{Choices: []llm.Choice{{Content: summaryText}}}, nil
				},
			}

			agent := newCharDirectorAgent(t, engine, t.TempDir())
			agent.currentMemory = memory.NewConversationMemory(10)
			agent.currentMemory.AddHumanMessage(originalTask)

			msgs := []llm.Message{
				{Role: llm.RoleSystem, Content: systemPrompt},
				{Role: llm.RoleUser, Content: inlineUserMsg},
			}
			msgs = append(msgs, charAssistantMessages(tt.assistantCount, "assistant block")...)

			out, stats := agent.applyEmergencyCompression(context.Background(), msgs, 100000)

			if llmCalls != tt.wantLLMCalls {
				t.Errorf("LLM calls = %d, want %d", llmCalls, tt.wantLLMCalls)
			}

			if len(out) != 2 {
				t.Fatalf("len(out) = %d, want 2", len(out))
			}
			if out[0].Role != llm.RoleSystem || out[0].Content != systemPrompt {
				t.Errorf("out[0] should preserve first system message, got role=%q content=%q", out[0].Role, out[0].Content)
			}
			if out[1].Role != llm.RoleUser {
				t.Errorf("out[1].Role = %q, want %q", out[1].Role, llm.RoleUser)
			}

			for _, sub := range tt.wantContentContains {
				if !strings.Contains(out[1].Content, sub) {
					t.Errorf("compressed user content should contain %q", sub)
				}
			}
			for _, sub := range tt.wantContentExcludes {
				if strings.Contains(out[1].Content, sub) {
					t.Errorf("compressed user content should not contain %q", sub)
				}
			}

			if stats.OriginalTokens <= 0 {
				t.Errorf("stats.OriginalTokens = %d, want > 0", stats.OriginalTokens)
			}
			if stats.CompressedTokens <= 0 {
				t.Errorf("stats.CompressedTokens = %d, want > 0", stats.CompressedTokens)
			}
			if stats.SavedTokens < 0 {
				t.Errorf("stats.SavedTokens = %d, want >= 0", stats.SavedTokens)
			}
			if stats.ExtractedBlocks != tt.assistantCount {
				t.Errorf("stats.ExtractedBlocks = %d, want %d (each assistant msg yields one block)", stats.ExtractedBlocks, tt.assistantCount)
			}
			if stats.SummarizedByLLM != tt.wantSummarizedByLLM {
				t.Errorf("stats.SummarizedByLLM = %v, want %v", stats.SummarizedByLLM, tt.wantSummarizedByLLM)
			}
			if stats.SummarizedBlocks != tt.wantSummarizedBlocks {
				t.Errorf("stats.SummarizedBlocks = %d, want %d", stats.SummarizedBlocks, tt.wantSummarizedBlocks)
			}
			if stats.KeptBlocks != tt.wantKeptBlocks {
				t.Errorf("stats.KeptBlocks = %d, want %d", stats.KeptBlocks, tt.wantKeptBlocks)
			}

			if len(agent.currentMemory.Snapshot()) != 1 {
				t.Fatalf("currentMemory should be overwritten to a single message, got %d", len(agent.currentMemory.Snapshot()))
			}
			m := agent.currentMemory.Snapshot()[0]
			if m.Type != memory.MessageTypeHuman {
				t.Errorf("memory message type = %q, want %q", m.Type, memory.MessageTypeHuman)
			}
			if m.Content != out[1].Content {
				t.Errorf("memory message content should equal out[1].Content")
			}
		})
	}
}

func TestCharacterizationApplyUltimateCompression(t *testing.T) {
	const (
		systemContent = "SYSTEM_PROMPT_KEEP"
		userTask      = "原始任务U"
	)

	buildAgent := func(t *testing.T) *DirectorAgent {
		t.Helper()
		agent := newCharDirectorAgent(t, &mockEngine{}, t.TempDir())
		agent.currentMemory = memory.NewConversationMemory(10)
		agent.currentMemory.AddHumanMessage("old stale history")
		agent.thinkLink.AddUserInput(userTask, 1)
		agent.thinkLink.AddThoughtPlan("PLAN_ONE", 2)
		agent.thinkLink.AddThoughtPlan("PLAN_TWO", 3)
		return agent
	}

	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: systemContent},
		{Role: llm.RoleUser, Content: "stale user message"},
		{Role: llm.RoleAssistant, Content: "stale assistant message"},
	}

	tests := []struct {
		name          string
		threshold     int
		wantTruncated bool
		wantKeptPlans int
		wantContains  []string
	}{
		{
			name:          "under budget keeps all plans",
			threshold:     100000,
			wantTruncated: false,
			wantKeptPlans: 2,
			wantContains: []string{
				"=== Original user input(s) ===",
				"[CURRENT TASK]",
				userTask,
				"PLAN_ONE",
				"PLAN_TWO",
			},
		},
		{
			name:      "tiny budget decrements plans and hard-truncates",
			threshold: 10,

			wantTruncated: true,
			wantKeptPlans: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent := buildAgent(t)
			out, stats := agent.applyUltimateCompression(messages, tt.threshold)

			if len(out) != 2 {
				t.Fatalf("len(out) = %d, want 2", len(out))
			}
			if out[0].Role != llm.RoleSystem || out[0].Content != systemContent {
				t.Errorf("out[0] should preserve system message, got role=%q content=%q", out[0].Role, out[0].Content)
			}
			if out[1].Role != llm.RoleUser {
				t.Errorf("out[1].Role = %q, want %q", out[1].Role, llm.RoleUser)
			}
			if strings.TrimSpace(out[1].Content) == "" {
				t.Errorf("rebuilt user content should not be empty (truncated=%v)", stats.Truncated)
			}

			for _, sub := range tt.wantContains {
				if !strings.Contains(out[1].Content, sub) {
					t.Errorf("rebuilt user content should contain %q", sub)
				}
			}

			if stats.Truncated != tt.wantTruncated {
				t.Errorf("stats.Truncated = %v, want %v", stats.Truncated, tt.wantTruncated)
			}
			if stats.KeptPlans != tt.wantKeptPlans {
				t.Errorf("stats.KeptPlans = %d, want %d", stats.KeptPlans, tt.wantKeptPlans)
			}
			if stats.TotalPlans != 2 {
				t.Errorf("stats.TotalPlans = %d, want 2", stats.TotalPlans)
			}
			if stats.UserInputs != 1 {
				t.Errorf("stats.UserInputs = %d, want 1", stats.UserInputs)
			}
			if stats.OriginalTokens <= 0 || stats.CompressedTokens <= 0 {
				t.Errorf("stats tokens invalid: original=%d compressed=%d", stats.OriginalTokens, stats.CompressedTokens)
			}
			if stats.SavedTokens < 0 {
				t.Errorf("stats.SavedTokens = %d, want >= 0", stats.SavedTokens)
			}

			if len(agent.currentMemory.Snapshot()) != 1 {
				t.Fatalf("currentMemory should be overwritten to a single message, got %d", len(agent.currentMemory.Snapshot()))
			}
			m := agent.currentMemory.Snapshot()[0]
			if m.Type != memory.MessageTypeHuman {
				t.Errorf("memory message type = %q, want %q", m.Type, memory.MessageTypeHuman)
			}
			if m.Content != out[1].Content {
				t.Errorf("memory message content should equal out[1].Content")
			}
		})
	}
}

func TestCharacterizationRecoveryCircuitBreaker(t *testing.T) {
	t.Run("opens after threshold consecutive failures", func(t *testing.T) {
		r := director.NewRecoveryHandler(director.RecoveryConfig{
			MaxRetries:                 3,
			CircuitBreakerThreshold:    2,
			CircuitBreakerResetTimeout: time.Hour,
		})
		if r.IsCircuitBreakerOpen() {
			t.Fatalf("initial state should allow requests")
		}
		r.RecordLLMFailure()
		if r.IsCircuitBreakerOpen() {
			t.Fatalf("should stay closed after 1 failure (< threshold 2)")
		}
		r.RecordLLMFailure()
		if !r.IsCircuitBreakerOpen() {
			t.Fatalf("should be open after 2 consecutive failures (== threshold 2)")
		}
		r.RecordLLMSuccess()
		if r.IsCircuitBreakerOpen() {
			t.Fatalf("success should close an open breaker")
		}
		r.RecordLLMFailure()
		if r.IsCircuitBreakerOpen() {
			t.Fatalf("failure count should have been reset by success")
		}
	})

	t.Run("half-open trial after reset timeout", func(t *testing.T) {
		r := director.NewRecoveryHandler(director.RecoveryConfig{
			MaxRetries:                 1,
			CircuitBreakerThreshold:    1,
			CircuitBreakerResetTimeout: 2 * time.Millisecond,
		})
		r.RecordLLMFailure()
		if !r.IsCircuitBreakerOpen() {
			t.Fatalf("should be open right after failure")
		}
		time.Sleep(5 * time.Millisecond)

		if r.IsCircuitBreakerOpen() {
			t.Fatalf("half-open state should allow a trial request")
		}
		r.RecordLLMFailure()
		if !r.IsCircuitBreakerOpen() {
			t.Fatalf("failed half-open trial should re-open the breaker")
		}
		time.Sleep(5 * time.Millisecond)
		_ = r.IsCircuitBreakerOpen()

		r.RecordLLMSuccess()
		if r.IsCircuitBreakerOpen() {
			t.Fatalf("successful half-open trial should close the breaker")
		}
	})

	t.Run("disabled when threshold is zero", func(t *testing.T) {
		r := director.NewRecoveryHandler(director.RecoveryConfig{})
		for i := 0; i < 10; i++ {
			r.RecordLLMFailure()
		}
		if r.IsCircuitBreakerOpen() {
			t.Fatalf("breaker with threshold 0 must never open")
		}
	})

	t.Run("reset returns to closed", func(t *testing.T) {
		r := director.NewRecoveryHandler(director.RecoveryConfig{
			CircuitBreakerThreshold:    1,
			CircuitBreakerResetTimeout: time.Hour,
		})
		r.RecordLLMFailure()
		if !r.IsCircuitBreakerOpen() {
			t.Fatalf("should be open after failure (threshold 1)")
		}
		r.Reset()
		if r.IsCircuitBreakerOpen() {
			t.Fatalf("Reset should return breaker to closed state")
		}
	})
}

func TestCharacterizationComputeBackoff(t *testing.T) {
	tests := []struct {
		attempt int
		want    time.Duration
	}{
		{0, 1 * time.Second},
		{1, 2 * time.Second},
		{2, 4 * time.Second},
		{3, 8 * time.Second},
		{4, 16 * time.Second},
		{5, 30 * time.Second},

		{10, 30 * time.Second},
	}
	for _, tt := range tests {
		if got := director.ComputeBackoff(tt.attempt); got != tt.want {
			t.Errorf("ComputeBackoff(%d) = %v, want %v", tt.attempt, got, tt.want)
		}
	}
}

func TestCharacterizationRetryWithBackoff(t *testing.T) {
	t.Run("returns nil on first success", func(t *testing.T) {
		calls := 0
		err := director.RetryWithBackoff(context.Background(), 3, func(attempt int) error {
			calls++
			return nil
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if calls != 1 {
			t.Errorf("calls = %d, want 1 (no retry after success)", calls)
		}
	})

	t.Run("no retry when maxRetries is zero", func(t *testing.T) {
		calls := 0
		err := director.RetryWithBackoff(context.Background(), 0, func(attempt int) error {
			calls++
			return errors.New("boom")
		})
		if err == nil {
			t.Fatalf("expected error when all attempts fail")
		}
		if calls != 1 {
			t.Errorf("calls = %d, want 1", calls)
		}
	})

	t.Run("returns ctx.Err on cancelled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		calls := 0
		err := director.RetryWithBackoff(ctx, 2, func(attempt int) error {
			calls++
			return errors.New("boom")
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if calls != 1 {
			t.Errorf("calls = %d, want 1 (cancelled before first retry)", calls)
		}
	})
}

//
