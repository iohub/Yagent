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

// 本包的测试二进制不调用 models.Load，目录未加载时 ContextWindow 恒为 0，
// 于是第一档（软阈值）直接采用 Compression.Threshold —— 下面的极小阈值可用。
// 第二/三档的门是 hard：未知窗口时是 180000，小夹具够不到；需要它们可达的用例
// 用 loadTinyWindowCatalog 注入一个只含 test/tiny-window 的微型目录把窗口缩下来。

// tinyWindowModel 是微型窗口目录里的测试模型名（只在本文件用，不与其它用例的模型名相撞）。
const tinyWindowModel = "test/tiny-window"

// loadTinyWindowCatalog 注入只含 tinyWindowModel、窗口为 window 的模型目录。
// 窗口 100 ⇒ soft = min(configured, 75)、hard = min(180000, 90) = 90，极小夹具即可触发第二/三档。
// 目录是包级全局状态：用例结束必须还原成空目录（本包平时就是未加载状态），
// 免得后续用例意外命中窗口。本包没有 t.Parallel 的压缩用例，串行即可。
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

// textOnlyMock 返回一步就收尾的引擎（StopOnFinish 下文本回复即结束）。
func textOnlyMock(text string) *mockLLM {
	return &mockLLM{responses: []*llm.Response{{Choices: []llm.Choice{{Content: text}}}}}
}

// TestRunAgentLoop_CompressionEventFeedsTUIPanel 把生产端与展示端钉在一条真实链上。
//
// 这条测试的存在理由是一次真 bug：TUI 按 `[]interface{}` 断言 truncated_tools，
// 而两个发布方送的是 `[]map[string]interface{}`（总线在 TUI 这条路上不做 JSON 往返），
// 于是 ⧉ 面板的 cut: 榜与 ctrl+l 的截断明细在真机上永远为空 —— 而两侧各自的单测都是绿的。
// 只有让**真实的 RunAgentLoop** 送出事件，再检查它的具体 Go 类型与 rollout 字段，
// 这类"接口对得上、形状对不上"的错误才无处藏身。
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

	// 1) 发布方送出的具体类型，必须就是 TUI 的 compressionToolEntries 吃得到的形状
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

	// 2) rollout 必须带 kind/saved_tokens —— 否则 /resume 后 ⧉ 段只能靠 Summary 前缀猜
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

	// 3) 诊断字段必须真落进 rollout（子 Agent 侧的 compacted 写点与 Director 同源）：
	// 事后看文件就能知道这条记录是按哪个阈值、对哪个模型判出来的、本地估了多少。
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

// TestRunAgentLoop_UltimateCompressionNeedsFlagAndStore 第三档的两个条件缺一不可：
// 只给 store 会让 [enhanced_commander] enable_ultimate_compression = false 变成空头承诺，
// 只给 flag 则没有重建原料。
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
			// 第二/三档的门是 hard：微型窗口（100）⇒ hard = 90，系统提示本身（≈400 token）
			// 就超过它，于是"紧急压缩后系统提示仍超 hard"这一条仍然把第三档逼出来。
			loadTinyWindowCatalog(t, 100)
			pub := &spyPublisher{}
			mock := textOnlyMock("done")
			mock.model = tinyWindowModel

			cfg := ExecutorConfig{
				// 系统提示必须大到第二档也压不进阈值：第二档只截 user 消息，
				// 截完仍超限才会把第三档的条件逼出来。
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

			// 第二档应当始终可达（它只依赖 Compression.Enabled）。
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

// TestRunAgentLoop_RecordsThoughtPlanIntoThinkLink 主循环必须把 assistant 的 <thought>
// 块写进注入的 store 并发 thinklink_entry —— 这是第三档唯一的重建原料，
// 也是 TUI thinklink 面板的数据来源。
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

// TestBrowserAgent_UltimateCompressionIsPerDelegation BrowserAgent 实例被 Director 与
// Coding 的 delegate_browser 共用，而 RebuildPrompt 会保留全部用户输入：
// store 若跨委派复用，第二次终极压缩会把第一次的任务一起塞回上下文。
func TestBrowserAgent_UltimateCompressionIsPerDelegation(t *testing.T) {
	// 同 TestRunAgentLoop_UltimateCompressionNeedsFlagAndStore：第三档要可达，hard 必须小到
	// 系统提示一档就超过它 —— 用微型窗口目录把 hard 压到 90。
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
		// 下面写的是 config 层（TOML 键）的字段名，不是执行层选项：本用例走的是
		// "配置文件 → 装配 → 执行层"的真实路径，执行层载体只有一个 ExecutorConfig.Compression，
		// 由 compressionOptionsFromConfig 单点转换出来。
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
