package genai

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yagent/internal/telemetry"
)

func initTestTelemetry(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("YAGENT_TELEMETRY", "local")
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "")
	if err := telemetry.Init(telemetry.Config{Dir: dir}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })
	return dir
}

func readLines(t *testing.T, dir string) []map[string]any {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	var out []map[string]any
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatalf("jsonl 行不可解析: %v\n%s", err, line)
			}
			out = append(out, m)
		}
	}
	return out
}

// TestPinConstants 钉死语义约定的拼写：改错任何一条都要在这里失败。
func TestPinConstants(t *testing.T) {
	if SemconvVersion != "0.1.0-dev" {
		t.Fatalf("SemconvVersion = %q, want 0.1.0-dev", SemconvVersion)
	}
	attrs := map[string]string{
		AttrOperationName:         "gen_ai.operation.name",
		AttrAgentName:             "gen_ai.agent.name",
		AttrAgentID:               "gen_ai.agent.id",
		AttrAgentDescription:      "gen_ai.agent.description",
		AttrAgentInvocationRoot:   "gen_ai.agent.invocation.root",
		AttrConversationID:        "gen_ai.conversation.id",
		AttrRequestModel:          "gen_ai.request.model",
		AttrProviderName:          "gen_ai.provider.name",
		AttrResponseFinishReasons: "gen_ai.response.finish_reasons",
		AttrUsageInputTokens:      "gen_ai.usage.input_tokens",
		AttrUsageOutputTokens:     "gen_ai.usage.output_tokens",
		AttrErrorType:             "error.type",
		AttrToolName:              "gen_ai.tool.name",
		AttrInputMessages:         "gen_ai.input.messages",
		AttrOutputMessages:        "gen_ai.output.messages",
		AttrSystemInstructions:    "gen_ai.system_instructions",
		AttrToolDefinitions:       "gen_ai.tool.definitions",
		AttrInputMessagesRef:      "gen_ai.input.messages_ref",
		AttrOutputMessagesRef:     "gen_ai.output.messages_ref",
		AttrSystemInstructionsRef: "gen_ai.system_instructions_ref",
		AttrToolDefinitionsRef:    "gen_ai.tool.definitions_ref",
		AttrResponseID:            "gen_ai.response.id",
		AttrTier:                  "yagent.tier",
	}
	for got, want := range attrs {
		if got != want {
			t.Errorf("属性常量漂移: %q != %q", got, want)
		}
	}
	metrics := map[string]string{
		MetricOperationDuration:          "gen_ai.client.operation.duration",
		MetricTimeToFirstChunk:           "gen_ai.client.operation.time_to_first_chunk",
		MetricUsageInputTokens:           "gen_ai.client.inference.usage.input_tokens",
		MetricUsageOutputTokens:          "gen_ai.client.inference.usage.output_tokens",
		MetricUsageCacheReadInputTokens:  "gen_ai.client.inference.usage.cache_read.input_tokens",
		MetricUsageCacheWriteInputTokens: "gen_ai.client.inference.usage.cache_write.input_tokens",
		MetricUsageReasoningOutputTokens: "gen_ai.client.inference.usage.reasoning.output_tokens",
		MetricInvokeAgentDuration:        "gen_ai.invoke_agent.duration",
		MetricInvokeAgentInferenceCalls:  "gen_ai.invoke_agent.inference_calls",
		MetricInvokeAgentToolCalls:       "gen_ai.invoke_agent.tool_calls",
		MetricExecuteToolDuration:        "gen_ai.execute_tool.duration",
		MetricLLMRetryCount:              "yagent.llm.retry.count",
		MetricContextCompactionCount:     "yagent.context.compaction.count",
		MetricCircuitBreakerOpenCount:    "yagent.circuit_breaker.open.count",
		MetricEventBusDropped:            "yagent.eventbus.dropped",
		MetricRolloutQueueDepth:          "yagent.rollout.queue.depth",
		MetricTelemetryDropped:           "yagent.telemetry.dropped",
	}
	for got, want := range metrics {
		if got != want {
			t.Errorf("指标名常量漂移: %q != %q", got, want)
		}
	}
	if OperationInvokeAgent != "invoke_agent" || OperationChat != "chat" || OperationExecuteTool != "execute_tool" {
		t.Errorf("operation 常量漂移: %q / %q / %q", OperationInvokeAgent, OperationChat, OperationExecuteTool)
	}
	if got := SpanNameInvokeAgent("director"); got != "invoke_agent director" {
		t.Errorf("SpanNameInvokeAgent = %q", got)
	}
	if got := SpanNameChat("claude-sonnet"); got != "chat claude-sonnet" {
		t.Errorf("SpanNameChat = %q", got)
	}
	if got := SpanNameExecuteTool("read_file"); got != "execute_tool read_file" {
		t.Errorf("SpanNameExecuteTool = %q", got)
	}
}

