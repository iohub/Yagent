package director

import (
	"bytes"
	"context"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"yagent/internal/compression"
	"yagent/internal/config"
	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/models"
	"yagent/internal/thinklink"
)

func loadCompressionCatalog(t *testing.T) {
	t.Helper()
	const catalog = `{
	  "deepseek/deepseek-v4-pro": {"limit": {"context": 1000000}},
	  "acme/mid-window": {"limit": {"context": 128000}},
	  "acme/half-m": {"limit": {"context": 500000}}
	}`
	if err := models.Load(fstest.MapFS{models.CatalogPath: &fstest.MapFile{Data: []byte(catalog)}}); err != nil {
		t.Fatalf("models.Load() error = %v", err)
	}
	t.Cleanup(func() {
		_ = models.Load(fstest.MapFS{models.CatalogPath: &fstest.MapFile{Data: []byte("{}")}})
	})
}

type namedPlannerLLM struct {
	*fakePlannerLLM
	name string
}

func (n *namedPlannerLLM) Model() string { return n.name }

func TestThresholdPrecedence(t *testing.T) {
	loadCompressionCatalog(t)
	clearEnv := func(t *testing.T) { t.Setenv(compression.EnvThreshold, "") }

	t.Run("env > configured > default", func(t *testing.T) {
		clearEnv(t)
		wantHard := max(compression.DefaultContextCompressionHardThreshold, compression.DefaultContextCompressionThreshold)
		if soft, hard := compression.ResolveThresholds("acme/unknown-model", 0); soft != compression.DefaultContextCompressionThreshold || hard != wantHard {
			t.Errorf("默认：soft/hard = %d/%d, want %d/%d（hard 被 soft 抬高）",
				soft, hard, compression.DefaultContextCompressionThreshold, wantHard)
		}
		if soft, _ := compression.ResolveThresholds("acme/unknown-model", 50000); soft != 50000 {
			t.Errorf("configured=50000：soft = %d, want 50000", soft)
		}
		t.Setenv(compression.EnvThreshold, "3000")
		if soft, _ := compression.ResolveThresholds("acme/unknown-model", 50000); soft != 3000 {
			t.Errorf("env=3000 + configured=50000：soft = %d, want 3000（env 必须胜出）", soft)
		}
		t.Setenv(compression.EnvThreshold, "abc")
		if soft, _ := compression.ResolveThresholds("acme/unknown-model", 50000); soft != 50000 {
			t.Errorf("非法 env：soft = %d, want 回落到 configured 50000", soft)
		}
	})

	t.Run("1M 目录窗口不再放行 300K 的会话", func(t *testing.T) {
		clearEnv(t)
		const model = "deepseek/deepseek-v4-pro"
		info := compression.ResolveThresholdInfo(model, 0)
		if info.Window != 1000000 {
			t.Fatalf("目录窗口 = %d, want 1000000（夹具没命中目录）", info.Window)
		}
		if info.Soft != compression.DefaultContextCompressionThreshold {
			t.Errorf("soft = %d, want 默认 %d —— 目录只是上限，configured=0 时不该抬到 750000",
				info.Soft, compression.DefaultContextCompressionThreshold)
		}
		if info.SoftSource != "default" {
			t.Errorf("soft 来源 = %q, want default", info.SoftSource)
		}
		if got := compression.ResolveThreshold(model, 0); got != int(1000000*compression.ContextWindowRatio) {
			t.Errorf("ResolveThreshold = %d, want %d（重放预算语义不得被本批改动）",
				got, int(1000000*compression.ContextWindowRatio))
		}
		msgs := []llm.Message{{Role: llm.RoleSystem, Content: "s"}, {Role: llm.RoleUser, Content: "u"}}
		prefix := compression.Prefix{Tokens: 300000, Len: 2, LastInput: 300000}
		if !compression.OverThreshold(msgs, prefix, info.Soft) {
			t.Error("300K 的计量在 soft=256000 下没判超阈（750K 的目录阈值还在放行）")
		}
	})

	t.Run("目录是上限不是默认值", func(t *testing.T) {
		clearEnv(t)
		info := compression.ResolveThresholdInfo("acme/mid-window", 0)
		if want := int(128000 * compression.ContextWindowRatio); info.Soft != want || info.SoftSource != "catalog" {
			t.Errorf("soft = %d (%s), want %d (catalog)", info.Soft, info.SoftSource, want)
		}
		if want := int(128000 * compression.ContextWindowRatioHard); info.Hard != want || info.HardSource != "catalog" {
			t.Errorf("hard = %d (%s), want %d (catalog)", info.Hard, info.HardSource, want)
		}
		if info.Hard < info.Soft {
			t.Errorf("hard %d < soft %d：硬门不得比软门更早触发", info.Hard, info.Soft)
		}
		if soft, _ := compression.ResolveThresholds("acme/mid-window", 50000); soft != 50000 {
			t.Errorf("configured=50000：soft = %d, want 50000", soft)
		}
		t.Setenv(compression.EnvThreshold, "900000")
		if soft, _ := compression.ResolveThresholds("acme/half-m", 0); soft != int(500000*compression.ContextWindowRatio) {
			t.Errorf("env=900000 + 500k 窗口：soft = %d, want 目录上限 %d", soft, int(500000*compression.ContextWindowRatio))
		}
		t.Setenv(compression.EnvThreshold, "")
	})

	t.Run("hard 不得低于 soft", func(t *testing.T) {
		clearEnv(t)
		if soft, hard := compression.ResolveThresholds("acme/half-m", 190000); soft != 190000 || hard != 190000 {
			t.Errorf("500k 窗口 + configured 190000：soft/hard = %d/%d, want 190000/190000", soft, hard)
		}
		if soft, hard := compression.ResolveThresholds("acme/unknown-model", 250000); soft != 250000 || hard != 250000 {
			t.Errorf("未收录模型 + configured 250000：soft/hard = %d/%d, want 250000/250000", soft, hard)
		}
	})
}

