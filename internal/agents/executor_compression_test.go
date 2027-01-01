package agents

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"yagent/internal/compression"
	"yagent/internal/config"
	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/models"
	"yagent/internal/thinklink"
	"yagent/internal/tools"
)

const tinyWindowModel = "test/tiny-window"

func loadTinyWindowCatalog(t *testing.T, window int) {
	t.Helper()
	body := fmt.Sprintf(`{%q: {"limit": {"context": %d}}}`, tinyWindowModel, window)
	if err := models.Load(fstest.MapFS{models.CatalogPath: &fstest.MapFile{Data: []byte(body)}}); err != nil {
		t.Fatalf("models.Load() error = %v", err)
	}
	t.Cleanup(func() {
		_ = models.Load(fstest.MapFS{models.CatalogPath: &fstest.MapFile{Data: []byte("{}")}})
	})
}

func ultimateEvents(t *testing.T, pub *spyPublisher) []map[string]interface{} {
	t.Helper()
	var out []map[string]interface{}
	for _, e := range pub.snapshot() {
		if e.evType != "context_ultimate_compressed" {
			continue
		}
		m, ok := e.content.(map[string]interface{})
		if !ok {
			t.Fatalf("context_ultimate_compressed payload type = %T", e.content)
		}
		out = append(out, m)
	}
	return out
}

func hasEvent(pub *spyPublisher, evType string) bool {
	for _, e := range pub.snapshot() {
		if e.evType == evType {
			return true
		}
	}
	return false
}

func textOnlyMock(text string) *mockLLM {
	return &mockLLM{responses: []*llm.Response{{Choices: []llm.Choice{{Content: text}}}}}
}

func TestRunAgentLoop_CompressionEventFeedsTUIPanel(t *testing.T) {
	pub := &spyPublisher{}
	bigResult := strings.Repeat("observed output line that is quite long. ", 120)
	mock := &mockLLM{responses: []*llm.Response{
		{Choices: []llm.Choice{{ToolCalls: []llm.ToolCall{{
			ID:       "call_trunc_1",
			Type:     "function",
			Function: llm.FunctionCall{Name: "probe_tool", Arguments: `{}`},
		}}}}},
		{Choices: []llm.Choice{{Content: "done"}}},
	}}

	w, err := memory.NewRolloutWriter("compress-contract-agent", "task-compress-contract", "compress-contract-test")
	if err != nil || !w.Enabled() {
		t.Skipf("rollout writer unavailable: %v", err)
	}
	path := w.FilePath()
	ctx := memory.WithRolloutWriter(context.Background(), w)

	cfg := ExecutorConfig{
		SystemPrompt: "You are a test agent.",
		UserInput:    "read something big then report",
		Surface:      tools.NewSurfaceFromAdapters("test-agent", newFastAdapter("probe_tool", "probe", bigResult)),
		LLM:          mock,
		MaxSteps:     2,
		StopOnFinish: true,
		AgentName:    "compress-contract-agent",
		Publisher:    pub,
		Compression: compression.Options{
			Enabled:    true,
			Threshold:  60,
			KeepTokens: 8,
		},
	}
	if _, err := RunAgentLoop(ctx, cfg); err != nil {
		t.Fatalf("RunAgentLoop: %v", err)
	}
	w.Close()

	var content map[string]interface{}
	for _, e := range pub.snapshot() {
		if e.evType != "context_compressed" {
			continue
		}
		m, ok := e.content.(map[string]interface{})
		if !ok {
			t.Fatalf("context_compressed payload type = %T", e.content)
		}
		content = m
		break
	}
	if content == nil {
		t.Fatal("第一档没被触发：夹具的阈值或工具结果体积需要调整")
	}

	truncated, ok := content["truncated_tools"].([]map[string]interface{})
	if !ok {
		t.Fatalf("truncated_tools = %T, want []map[string]interface{}", content["truncated_tools"])
	}
	if len(truncated) == 0 {
		t.Fatal("truncated_tools 为空，cut: 榜不会有数据")
	}
	for i, tm := range truncated {
		if name, _ := tm["tool_name"].(string); name != "probe_tool" {
			t.Errorf("第 %d 条 tool_name = %T %v, want probe_tool", i, tm["tool_name"], tm["tool_name"])
		}
		if omitted, ok := tm["omitted_tokens"].(int); !ok || omitted <= 0 {
			t.Errorf("第 %d 条 omitted_tokens = %T %v, want 正整数", i, tm["omitted_tokens"], tm["omitted_tokens"])
		}
	}
	for _, key := range []string{"original_tokens", "compressed_tokens", "saved_tokens", "truncated_count"} {
		if v, ok := content[key].(int); !ok {
			t.Errorf("%s = %T, want int（parseEventInt 能处理，但键名/类型就是这里的契约）", key, content[key])
		} else if key == "saved_tokens" && v <= 0 {
			t.Errorf("saved_tokens = %d, want > 0", v)
		}
	}

	_, info, err := memory.ReadRolloutMemory(path, memory.DefaultRolloutReadOptions())
	if err != nil {
		t.Fatalf("ReadRolloutMemory: %v", err)
	}
	if len(info.Compressions) == 0 {
		t.Fatal("compacted 记录没被读取端收集（/resume 后 ⧉ 段会是空的）")
	}
	rec := info.Compressions[0]
	if rec.Kind != memory.CompactionKindRule {
		t.Errorf("kind = %q, want %q", rec.Kind, memory.CompactionKindRule)
	}
	if rec.Saved <= 0 {
		t.Errorf("saved = %d, want > 0", rec.Saved)
	}
	if rec.TokensBefore <= rec.TokensAfter {
		t.Errorf("tokens %d → %d，压缩前的规模没记进去", rec.TokensBefore, rec.TokensAfter)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read rollout: %v", err)
	}
	for _, want := range []string{`"reason":"threshold"`, `"threshold":60`, `"model":"mock-model"`, `"estimated_tokens":`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("compacted 记录缺少诊断字段 %s", want)
		}
	}
}