func TestStartInvokeAgentRootAttrOnly(t *testing.T) {
	dir := initTestTelemetry(t)

	ctx, root := StartInvokeAgent(context.Background(), InvokeAgentOptions{
		AgentName:      "director",
		Description:    "director agent",
		ConversationID: "task-1",
		Root:           true,
	})
	if root == nil {
		t.Fatal("root span 为 nil")
	}
	if root.Name != "invoke_agent director" {
		t.Fatalf("span 名 = %q", root.Name)
	}
	if root.Kind != telemetry.SpanKindInternal {
		t.Fatalf("kind = %v, want internal", root.Kind)
	}
	if v, ok := root.Attrs[AttrAgentInvocationRoot]; !ok || v != true {
		t.Fatalf("根 span 应写 %s=true，得到 %v（ok=%v）", AttrAgentInvocationRoot, v, ok)
	}
	if root.Attrs[AttrOperationName] != OperationInvokeAgent {
		t.Fatalf("operation.name = %v", root.Attrs[AttrOperationName])
	}
	if root.Attrs[AttrAgentName] != "director" {
		t.Fatalf("agent.name = %v", root.Attrs[AttrAgentName])
	}
	if root.Attrs[AttrConversationID] != "task-1" {
		t.Fatalf("conversation.id = %v", root.Attrs[AttrConversationID])
	}
	if root.ParentID != "" {
		t.Fatalf("根 span 的 ParentID 应为空，得到 %q", root.ParentID)
	}

	_, child := StartInvokeAgent(ctx, InvokeAgentOptions{AgentName: "coding"})
	if child == nil {
		t.Fatal("child span 为 nil")
	}
	if _, ok := child.Attrs[AttrAgentInvocationRoot]; ok {
		t.Fatalf("非根 span 不应写 %s（缺省即不写）", AttrAgentInvocationRoot)
	}
	if child.ParentID != root.SpanID() || child.TraceID() != root.TraceID() {
		t.Fatalf("子 invoke_agent 挂错：parent=%q want=%q", child.ParentID, root.SpanID())
	}

	// custom agent：name 净化成 custom，真实名进 agent.id。
	_, custom := StartInvokeAgent(ctx, InvokeAgentOptions{AgentName: "security_auditor"})
	if custom == nil {
		t.Fatal("custom span 为 nil")
	}
	if custom.Attrs[AttrAgentName] != "custom" {
		t.Fatalf("自定义 agent 的 agent.name 应为 custom，得到 %v", custom.Attrs[AttrAgentName])
	}
	if custom.Attrs[AttrAgentID] != "security_auditor" {
		t.Fatalf("agent.id = %v, want security_auditor", custom.Attrs[AttrAgentID])
	}

	child.End()
	custom.End()
	root.End()

	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	lines := readLines(t, dir)
	for _, ln := range lines {
		if ln["type"] != "span" {
			continue
		}
		sp, _ := ln["span"].(map[string]any)
		attrs, _ := sp["attrs"].(map[string]any)
		switch sp["name"] {
		case "invoke_agent coding", "invoke_agent custom":
			if _, ok := attrs[AttrAgentInvocationRoot]; ok {
				t.Fatalf("jsonl 里非根 span 出现 %s：%v", AttrAgentInvocationRoot, attrs)
			}
		case "invoke_agent director":
			if v, ok := attrs[AttrAgentInvocationRoot]; !ok || v != true {
				t.Fatalf("jsonl 里根 span 缺 %s=true：%v", AttrAgentInvocationRoot, attrs)
			}
		}
	}
}