const minimalConfigBody = `
[llm]
use_provider = "main"

[llm.providers.main]
model = "m-main"
api_base_url = "http://127.0.0.1:1"
api_key = "k"
`

func writeTempConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func TestExplicitDisabled(t *testing.T) {
	on, err := config.LoadFromFile(writeTempConfig(t, minimalConfigBody))
	if err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	if !on.EnhancedCommander.ContextCompressionEnabled() {
		t.Error("没写 [compression] 时应缺省启用（level 缺省 full）")
	}
	if on.EnhancedCommander.ContextCompressionExplicitlyDisabled() {
		t.Error("没写 [compression] 不该被记成\"显式关闭\"")
	}
	if !on.EnhancedCommander.EnableContextCompression || !on.EnhancedCommander.EnableUltimateCompression {
		t.Error("validate() 没有把缺省生效值写回字段（事后直接读字段的路径会看到 false）")
	}

	explicitOn, err := config.LoadFromFile(writeTempConfig(t, minimalConfigBody+"\n[compression]\nlevel = \"full\"\n"))
	if err != nil {
		t.Fatalf("LoadFromFile(显式 full): %v", err)
	}
	if !explicitOn.EnhancedCommander.ContextCompressionEnabled() || explicitOn.EnhancedCommander.ContextCompressionExplicitlyDisabled() {
		t.Error("显式 full 应启用且不算显式关闭")
	}

	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	off, err := config.LoadFromFile(writeTempConfig(t, minimalConfigBody+"\n[compression]\nlevel = \"off\"\n"))
	if err != nil {
		t.Fatalf("LoadFromFile(显式 off): %v", err)
	}
	if off.EnhancedCommander.ContextCompressionEnabled() {
		t.Error("level = \"off\" 时 ContextCompressionEnabled() = true")
	}
	if !off.EnhancedCommander.ContextCompressionExplicitlyDisabled() {
		t.Error("level = \"off\" 没被记成\"显式关闭\"")
	}
	if off.EnhancedCommander.EnableContextCompression {
		t.Error("level = \"off\" 被 validate 写回 true —— 存在性判定没接上")
	}
	if !strings.Contains(buf.String(), "主动上下文压缩已禁用") {
		t.Errorf("显式 off 没打 warn 日志：%q", buf.String())
	}
}

