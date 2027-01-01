package compression

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"yagent/internal/llm"
)

// ─── Mock Engine ─────────────────────────────────────────────────────────────

type mockEmergencyLLM struct {
	responses []*llm.Response
	calls     int
	failNext  bool
}

func (m *mockEmergencyLLM) GenerateContent(_ context.Context, _ []llm.Message, _ []llm.ToolDef, _ *llm.CallOptions) (*llm.Response, error) {
	if m.failNext {
		return nil, fmt.Errorf("mock LLM failure")
	}
	if m.calls >= len(m.responses) {
		return &llm.Response{Choices: []llm.Choice{{Content: "fallback summary"}}}, nil
	}
	resp := m.responses[m.calls]
	m.calls++
	return resp, nil
}

func (m *mockEmergencyLLM) Model() string {
	return "mock-emergency"
}

func (m *mockEmergencyLLM) CloseIdleConnections() {}

// ─── TestExtractThoughtAndPlanBlocks ─────────────────────────────────────────

func TestExtractThoughtAndPlanBlocks(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		wantLen  int
		wantSubs []string // each block must contain this substring
	}{
		{
			name:    "no keyword returns nil",
			content: "Just a normal assistant response without any plans.",
			wantLen: 0,
		},
		{
			name: "single Thought & Plan block",
			content: `Here is my thinking:

## Thought & Plan
I will read the file first.

Then I'll write the code.`,
			wantLen:  1,
			wantSubs: []string{"## Thought & Plan"},
		},
		{
			name: "multiple blocks mixed case",
			content: `## THOUGHT & PLAN
Step 1: read file

## Thought & Plan
Step 2: write code

## thought & plan
Step 3: test`,
			wantLen:  3,
			wantSubs: []string{"## THOUGHT & PLAN", "## Thought & Plan", "## thought & plan"},
		},
		{
			name:    "empty content",
			content: "",
			wantLen: 0,
		},
		{
			name: "block at end of content",
			content: `Some intro text.

## Thought & Plan
Final plan here.`,
			wantLen:  1,
			wantSubs: []string{"## Thought & Plan"},
		},
		{
			name:     "no whitespace variant",
			content:  "## Thought&Plan\nStep A",
			wantLen:  1,
			wantSubs: []string{"## Thought&Plan"},
		},
		{
			name:     "multiple spaces",
			content:  "## THOUGHT   &   PLAN\nStep B",
			wantLen:  1,
			wantSubs: []string{"## THOUGHT   &   PLAN"},
		},
		{
			name:     "newlines in separator",
			content:  "## Thought\n&\nPlan\nStep C",
			wantLen:  1,
			wantSubs: []string{"## Thought\n&\nPlan"},
		},
		{
			name:     "fullwidth ampersand",
			content:  "## Thought＆Plan\nStep D",
			wantLen:  1,
			wantSubs: []string{"## Thought＆Plan"},
		},
		{
			name:     "plain amp, single-line block",
			content:  "## Thought & Plan\nStep E",
			wantLen:  1,
			wantSubs: []string{"## Thought & Plan"},
		},
		{
			name:     "and variant",
			content:  "## Thought and Plan\nStep F",
			wantLen:  1,
			wantSubs: []string{"## Thought and Plan"},
		},
		{
			name: "mixed variant multiple blocks",
			content: `## THOUGHT&PLAN
Step 1

## thought  &  plan
Step 2

## Thought and Plan
Step 3`,
			wantLen:  3,
			wantSubs: []string{"## THOUGHT&PLAN", "## thought  &  plan", "## Thought and Plan"},
		},
		{
			name:    "no separator should not match",
			content: "## Thought Plan\nStep X",
			wantLen: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			blocks := ExtractThoughtAndPlanBlocks(tt.content)
			if len(blocks) != tt.wantLen {
				t.Fatalf("expected %d blocks, got %d", tt.wantLen, len(blocks))
			}
			for i, sub := range tt.wantSubs {
				if i >= len(blocks) {
					break
				}
				if !strings.Contains(blocks[i], sub) {
					t.Errorf("block[%d] should contain %q, got:\n%s", i, sub, blocks[i])
				}
			}
		})
	}
}

// ─── TestEmergencyCompressMessages_KeepLastN ─────────────────────────────────