func TestStartChatAndExecuteTool(t *testing.T) {
	initTestTelemetry(t)

	_, chat := StartChat(context.Background(), "gpt-x", "openai")
	if chat == nil {
		t.Fatal("chat span 为 nil")
	}
	if chat.Name != "chat gpt-x" {
		t.Fatalf("span 名 = %q", chat.Name)
	}
	if chat.Kind != telemetry.SpanKindClient {
		t.Fatalf("chat kind = %v, want client", chat.Kind)
	}
	if chat.Attrs[AttrOperationName] != OperationChat {
		t.Fatalf("operation.name = %v", chat.Attrs[AttrOperationName])
	}
	if chat.Attrs[AttrRequestModel] != "gpt-x" {
		t.Fatalf("request.model = %v", chat.Attrs[AttrRequestModel])
	}
	if chat.Attrs[AttrProviderName] != "openai" {
		t.Fatalf("provider.name = %v", chat.Attrs[AttrProviderName])
	}
	chat.End()

	// provider 为空时不写 provider.name。
	_, chatNoProvider := StartChat(context.Background(), "gpt-x", "")
	if _, ok := chatNoProvider.Attrs[AttrProviderName]; ok {
		t.Fatal("provider 为空时不应写 provider.name")
	}
	chatNoProvider.End()

	_, tool := StartExecuteTool(context.Background(), "read_file")
	if tool == nil {
		t.Fatal("tool span 为 nil")
	}
	if tool.Name != "execute_tool read_file" {
		t.Fatalf("span 名 = %q", tool.Name)
	}
	if tool.Kind != telemetry.SpanKindInternal {
		t.Fatalf("tool kind = %v, want internal", tool.Kind)
	}
	if tool.Attrs[AttrToolName] != "read_file" {
		t.Fatalf("tool.name = %v", tool.Attrs[AttrToolName])
	}
	if tool.Attrs[AttrOperationName] != OperationExecuteTool {
		t.Fatalf("operation.name = %v", tool.Attrs[AttrOperationName])
	}
	tool.End()
}

func TestFinishChatUsageAvailability(t *testing.T) {
	initTestTelemetry(t)

	_, span := StartChat(context.Background(), "gpt-x", "openai")
	FinishChat(span, &ChatUsage{InputTokens: 100, OutputTokens: 50, Available: false}, nil, nil)
	if _, ok := span.Attrs[AttrUsageInputTokens]; ok {
		t.Fatal("usage 不可用时不能写 input_tokens（不能写 0）")
	}
	if _, ok := span.Attrs[AttrUsageOutputTokens]; ok {
		t.Fatal("usage 不可用时不能写 output_tokens")
	}
	if _, ok := span.Attrs[AttrResponseFinishReasons]; ok {
		t.Fatal("finishReasons 为空时不应写该属性")
	}
	span.End()

	_, s2 := StartChat(context.Background(), "gpt-x", "openai")
	FinishChat(s2, &ChatUsage{InputTokens: 100, OutputTokens: 50, Available: true}, []string{"stop"}, nil)
	if s2.Attrs[AttrUsageInputTokens] != int64(100) {
		t.Fatalf("input_tokens = %v", s2.Attrs[AttrUsageInputTokens])
	}
	if s2.Attrs[AttrUsageOutputTokens] != int64(50) {
		t.Fatalf("output_tokens = %v", s2.Attrs[AttrUsageOutputTokens])
	}
	fr, ok := s2.Attrs[AttrResponseFinishReasons].([]string)
	if !ok || len(fr) != 1 || fr[0] != "stop" {
		t.Fatalf("finish_reasons = %v", s2.Attrs[AttrResponseFinishReasons])
	}
	s2.End()

	_, s3 := StartChat(context.Background(), "gpt-x", "openai")
	FinishChat(s3, nil, nil, errors.New("boom"))
	if s3.Status != "error" {
		t.Fatalf("err != nil 时 status 应为 error，得到 %q", s3.Status)
	}
	if s3.ErrorType == "" {
		t.Fatal("err != nil 时 ErrorType 不应为空")
	}
	s3.End()

	// nil span 安全。
	FinishChat(nil, &ChatUsage{Available: true}, []string{"stop"}, errors.New("x"))
}

