package compression

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/thinklink"
)

type compressorTestEngine struct {
	calls           int
	responseContent string
	err             error
}

func (e *compressorTestEngine) GenerateContent(_ context.Context, _ []llm.Message, _ []llm.ToolDef, _ *llm.CallOptions) (*llm.Response, error) {
	e.calls++
	if e.err != nil {
		return nil, e.err
	}
	return &llm.Response{Choices: []llm.Choice{{Content: e.responseContent}}}, nil
}
func (e *compressorTestEngine) Model() string         { return "fake-model" }
func (e *compressorTestEngine) CloseIdleConnections() {}

type fakeThinkLink struct {
	plans []string

	userInputs []string

	rebuildCalls []int
}

func (f *fakeThinkLink) Count(kind thinklink.Kind) int {
	if kind == thinklink.KindThoughtPlan {
		return len(f.plans)
	}
	return len(f.userInputs)
}

func (f *fakeThinkLink) RebuildPrompt(keepPlans int) string {
	f.rebuildCalls = append(f.rebuildCalls, keepPlans)
	var sb strings.Builder
	sb.WriteString("Your previous conversation context has been RESET.\n")
	sb.WriteString("\n=== Original user input(s) ===\n")
	if len(f.userInputs) == 0 {
		sb.WriteString("(no user input recorded)\n")
	}
	for i, ui := range f.userInputs {
		marker := ""
		if i == len(f.userInputs)-1 {
			marker = "[CURRENT TASK] "
		}
		sb.WriteString("\n" + marker + "[USER INPUT " + strconv.Itoa(i+1) + "]\n" + ui + "\n")
	}
	sb.WriteString("\n=== Thought & Plan blocks ===\n")
	plans := f.plans
	offset := 0
	if keepPlans > 0 && len(plans) > keepPlans {
		offset = len(plans) - keepPlans
		plans = plans[offset:]
	}
	if len(plans) == 0 {
		sb.WriteString("(no Thought & Plan blocks recorded)\n")
	}
	for i, p := range plans {
		sb.WriteString("\n[TP-" + strconv.Itoa(offset+i+1) + "]\n" + p + "\n")
	}
	return sb.String()
}

func newCompressorTestEngine() *compressorTestEngine {
	return &compressorTestEngine{responseContent: "COMPRESSOR_TEST_SUMMARY"}
}

func newCompressor(engine llm.Engine, store ThinkLinkStore) *ContextCompressor {
	return NewContextCompressor(engine, "Director", store)
}

func assistantMessages(n int, prefix string) []llm.Message {
	msgs := make([]llm.Message, 0, n)
	for i := 0; i < n; i++ {
		msgs = append(msgs, llm.Message{
			Role:    llm.RoleAssistant,
			Content: prefix + " " + string(rune('A'+i)),
		})
	}
	return msgs
}