func TestEmergencyCompressMessages_KeepLastN(t *testing.T) {
	blocks := []string{
		"## Thought & Plan\nBlock 1: first iteration",
		"## Thought & Plan\nBlock 2: second iteration",
		"## Thought & Plan\nBlock 3: third iteration",
		"## Thought & Plan\nBlock 4: fourth iteration",
		"## Thought & Plan\nBlock 5: fifth iteration",
	}

	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "You are a helpful agent."},
		{Role: llm.RoleUser, Content: "Implement a sorting algorithm."},
		{Role: llm.RoleAssistant, Content: blocks[0]},
		{Role: llm.RoleTool, ToolName: "read_file", Content: strings.Repeat("x", 5000)},
		{Role: llm.RoleAssistant, Content: blocks[1]},
		{Role: llm.RoleTool, ToolName: "read_file", Content: strings.Repeat("y", 5000)},
		{Role: llm.RoleAssistant, Content: blocks[2]},
		{Role: llm.RoleAssistant, Content: blocks[3]},
		{Role: llm.RoleAssistant, Content: blocks[4]},
	}

	mock := &mockEmergencyLLM{
		responses: []*llm.Response{
			{Choices: []llm.Choice{{Content: "执行了文件读取和代码编写，完成了排序算法实现。"}}},
		},
	}

	threshold := 10000

	newMessages, stats := EmergencyCompressMessages(context.Background(), messages, "Implement a sorting algorithm.", threshold, mock, "mock-agent", 3)

	if len(newMessages) != 2 {
		t.Fatalf("expected 2 messages [system, user], got %d", len(newMessages))
	}
	if newMessages[0].Role != llm.RoleSystem {
		t.Errorf("expected first message role=system, got %s", newMessages[0].Role)
	}
	if newMessages[1].Role != llm.RoleUser {
		t.Errorf("expected second message role=user, got %s", newMessages[1].Role)
	}

	if stats.OriginalTokens <= stats.CompressedTokens {
		t.Errorf("expected OriginalTokens (%d) > CompressedTokens (%d)", stats.OriginalTokens, stats.CompressedTokens)
	}
	if stats.ExtractedBlocks != 5 {
		t.Errorf("expected ExtractedBlocks=5, got %d", stats.ExtractedBlocks)
	}
	if stats.SummarizedBlocks != 2 {
		t.Errorf("expected SummarizedBlocks=2, got %d", stats.SummarizedBlocks)
	}
	if stats.KeptBlocks != 3 {
		t.Errorf("expected KeptBlocks=3, got %d", stats.KeptBlocks)
	}
	if !stats.SummarizedByLLM {
		t.Error("expected SummarizedByLLM=true")
	}

	userContent := newMessages[1].Content
	if !strings.Contains(userContent, "Implement a sorting algorithm.") {
		t.Error("user content should contain original task")
	}
	if !strings.Contains(userContent, "执行了文件读取和代码编写，完成了排序算法实现。") {
		t.Error("user content should contain LLM summary")
	}
	if !strings.Contains(userContent, "Block 3: third iteration") {
		t.Error("user content should contain kept block 3")
	}
	if !strings.Contains(userContent, "Block 4: fourth iteration") {
		t.Error("user content should contain kept block 4")
	}
	if !strings.Contains(userContent, "Block 5: fifth iteration") {
		t.Error("user content should contain kept block 5")
	}
	if strings.Contains(userContent, "Block 1: first iteration") || strings.Contains(userContent, "Block 2: second iteration") {
		t.Error("user content should NOT contain summarized blocks raw content")
	}
}

// ─── TestEmergencyCompressMessages_FewBlocks ────────────────────────────────

func TestEmergencyCompressMessages_FewBlocks(t *testing.T) {
	tests := []struct {
		name             string
		messages         []llm.Message
		originalInput    string
		threshold        int
		wantExtracted    int
		wantKept         int
		wantSummarized   int
		wantUserContains []string
	}{
		{
			name: "no T&P block: whole assistant message kept as fallback block",
			messages: []llm.Message{
				{Role: llm.RoleSystem, Content: "system"},
				{Role: llm.RoleUser, Content: "do something"},
				{Role: llm.RoleAssistant, Content: "I will do it."},
				{Role: llm.RoleTool, ToolName: "run_bash", Content: strings.Repeat("z", 5000)},
			},
			originalInput:    "do something",
			threshold:        10000,
			wantExtracted:    1,
			wantKept:         1,
			wantSummarized:   0,
			wantUserContains: []string{"do something", "I will do it."},
		},
		{
			name: "two T&P blocks fit within keepLastN",
			messages: []llm.Message{
				{Role: llm.RoleSystem, Content: "system"},
				{Role: llm.RoleUser, Content: "task"},
				{Role: llm.RoleAssistant, Content: "## Thought & Plan\nBlock 1"},
				{Role: llm.RoleAssistant, Content: "## Thought & Plan\nBlock 2"},
			},
			originalInput:    "task",
			threshold:        100,
			wantExtracted:    2,
			wantKept:         2,
			wantSummarized:   0,
			wantUserContains: []string{"Block 1", "Block 2"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := &mockEmergencyLLM{
				responses: []*llm.Response{
					{Choices: []llm.Choice{{Content: "summary"}}},
				},
			}

			newMessages, stats := EmergencyCompressMessages(context.Background(), tt.messages, tt.originalInput, tt.threshold, mock, "mock-agent", 3)

			if len(newMessages) != 2 {
				t.Fatalf("expected 2 messages [system, user], got %d", len(newMessages))
			}
			if mock.calls != 0 {
				t.Errorf("expected 0 LLM calls when blocks <= keepLastN, got %d", mock.calls)
			}
			if stats.ExtractedBlocks != tt.wantExtracted {
				t.Errorf("expected ExtractedBlocks=%d, got %d", tt.wantExtracted, stats.ExtractedBlocks)
			}
			if stats.KeptBlocks != tt.wantKept {
				t.Errorf("expected KeptBlocks=%d, got %d", tt.wantKept, stats.KeptBlocks)
			}
			if stats.SummarizedBlocks != tt.wantSummarized {
				t.Errorf("expected SummarizedBlocks=%d, got %d", tt.wantSummarized, stats.SummarizedBlocks)
			}
			if stats.SummarizedByLLM {
				t.Error("expected SummarizedByLLM=false when nothing was summarized")
			}

			userContent := newMessages[1].Content
			for _, want := range tt.wantUserContains {
				if !strings.Contains(userContent, want) {
					t.Errorf("user content should contain %q, got:\n%s", want, userContent)
				}
			}
		})
	}
}