func TestProviderFloorReset(t *testing.T) {
	const hard = compression.DefaultContextCompressionHardThreshold
	msgs := []llm.Message{
		{Role: llm.RoleSystem, Content: "system prompt"},
		{Role: llm.RoleUser, Content: "task"},
	}
	if local := compression.EstimateMessagesTokens(msgs); local >= hard {
		t.Fatalf("夹具本地估算 %d 已超过硬阈值 %d（floor 就没有区分度了）", local, hard)
	}

	floor := compression.Prefix{LastInput: 200000}
	if !compression.OverThreshold(msgs, floor, hard) {
		t.Error("prefix 不可用时 LastInput floor 没生效：200000 被本地估算放行了")
	}

	afterNoUsage := compression.Prefix{Tokens: 200000, Len: 2, LastInput: 200000}.Refresh(&llm.Response{}, nil, 2)
	if afterNoUsage.Tokens != 0 || afterNoUsage.Len != 0 {
		t.Errorf("缺 usage 后 Tokens/Len = %d/%d, want 0/0（增量计量应作废）", afterNoUsage.Tokens, afterNoUsage.Len)
	}
	if afterNoUsage.LastInput != 200000 {
		t.Errorf("缺 usage 后 LastInput = %d, want 保留 200000", afterNoUsage.LastInput)
	}
	if !compression.OverThreshold(msgs, afterNoUsage, hard) {
		t.Error("缺 usage 之后 floor 丢了：判定回落成本地估算而放行")
	}

	journal := thinklink.NewStore(0)
	p := NewPlanner(PlannerConfig{
		LLM:        &fakePlannerLLM{steps: []fakeLLMStep{{resp: textResp("unused")}}},
		Journal:    journal,
		Compressor: compression.NewContextCompressor(nil, "director", journal),
		Prompts:    func(_ context.Context, _ PromptInput) (string, error) { return "SYSTEM_PROMPT", nil },
		MaxSteps:   1,
		LLMTimeout: 30 * time.Second,
		Compression: compression.Options{
			Enabled:    true,
			Threshold:  2000,
			KeepTokens: 8,
		},
	}, newState(false))

	big := []llm.Message{
		{Role: llm.RoleSystem, Content: "SYSTEM_PROMPT"},
		{Role: llm.RoleUser, Content: "task"},
		{Role: llm.RoleAssistant, Content: "calling"},
		{Role: llm.RoleTool, ToolName: "echo_tool", ToolCallID: "c1", Content: strings.Repeat("tool output line. ", 200)},
	}
	compacted := 0
	gotMsgs, gotPrefix := p.applyContextCompression(context.Background(), big, floor, nil,
		func(memory.CompactedPayload) { compacted++ })
	if gotPrefix != (compression.Prefix{}) {
		t.Errorf("压缩重写后 measured = %+v, want 零值（LastInput floor 必须一起清零）", gotPrefix)
	}
	if len(gotMsgs) != 2 {
		t.Errorf("紧急压缩后消息数 = %d, want 2（[system, user] 重写）", len(gotMsgs))
	}
	if compacted == 0 {
		t.Error("emergency 没写 compacted 快照 —— 夹具不成立")
	}
	if compression.OverThreshold(gotMsgs, gotPrefix, hard) {
		t.Error("重置后的 measured + 重写列表仍判超阈：下一步会立刻再压一次")
	}
}

// Reason / Threshold / Model / ContextWindow / PrefixTokens / EstimatedTokens / Bias
func TestCompressionDiagnostics(t *testing.T) {
	loadCompressionCatalog(t)
	t.Setenv(compression.EnvThreshold, "")

	const model = "deepseek/deepseek-v4-pro"
	const window = 1000000
	journal := thinklink.NewStore(0)
	var captured []memory.CompactedPayload
	p := NewPlanner(PlannerConfig{
		LLM:        &namedPlannerLLM{fakePlannerLLM: &fakePlannerLLM{}, name: model},
		Publisher:  &fakePlannerPublisher{},
		Journal:    journal,
		Compressor: compression.NewContextCompressor(nil, "director", journal),
		Prompts:    func(_ context.Context, _ PromptInput) (string, error) { return "SYSTEM_PROMPT", nil },
		MaxSteps:   1,
		LLMTimeout: 30 * time.Second,
		Compression: compression.Options{
			Enabled:    true,
			Threshold:  2000,
			KeepTokens: 8,
		},
	}, newState(false))
	compact := func(pl memory.CompactedPayload) { captured = append(captured, pl) }

	mkMsgs := func() []llm.Message {
		return []llm.Message{
			{Role: llm.RoleSystem, Content: "SYSTEM_PROMPT"},
			{Role: llm.RoleUser, Content: "task"},
			{Role: llm.RoleAssistant, Content: "calling", ToolCalls: []llm.ToolCall{{
				ID: "c1", Type: "function",
				Function: llm.FunctionCall{Name: "echo_tool", Arguments: "{}"},
			}}},
			{Role: llm.RoleTool, ToolName: "echo_tool", ToolCallID: "c1",
				Content: strings.Repeat("observed output line that is quite long. ", 400)},
		}
	}

	msgs := mkMsgs()
	estBefore := compression.EstimateMessagesTokens(msgs)
	prefix := compression.Prefix{Tokens: 3000, Len: 2, LastInput: 3000}
	_, _ = p.applyContextCompression(context.Background(), msgs, prefix, nil, compact)
	if len(captured) != 1 {
		t.Fatalf("第一档 compacted 快照 = %d 条, want 1", len(captured))
	}
	rule := captured[0]
	if rule.Kind != memory.CompactionKindRule {
		t.Errorf("Kind = %q, want %q", rule.Kind, memory.CompactionKindRule)
	}
	if rule.Reason != memory.CompactionReasonThreshold {
		t.Errorf("Reason = %q, want %q", rule.Reason, memory.CompactionReasonThreshold)
	}
	if rule.Model != model {
		t.Errorf("Model = %q, want %q", rule.Model, model)
	}
	if rule.ContextWindow != window {
		t.Errorf("ContextWindow = %d, want %d", rule.ContextWindow, window)
	}
	if rule.Threshold != 2000 {
		t.Errorf("Threshold = %d, want 2000（第一档记 soft）", rule.Threshold)
	}
	if rule.PrefixTokens != 3000 {
		t.Errorf("PrefixTokens = %d, want 3000", rule.PrefixTokens)
	}
	if rule.EstimatedTokens != estBefore {
		t.Errorf("EstimatedTokens = %d, want %d（判定前的整份列表估算）", rule.EstimatedTokens, estBefore)
	}
	wantBias := 3000 / float64(estBefore)
	if math.Abs(rule.Bias-wantBias) > 1e-9 {
		t.Errorf("Bias = %f, want %f（provider 实测 / 本地估算）", rule.Bias, wantBias)
	}

	captured = nil
	msgs = mkMsgs()
	estBefore = compression.EstimateMessagesTokens(msgs)
	prefix = compression.Prefix{Tokens: 200000, Len: 2, LastInput: 200000}
	gotMsgs, gotPrefix := p.applyContextCompression(context.Background(), msgs, prefix, nil, compact)
	var emergency *memory.CompactedPayload
	for i := range captured {
		if captured[i].Kind == memory.CompactionKindEmergency {
			emergency = &captured[i]
		}
	}
	if emergency == nil {
		t.Fatalf("第二档没触发（hard=%d，prefix=%+v）", compression.DefaultContextCompressionHardThreshold, prefix)
	}
	if emergency.Threshold != compression.DefaultContextCompressionHardThreshold {
		t.Errorf("Threshold = %d, want %d（第二档记 hard）", emergency.Threshold, compression.DefaultContextCompressionHardThreshold)
	}
	if emergency.Reason != memory.CompactionReasonThreshold {
		t.Errorf("Reason = %q, want %q", emergency.Reason, memory.CompactionReasonThreshold)
	}
	if emergency.Model != model || emergency.ContextWindow != window {
		t.Errorf("Model/ContextWindow = %q/%d, want %q/%d", emergency.Model, emergency.ContextWindow, model, window)
	}
	if emergency.PrefixTokens != 200000 {
		t.Errorf("PrefixTokens = %d, want 200000", emergency.PrefixTokens)
	}
	if emergency.EstimatedTokens != estBefore {
		t.Errorf("EstimatedTokens = %d, want %d（取判定前的快照，不受分档动手先后影响）", emergency.EstimatedTokens, estBefore)
	}
	if gotPrefix != (compression.Prefix{}) {
		t.Errorf("压缩后 measured = %+v, want 零值", gotPrefix)
	}
	if len(gotMsgs) != 2 {
		t.Errorf("紧急压缩后消息数 = %d, want 2", len(gotMsgs))
	}
}