func TestCompressorApplyEmergencyFewBlocksKeepsAll(t *testing.T) {
	const (
		systemPrompt = "SYSTEM_KEEP"
		originalTask = "原始任务 XYZ"
	)
	engine := newCompressorTestEngine()
	c := newCompressor(engine, &fakeThinkLink{})
	mem := memory.NewConversationMemory(10)
	mem.AddHumanMessage(originalTask)

	msgs := []llm.Message{
		{Role: llm.RoleSystem, Content: systemPrompt},
		{Role: llm.RoleUser, Content: "USER_TASK_INLINE"},
	}
	msgs = append(msgs, assistantMessages(2, "assistant block")...)

	out, stats := c.ApplyEmergency(context.Background(), msgs, 100000, mem)

	if engine.calls != 0 {
		t.Errorf("LLM calls = %d, want 0 (few blocks should not call LLM)", engine.calls)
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
	for _, sub := range []string{"### 原始任务", originalTask, "assistant block A", "assistant block B"} {
		if !strings.Contains(out[1].Content, sub) {
			t.Errorf("compressed user content should contain %q", sub)
		}
	}
	if stats.ExtractedBlocks != 2 || stats.KeptBlocks != 2 || stats.SummarizedByLLM {
		t.Errorf("stats invalid: extracted=%d kept=%d summarizedByLLM=%v, want 2/2/false",
			stats.ExtractedBlocks, stats.KeptBlocks, stats.SummarizedByLLM)
	}
	if stats.OriginalTokens <= 0 || stats.CompressedTokens <= 0 || stats.SavedTokens < 0 {
		t.Errorf("stats tokens invalid: original=%d compressed=%d saved=%d",
			stats.OriginalTokens, stats.CompressedTokens, stats.SavedTokens)
	}
	if len(mem.Snapshot()) != 1 || mem.Snapshot()[0].Type != memory.MessageTypeHuman || mem.Snapshot()[0].Content != out[1].Content {
		t.Errorf("memory should be overwritten to single human message equal to out[1].Content")
	}
}

func TestCompressorApplyEmergencyLLMSummary(t *testing.T) {
	const (
		originalTask = "原始任务 SUM"
		summaryText  = "MOCK_SUMMARY_TEXT"
	)
	engine := newCompressorTestEngine()
	engine.responseContent = summaryText
	c := newCompressor(engine, &fakeThinkLink{})
	mem := memory.NewConversationMemory(10)
	mem.AddHumanMessage(originalTask)

	msgs := []llm.Message{{Role: llm.RoleSystem, Content: "SYSTEM_KEEP"}}
	msgs = append(msgs, assistantMessages(4, "assistant block")...)

	out, stats := c.ApplyEmergency(context.Background(), msgs, 100000, mem)

	if engine.calls != 1 {
		t.Errorf("LLM calls = %d, want 1", engine.calls)
	}
	if !stats.SummarizedByLLM {
		t.Errorf("stats.SummarizedByLLM = false, want true")
	}
	if stats.SummarizedBlocks != 1 || stats.KeptBlocks != 3 {
		t.Errorf("stats = %d summarized / %d kept, want 1/3", stats.SummarizedBlocks, stats.KeptBlocks)
	}
	if !strings.Contains(out[1].Content, summaryText) {
		t.Errorf("compressed user content should contain LLM summary %q", summaryText)
	}
	if strings.Contains(out[1].Content, "assistant block A") {
		t.Errorf("earliest block should be replaced by LLM summary, not kept")
	}
	for _, sub := range []string{"assistant block B", "assistant block C", "assistant block D"} {
		if !strings.Contains(out[1].Content, sub) {
			t.Errorf("compressed user content should contain kept block %q", sub)
		}
	}
}

func TestCompressorApplyEmergencyLLMFailureFallback(t *testing.T) {
	const originalTask = "原始任务 FALLBACK"
	engine := newCompressorTestEngine()
	engine.err = errors.New("forced llm failure for compressor test")
	c := newCompressor(engine, &fakeThinkLink{})
	mem := memory.NewConversationMemory(10)
	mem.AddHumanMessage(originalTask)

	msgs := []llm.Message{{Role: llm.RoleSystem, Content: "SYSTEM_KEEP"}}
	msgs = append(msgs, assistantMessages(4, "assistant block")...)

	out, stats := c.ApplyEmergency(context.Background(), msgs, 100000, mem)

	if engine.calls != 1 {
		t.Errorf("LLM calls = %d, want 1", engine.calls)
	}
	if stats.SummarizedByLLM {
		t.Errorf("stats.SummarizedByLLM = true, want false (LLM failed)")
	}
	for _, sub := range []string{"assistant block A", "assistant block B", "assistant block D"} {
		if !strings.Contains(out[1].Content, sub) {
			t.Errorf("fallback content should contain original block %q", sub)
		}
	}
}

func TestCompressorApplyEmergencyNilMemory(t *testing.T) {
	const inlineUserMsg = "USER_TASK_FROM_MESSAGES"
	engine := newCompressorTestEngine()
	c := newCompressor(engine, &fakeThinkLink{})

	msgs := []llm.Message{
		{Role: llm.RoleSystem, Content: "SYSTEM_KEEP"},
		{Role: llm.RoleUser, Content: inlineUserMsg},
	}
	msgs = append(msgs, assistantMessages(2, "assistant block")...)

	out, stats := c.ApplyEmergency(context.Background(), msgs, 100000, nil)

	if out == nil || len(out) != 2 {
		t.Fatalf("len(out) = %d, want 2 (nil memory should not panic)", len(out))
	}
	if !strings.Contains(out[1].Content, inlineUserMsg) {
		t.Errorf("original task should fall back to first user message in list, want %q", inlineUserMsg)
	}
	if stats.ExtractedBlocks != 2 {
		t.Errorf("stats.ExtractedBlocks = %d, want 2", stats.ExtractedBlocks)
	}
}

func newUltimateFixtures(t *testing.T) (*ContextCompressor, *fakeThinkLink, *memory.ConversationMemory, []llm.Message) {
	t.Helper()
	engine := newCompressorTestEngine()
	store := &fakeThinkLink{
		plans:      []string{"PLAN_ONE", "PLAN_TWO"},
		userInputs: []string{"原始任务 U"},
	}
	c := newCompressor(engine, store)
	mem := memory.NewConversationMemory(10)
	mem.AddHumanMessage("old stale history")
	msgs := []llm.Message{
		{Role: llm.RoleSystem, Content: "SYSTEM_PROMPT_KEEP"},
		{Role: llm.RoleUser, Content: "stale user message"},
		{Role: llm.RoleAssistant, Content: "stale assistant message"},
	}
	return c, store, mem, msgs
}

func TestCompressorApplyUltimateRebuildContext(t *testing.T) {
	c, store, mem, msgs := newUltimateFixtures(t)

	out, stats := c.ApplyUltimate(msgs, 100000, mem)

	if len(out) != 2 {
		t.Fatalf("len(out) = %d, want 2", len(out))
	}
	if out[0].Role != llm.RoleSystem || out[0].Content != "SYSTEM_PROMPT_KEEP" {
		t.Errorf("out[0] should preserve system message, got role=%q content=%q", out[0].Role, out[0].Content)
	}
	if out[1].Role != llm.RoleUser {
		t.Errorf("out[1].Role = %q, want %q", out[1].Role, llm.RoleUser)
	}
	for _, sub := range []string{"=== Original user input(s) ===", "[CURRENT TASK]", "原始任务 U", "PLAN_ONE", "PLAN_TWO"} {
		if !strings.Contains(out[1].Content, sub) {
			t.Errorf("rebuilt user content should contain %q", sub)
		}
	}
	if stats.Truncated {
		t.Errorf("stats.Truncated = true, want false (under budget)")
	}
	if stats.TotalPlans != 2 || stats.KeptPlans != 2 || stats.UserInputs != 1 {
		t.Errorf("stats invalid: total=%d kept=%d inputs=%d, want 2/2/1",
			stats.TotalPlans, stats.KeptPlans, stats.UserInputs)
	}
	if len(store.rebuildCalls) != 1 || store.rebuildCalls[0] != 2 {
		t.Errorf("RebuildPrompt calls = %v, want [2]", store.rebuildCalls)
	}
	if len(mem.Snapshot()) != 1 || mem.Snapshot()[0].Type != memory.MessageTypeHuman || mem.Snapshot()[0].Content != out[1].Content {
		t.Errorf("memory should be overwritten to single human message equal to out[1].Content")
	}
	if stats.OriginalTokens <= 0 || stats.CompressedTokens <= 0 || stats.SavedTokens < 0 {
		t.Errorf("stats tokens invalid: original=%d compressed=%d saved=%d",
			stats.OriginalTokens, stats.CompressedTokens, stats.SavedTokens)
	}
}

func TestCompressorApplyUltimateTinyBudgetHardTruncates(t *testing.T) {
	c, store, mem, msgs := newUltimateFixtures(t)

	out, stats := c.ApplyUltimate(msgs, 1, mem)

	if stats.Truncated != true {
		t.Errorf("stats.Truncated = %v, want true (tiny budget hard-truncates)", stats.Truncated)
	}
	if stats.KeptPlans != 0 {
		t.Errorf("stats.KeptPlans = %d, want 0", stats.KeptPlans)
	}
	if len(store.rebuildCalls) != 3 || store.rebuildCalls[0] != 2 || store.rebuildCalls[1] != 1 || store.rebuildCalls[2] != 0 {
		t.Errorf("RebuildPrompt calls = %v, want [2 1 0]", store.rebuildCalls)
	}
	if strings.TrimSpace(out[1].Content) == "" {
		t.Errorf("rebuilt user content should not be empty (truncated=%v)", stats.Truncated)
	}
}

func TestCompressorApplyUltimateNilMemory(t *testing.T) {
	c, _, _, msgs := newUltimateFixtures(t)

	out, stats := c.ApplyUltimate(msgs, 100000, nil)

	if out == nil || len(out) != 2 {
		t.Fatalf("len(out) = %d, want 2 (nil memory should not panic)", len(out))
	}
	if stats.Truncated {
		t.Errorf("stats.Truncated = true, want false")
	}
}

func TestCompressorApplyUltimateZeroTotalPlans(t *testing.T) {
	engine := newCompressorTestEngine()
	store := &fakeThinkLink{
		userInputs: []string{"只有任务没有计划"},
	}
	c := newCompressor(engine, store)
	mem := memory.NewConversationMemory(10)
	msgs := []llm.Message{{Role: llm.RoleSystem, Content: "SYSTEM_KEEP"}}

	out, stats := c.ApplyUltimate(msgs, 100000, mem)

	if stats.TotalPlans != 0 || stats.KeptPlans != 0 {
		t.Errorf("stats = total %d kept %d, want 0/0", stats.TotalPlans, stats.KeptPlans)
	}
	if !strings.Contains(out[1].Content, "只有任务没有计划") {
		t.Errorf("rebuilt content should contain the only user input")
	}
	if stats.Truncated {
		t.Errorf("stats.Truncated = true, want false")
	}
}

func TestOverThresholdIsStrictlyGreater(t *testing.T) {
	if OverThreshold(nil, Prefix{}, 0) {
		t.Errorf("nil messages (0 tokens) over threshold 0 should not trigger")
	}
	msgs := []llm.Message{{Role: llm.RoleUser, Content: "hi"}}
	if OverThreshold(msgs, Prefix{}, 100000) {
		t.Errorf("small messages over big threshold should not trigger")
	}
	long := []llm.Message{{Role: llm.RoleUser, Content: strings.Repeat("word ", 50)}}
	if !OverThreshold(long, Prefix{}, 1) {
		t.Errorf("messages above tiny threshold should trigger")
	}
	if OverThreshold(long, Prefix{}, EstimateMessagesTokens(long)) {
		t.Errorf("等于阈值不应触发")
	}
}

func TestCompressorApplyUltimateNegativeBudgetClamped(t *testing.T) {
	c, _, mem, msgs := newUltimateFixtures(t)

	out, stats := c.ApplyUltimate(msgs, 1, mem)

	if stats.Truncated != true {
		t.Errorf("stats.Truncated = %v, want true (negative budget clamped to 0, hard truncate)", stats.Truncated)
	}
	if strings.TrimSpace(out[1].Content) == "" {
		t.Errorf("truncated rebuilt content should not be empty")
	}
	if len(mem.Snapshot()) != 1 || mem.Snapshot()[0].Type != memory.MessageTypeHuman {
		t.Errorf("memory should be overwritten to single human message")
	}
}