// ─── TestEmergencyCompressMessages_LLMFailure ───────────────────────────────

func TestEmergencyCompressMessages_LLMFailure(t *testing.T) {
	blocks := []string{
		"## Thought & Plan\nBlock 1",
		"## Thought & Plan\nBlock 2",
		"## Thought & Plan\nBlock 3",
		"## Thought & Plan\nBlock 4",
		"## Thought & Plan\nBlock 5",
	}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "system"},
		{Role: llm.RoleUser, Content: "task"},
		{Role: llm.RoleAssistant, Content: blocks[0]},
		{Role: llm.RoleAssistant, Content: blocks[1]},
		{Role: llm.RoleAssistant, Content: blocks[2]},
		{Role: llm.RoleAssistant, Content: blocks[3]},
		{Role: llm.RoleAssistant, Content: blocks[4]},
	}

	mock := &mockEmergencyLLM{failNext: true}

	threshold := 100
	newMessages, stats := EmergencyCompressMessages(context.Background(), messages, "task", threshold, mock, "mock-agent", 3)

	if len(newMessages) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(newMessages))
	}
	if stats.SummarizedByLLM {
		t.Error("expected SummarizedByLLM=false after LLM failure")
	}
	userContent := newMessages[1].Content
	if !strings.Contains(userContent, "Block 4") && !strings.Contains(userContent, "Block 5") {
		t.Error("user content should still contain kept blocks after LLM failure fallback")
	}
}

// ─── TestEmergencyCompressMessages_OverBudget ───────────────────────────────

func TestEmergencyCompressMessages_OverBudget(t *testing.T) {
	blocks := []string{
		"## Thought & Plan\nBlock 1",
		"## Thought & Plan\nBlock 2",
		"## Thought & Plan\nBlock 3",
	}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "system"},
		{Role: llm.RoleUser, Content: "task"},
		{Role: llm.RoleAssistant, Content: blocks[0]},
		{Role: llm.RoleAssistant, Content: blocks[1]},
		{Role: llm.RoleAssistant, Content: blocks[2]},
	}

	mock := &mockEmergencyLLM{
		responses: []*llm.Response{
			{Choices: []llm.Choice{{Content: "summary"}}},
		},
	}

	threshold := 20
	newMessages, stats := EmergencyCompressMessages(context.Background(), messages, "task", threshold, mock, "mock-agent", 3)

	compressedTokens := EstimateMessagesTokens(newMessages)
	if compressedTokens > threshold {
		t.Errorf("expected compressedTokens (%d) <= threshold (%d), got %d", compressedTokens, threshold, compressedTokens)
	}
	if stats.Reason != "forced truncation after emergency compression" {
		t.Errorf("expected Reason='forced truncation after emergency compression', got %q", stats.Reason)
	}
}

// ─── TestEmergencyCompressMessages_OriginalInputFromMessages ─────────────────

func TestEmergencyCompressMessages_OriginalInputFromMessages(t *testing.T) {
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "system"},
		{Role: llm.RoleUser, Content: "Implement quicksort."},
		{Role: llm.RoleAssistant, Content: "## Thought & Plan\nI will implement quicksort."},
	}

	mock := &mockEmergencyLLM{}

	newMessages, stats := EmergencyCompressMessages(context.Background(), messages, "", 100, mock, "mock-agent", 3)

	if len(newMessages) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(newMessages))
	}
	userContent := newMessages[1].Content
	if !strings.Contains(userContent, "Implement quicksort.") {
		t.Error("user content should contain original task from messages")
	}
	_ = stats
}