func TestCompressionConfigSnapshotAndTokenDiagInRollout(t *testing.T) {
	w, path := newExitTestWriter(t, "task-p0a-config-snapshot")
	tools := &fakePlannerTools{state: newState(false), results: map[string]string{"delegate_sub_agent": "DELEGATED_OK"}}
	eng := &fakePlannerLLM{steps: []fakeLLMStep{
		{resp: withUsage(toolCallResp("call-1", "delegate_sub_agent", `{"agent":"coder","task":"do it"}`), 5000)},
		{resp: textResp("FINAL_ANSWER")},
	}}
	p := NewPlanner(PlannerConfig{
		LLM:        eng,
		Rollout:    w,
		Journal:    thinklink.NewStore(0),
		Tools:      tools,
		Prompts:    func(_ context.Context, _ PromptInput) (string, error) { return "SYSTEM_PROMPT", nil },
		MaxSteps:   5,
		LLMTimeout: 30 * time.Second,
		Compression: compression.Options{
			Enabled:         true,
			UltimateEnabled: true,
		},
		ConfigPath:                    "/tmp/p0a/config.toml",
		CompressionExplicitlyDisabled: true,
	}, tools.state)
	if _, err := p.Run(context.Background(), PlanInput{Input: "SNAPSHOT_TASK"}); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	w.Close()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read rollout: %v", err)
	}
	s := string(raw)
	for _, want := range []string{
		`"type":"compression_config"`,
		`"model":"fake-model"`,
		`"config_path":"/tmp/p0a/config.toml"`,
		`"compression_enabled":true`,
		`"compression_explicitly_disabled":true`,
		`"ultimate_enabled":true`,
		`"context_window":0`,
		`"soft_threshold":256000`,
		`"soft_source":"default"`,
		`"hard_threshold":256000`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("rollout 里缺少 %s", want)
		}
	}
	for _, want := range []string{`"type":"token_count"`, `"diagnostics"`, `"provider_tokens":5000`, `"prefix_tokens":5000`} {
		if !strings.Contains(s, want) {
			t.Errorf("rollout 的 token_count 缺少 %s", want)
		}
	}
}