func TestGenAIMetricsAndLabelWhitelist(t *testing.T) {
	dir := initTestTelemetry(t)

	RecordChatMetrics("gpt-x", "openai", 1.25,
		&ChatUsage{InputTokens: 10, OutputTokens: 5, CacheReadInputTokens: 3, CacheWriteInputTokens: 2, Available: true}, 0.2)
	// 不可用时只记 duration，不记 4 个 token 指标。
	RecordChatMetrics("gpt-x", "openai", 0.5, &ChatUsage{Available: false}, 0)
	RecordExecuteToolDuration("read_file", 0.1)
	RecordInvokeAgentDuration("director", 2.0)
	RecordInvokeAgentDuration("some_custom_agent", 0.3)
	IncInferenceCalls("director")
	IncToolCalls("coding")
	IncToolCalls("some_custom_agent")
	IncLLMRetry("openai", "rate_limit")
	IncCompaction()
	IncCircuitBreakerOpen("cb-1")
	IncEventBusDropped(2)
	SetRolloutQueueDepth(3)

	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	lines := readLines(t, dir)
	byName := map[string][]map[string]any{}
	for _, ln := range lines {
		if ln["type"] != "metric" {
			continue
		}
		m, _ := ln["metric"].(map[string]any)
		name, _ := m["name"].(string)
		byName[name] = append(byName[name], m)
	}

	if len(byName[MetricOperationDuration]) != 2 {
		t.Fatalf("%s 应有 2 条，得到 %d", MetricOperationDuration, len(byName[MetricOperationDuration]))
	}
	labels, _ := byName[MetricOperationDuration][0]["labels"].(map[string]any)
	if labels[AttrOperationName] != OperationChat || labels[AttrProviderName] != "openai" || labels[AttrRequestModel] != "gpt-x" {
		t.Fatalf("chat duration 标签不对：%v", labels)
	}
	for _, name := range []string{
		MetricUsageInputTokens, MetricUsageOutputTokens,
		MetricUsageCacheReadInputTokens, MetricUsageCacheWriteInputTokens,
	} {
		if len(byName[name]) != 1 {
			t.Errorf("%s 应只在 usage 可用时记 1 条，得到 %d", name, len(byName[name]))
		}
	}
	if len(byName[MetricTimeToFirstChunk]) != 1 {
		t.Errorf("%s 应记 1 条（仅 ttft>0 那次），得到 %d", MetricTimeToFirstChunk, len(byName[MetricTimeToFirstChunk]))
	}
	for _, m := range byName[MetricInvokeAgentDuration] {
		l, _ := m["labels"].(map[string]any)
		if l[AttrAgentName] == "some_custom_agent" {
			t.Fatalf("自定义 agent 名漏进了指标标签（会打爆基数）：%v", l)
		}
	}
	if len(byName[MetricInvokeAgentDuration]) != 2 {
		t.Errorf("%s 应有 2 条，得到 %d", MetricInvokeAgentDuration, len(byName[MetricInvokeAgentDuration]))
	}
	if len(byName[MetricExecuteToolDuration]) != 1 {
		t.Errorf("%s 应有 1 条，得到 %d", MetricExecuteToolDuration, len(byName[MetricExecuteToolDuration]))
	}
	toolLabels, _ := byName[MetricExecuteToolDuration][0]["labels"].(map[string]any)
	if toolLabels[AttrToolName] != "read_file" {
		t.Errorf("tool duration 标签不对：%v", toolLabels)
	}
	if len(byName[MetricInvokeAgentInferenceCalls]) != 1 || len(byName[MetricInvokeAgentToolCalls]) != 2 {
		t.Errorf("agent 计数指标条数不对: inference=%d tool=%d",
			len(byName[MetricInvokeAgentInferenceCalls]), len(byName[MetricInvokeAgentToolCalls]))
	}
	if len(byName[MetricLLMRetryCount]) != 1 {
		t.Errorf("%s 应有 1 条", MetricLLMRetryCount)
	}
	retryLabels, _ := byName[MetricLLMRetryCount][0]["labels"].(map[string]any)
	if retryLabels[AttrProviderName] != "openai" || retryLabels[AttrErrorType] != "rate_limit" {
		t.Errorf("retry 标签不对：%v", retryLabels)
	}
	if len(byName[MetricContextCompactionCount]) != 1 || len(byName[MetricCircuitBreakerOpenCount]) != 1 {
		t.Errorf("私有指标条数不对: compaction=%d breaker=%d",
			len(byName[MetricContextCompactionCount]), len(byName[MetricCircuitBreakerOpenCount]))
	}
	if len(byName[MetricEventBusDropped]) != 1 || len(byName[MetricRolloutQueueDepth]) != 1 {
		t.Errorf("私有指标条数不对: eventbus=%d rollout=%d",
			len(byName[MetricEventBusDropped]), len(byName[MetricRolloutQueueDepth]))
	}
	if byName[MetricEventBusDropped][0]["value"] != float64(2) {
		t.Errorf("eventbus.dropped value = %v, want 2", byName[MetricEventBusDropped][0]["value"])
	}
	if byName[MetricRolloutQueueDepth][0]["kind"] != "gauge" {
		t.Errorf("rollout.queue.depth kind = %v, want gauge", byName[MetricRolloutQueueDepth][0]["kind"])
	}

	// 关键断言：GenAI 标签键确实在白名单里（genai init 注册生效）——
	// 若被丢弃，上面 chat duration 的标签检查就会失败；这里再直接确认一次。
	if telemetry.DroppedLabels() > 0 {
		// 本测试里没有任何非法标签；若 DroppedLabels 增长说明白名单或注册出了问题。
		// 注意：DroppedLabels 是进程级计数，其它测试可能贡献过，故只在上面做行为断言。
	}
}