func TestRunAgentLoop_UltimateCompressionNeedsFlagAndStore(t *testing.T) {
	cases := []struct {
		name       string
		flag       bool
		withStore  bool
		wantResult bool
	}{
		{"flag+store 才可达", true, true, true},
		{"flag=false 时不可达", false, true, false},
		{"无 store 时不可达", true, false, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loadTinyWindowCatalog(t, 100)
			pub := &spyPublisher{}
			mock := textOnlyMock("done")
			mock.model = tinyWindowModel

			cfg := ExecutorConfig{
				SystemPrompt: strings.Repeat("system rule that must stay. ", 60),
				UserInput:    strings.Repeat("long delegated task description. ", 80),
				Surface:      tools.NewSurfaceFromAdapters("test-agent", newFastAdapter("probe_tool", "probe", "ok")),
				LLM:          mock,
				MaxSteps:     1,
				StopOnFinish: true,
				AgentName:    "compression-test",
				Publisher:    pub,
				Compression: compression.Options{
					Enabled:         true,
					Threshold:       8,
					KeepTokens:      200,
					UltimateEnabled: tc.flag,
				},
			}
			if tc.withStore {
				cfg.UltimateThinkLink = thinklink.NewStore(0)
			}

			if _, err := RunAgentLoop(context.Background(), cfg); err != nil {
				t.Fatalf("RunAgentLoop: %v", err)
			}

			if !hasEvent(pub, "context_emergency_compressed") {
				t.Fatal("expected emergency compression to run; threshold too high for the fixture?")
			}
			got := len(ultimateEvents(t, pub))
			if tc.wantResult && got == 0 {
				t.Error("ultimate compression did not fire although flag+store are both set")
			}
			if !tc.wantResult && got != 0 {
				t.Errorf("ultimate compression fired %d times but must not", got)
			}
			if mock.callCount != 1 {
				t.Errorf("main LLM calls = %d, want 1", mock.callCount)
			}
		})
	}
}

func TestRunAgentLoop_RecordsThoughtPlanIntoThinkLink(t *testing.T) {
	pub := &spyPublisher{}
	store := thinklink.NewStore(0)
	mock := &mockLLM{responses: []*llm.Response{
		{Choices: []llm.Choice{{
			Content: "<thought>\n" +
				"goal: verify thinklink recording\n" +
				"step: none yet\n" +
				"reason: need one action to probe the store\n" +
				"plan:\n- [>] call probe tool\n- [ ] report\n" +
				"</thought>",
			ToolCalls: []llm.ToolCall{{
				ID:       "call_thought_1",
				Type:     "function",
				Function: llm.FunctionCall{Name: "probe_tool", Arguments: `{}`},
			}},
		}}},
		{Choices: []llm.Choice{{Content: "done"}}},
	}}

	cfg := ExecutorConfig{
		SystemPrompt:      "You are a test agent.",
		UserInput:         "record my thoughts",
		Surface:           tools.NewSurfaceFromAdapters("test-agent", newFastAdapter("probe_tool", "probe", "ok")),
		LLM:               mock,
		MaxSteps:          2,
		StopOnFinish:      true,
		AgentName:         "thinklink-test",
		Publisher:         pub,
		UltimateThinkLink: store,
	}

	if _, err := RunAgentLoop(context.Background(), cfg); err != nil {
		t.Fatalf("RunAgentLoop: %v", err)
	}
	if got := store.Count(thinklink.KindThoughtPlan); got != 1 {
		t.Errorf("store T&P count = %d, want 1", got)
	}
	if !hasEvent(pub, "thinklink_entry") {
		t.Error("thinklink_entry must be published so the TUI panel can render it")
	}
}

func TestBrowserAgent_UltimateCompressionIsPerDelegation(t *testing.T) {
	loadTinyWindowCatalog(t, 100)
	pub := &spyPublisher{}
	mock := &mockLLM{model: tinyWindowModel, responses: []*llm.Response{
		{Choices: []llm.Choice{{Content: "first done"}}},
		{Choices: []llm.Choice{{Content: "second done"}}},
	}}

	agent := NewBrowserAgent(BrowserAgentParams{
		Publisher:  pub,
		Env:        stubEnv{},
		Flow:       stubFlow{},
		Browser:    &stubController{ok: true},
		BrowserCfg: config.DefaultBrowserConfig(),
		EnhancedCommanderCfg: config.EnhancedCommanderConfig{
			EnableContextCompression:    true,
			ContextCompressionThreshold: 8,
			ToolResultKeepTokens:        200,
			EnableUltimateCompression:   true,
		},
		LLM:      mock,
		MaxSteps: 1,
	})

	if _, err := agent.Run(context.Background(), strings.Repeat("first delegated browser task. ", 80)); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	if _, err := agent.Run(context.Background(), strings.Repeat("second delegated browser task. ", 80)); err != nil {
		t.Fatalf("second Run: %v", err)
	}

	evs := ultimateEvents(t, pub)
	if len(evs) != 2 {
		t.Fatalf("ultimate events = %d, want 2 (one per delegation)", len(evs))
	}
	for i, e := range evs {
		if got := e["user_inputs"]; got != 1 {
			t.Errorf("delegation %d rebuilt from %v user inputs, want 1 (store must not leak across delegations)", i+1, got)
		}
	}
}