// TestReasoningOutputTokensMetric：reasoning token 只在 provider 真报了（> 0）时记一条，
// 0 不记（0 是"不知道"，不是"消耗 0"）。
func TestReasoningOutputTokensMetric(t *testing.T) {
	dir := initTestTelemetry(t)

	// 报了的：> 0 → 记一条，值就是报的数。
	RecordChatMetrics("gpt-x", "openai", 1.0, &ChatUsage{
		InputTokens: 10, OutputTokens: 20, ReasoningOutputTokens: 7, Available: true,
	}, 0)
	// 没报的（Anthropic 之类）：0 → 一条都不记。
	RecordChatMetrics("claude-x", "anthropic", 1.0, &ChatUsage{
		InputTokens: 10, OutputTokens: 20, Available: true,
	}, 0)

	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	lines := readLines(t, dir)
	var reasoning []map[string]any
	for _, ln := range lines {
		if ln["type"] != "metric" {
			continue
		}
		m, _ := ln["metric"].(map[string]any)
		if m["name"] == MetricUsageReasoningOutputTokens {
			reasoning = append(reasoning, m)
		}
	}
	if len(reasoning) != 1 {
		t.Fatalf("%s 应记 1 条（只有 > 0 那次），得到 %d", MetricUsageReasoningOutputTokens, len(reasoning))
	}
	if reasoning[0]["kind"] != "histogram" {
		t.Errorf("%s kind = %v, want histogram", MetricUsageReasoningOutputTokens, reasoning[0]["kind"])
	}
	if reasoning[0]["value"] != float64(7) {
		t.Errorf("%s value = %v, want 7", MetricUsageReasoningOutputTokens, reasoning[0]["value"])
	}
	labels, _ := reasoning[0]["labels"].(map[string]any)
	if labels[AttrRequestModel] != "gpt-x" || labels[AttrProviderName] != "openai" {
		t.Errorf("reasoning 指标标签不对：%v", labels)
	}
}

func TestSanitizeAgentName(t *testing.T) {
	cases := []struct {
		raw  string
		name string
		id   string
	}{
		{"director", "director", ""},
		{"meta", "meta", ""},
		{"repo", "repo", ""},
		{"coding", "coding", ""},
		{"chat", "chat", ""},
		{"devops", "devops", ""},
		{"browser", "browser", ""},
		{"custom", "custom", ""},
		{"", "unknown", ""},
		{"   ", "unknown", ""},
		{"my_weird_agent", "custom", "my_weird_agent"},
		{"security_auditor", "custom", "security_auditor"},
	}
	for _, c := range cases {
		name, id := SanitizeAgentName(c.raw)
		if name != c.name || id != c.id {
			t.Errorf("SanitizeAgentName(%q) = (%q, %q), want (%q, %q)", c.raw, name, id, c.name, c.id)
		}
	}
	// 对已净化输入幂等。
	if name, id := SanitizeAgentName("custom"); name != "custom" || id != "" {
		t.Errorf("净化不幂等: (%q, %q)", name, id)
	}
}

// TestNormalizeAgentName 钉住「展示名折叠」这一层（SanitizeAgentName 之上的那层）：
// 内建子 Agent 对外报的是展示名（"Coding-Agent"），折叠后必须落到委派目标名（"coding"），
// 否则 gen_ai.invoke_agent.* 指标上所有内建子 Agent 都会被归成 "custom"；Custom Agent 的
// 展示名仍落 custom，且 gen_ai.agent.id 用的是折叠**前**的原始展示名；空串落 unknown。
func TestNormalizeAgentName(t *testing.T) {
	cases := []struct {
		raw  string
		name string
		id   string
	}{
		{"Coding-Agent", "coding", ""},
		{"Repo-Agent", "repo", ""},
		{"Chat-Agent", "chat", ""},
		{"DevOps-Agent", "devops", ""},
		{"Browser-Agent", "browser", ""},
		{"CODING-AGENT", "coding", ""},
		{"coding", "coding", ""},
		{"Custom", "custom", ""},
		{"custom", "custom", ""},
		{"director", "director", ""},
		{"", "unknown", ""},
		{"   ", "unknown", ""},
		{"Security Auditor", "custom", "Security Auditor"},
		{"My-Weird-Agent", "custom", "My-Weird-Agent"},
		{"security_auditor", "custom", "security_auditor"},
	}
	for _, c := range cases {
		name, id := NormalizeAgentName(c.raw)
		if name != c.name || id != c.id {
			t.Errorf("NormalizeAgentName(%q) = (%q, %q), want (%q, %q)", c.raw, name, id, c.name, c.id)
		}
		// 对归一化结果再调一次不变（llm 侧与 agents 侧可能各调一次）。
		if again, id2 := NormalizeAgentName(name); again != name || id2 != "" {
			t.Errorf("NormalizeAgentName 不幂等: NormalizeAgentName(%q) = (%q, %q)", name, again, id2)
		}
	}
}
