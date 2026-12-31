package llm_test

// tracing_test.go — TracingEngine 的 hermetic 测试（不访问网络 / 不需要 API key）。
//
// 断言的是**落到本地 jsonl 的真实记录**（设计文档 §9：遥测只写文件），而不是内部方法调用的
// 次数：Init(Dir=t.TempDir()) → 调 GenerateContent → Shutdown（flush）→ 读 *.jsonl。
//
// 遥测是进程级单例：本文件所有用例串行执行（不写 t.Parallel），每个用例自建自清。
// 本文件是 package llm_test（外部测试包）：internal/llm/scripted 反过来 import llm，
// 包内测试文件 import 它会成环。

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"yagent/internal/llm"
	"yagent/internal/llm/scripted"
	"yagent/internal/telemetry"
	"yagent/internal/telemetry/genai"
)

// setupTelemetry 把全局遥测指到 t.TempDir()（local 模式），并注册 Cleanup 兜底关停。
func setupTelemetry(t *testing.T) string {
	t.Helper()
	t.Setenv("YAGENT_TELEMETRY", "local")
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "")
	dir := t.TempDir()
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: dir}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })
	return dir
}

// flushTelemetry 落盘（Shutdown 等后台 goroutine 把缓冲写完才返回），读完文件前的必经一步。
func flushTelemetry(t *testing.T) {
	t.Helper()
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("telemetry.Shutdown: %v", err)
	}
}

// readJSONLines 读取 dir 下全部 *.jsonl 并逐行解析。
func readJSONLines(t *testing.T, dir string) []map[string]any {
	t.Helper()
	lines, err := telemetry.ReadTraceLines(dir)
	if err != nil {
		t.Fatalf("读 trace 落盘: %v", err)
	}
	if len(lines) == 0 {
		t.Fatalf("%s 下没有任何 trace 落盘（遥测没有落盘）", dir)
	}
	return lines
}

// spanLines 过滤出 span 行（type == "span"），返回 span 载荷。
func spanLines(t *testing.T, lines []map[string]any) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range lines {
		if l["type"] != "span" {
			continue
		}
		sp, ok := l["span"].(map[string]any)
		if !ok {
			t.Fatalf("span 行缺 span 载荷: %v", l)
		}
		out = append(out, sp)
	}
	return out
}

// metricByName 找第一条指定名字的 metric 行（返回 metric 载荷）。
func metricByName(t *testing.T, lines []map[string]any, name string) map[string]any {
	t.Helper()
	for _, l := range lines {
		if l["type"] != "metric" {
			continue
		}
		m, ok := l["metric"].(map[string]any)
		if !ok {
			t.Fatalf("metric 行缺 metric 载荷: %v", l)
		}
		if m["name"] == name {
			return m
		}
	}
	t.Fatalf("没有找到指标 %q（已落盘 %d 行）", name, len(lines))
	return nil
}

// hasMetric 判断某指标名是否出现。
func hasMetric(lines []map[string]any, name string) bool {
	for _, l := range lines {
		if l["type"] != "metric" {
			continue
		}
		if m, ok := l["metric"].(map[string]any); ok && m["name"] == name {
			return true
		}
	}
	return false
}

func attrsOf(t *testing.T, span map[string]any) map[string]any {
	t.Helper()
	attrs, ok := span["attrs"].(map[string]any)
	if !ok {
		t.Fatalf("span 缺 attrs: %v", span)
	}
	return attrs
}

func labelsOf(t *testing.T, metric map[string]any) map[string]any {
	t.Helper()
	labels, ok := metric["labels"].(map[string]any)
	if !ok {
		t.Fatalf("metric 缺 labels: %v", metric)
	}
	return labels
}

// TestTracingEngine_ChatSpanAndMetrics：一次成功调用的 span 属性与指标全量断言。
func TestTracingEngine_ChatSpanAndMetrics(t *testing.T) {
	dir := setupTelemetry(t)
	// 正文属性要显式开：默认档位是 off（不上报消息体），本用例断言 prompt.N /
	// completion.N 这组正文键，所以把运行期 override 拨到 full（用完复位，避免污染其他用例）。
	telemetry.SetContentMode(telemetry.ContentFull)
	t.Cleanup(telemetry.ResetContentMode)

	inner := scripted.NewForIdentity("coding", []scripted.Step{
		func(messages []llm.Message, tools []llm.ToolDef) *llm.Response {
			return &llm.Response{
				Choices: []llm.Choice{{Content: "hello", FinishReason: llm.FinishStop}},
				Usage: &llm.TokenUsage{
					PromptTokens:             11,
					CompletionTokens:         7,
					CacheReadInputTokens:     3,
					CacheCreationInputTokens: 2,
					// TotalInputTokens > 0 时必须优先用它（含缓存命中的输入口径）。
					TotalInputTokens: 12,
				},
			}
		},
	})
	eng := llm.NewTracingEngine(inner, "scripted")

	if got := eng.Model(); got != "scripted-mock" {
		t.Errorf("Model() = %q, want 透传 inner 的 model", got)
	}
	eng.CloseIdleConnections() // 不得 panic

	opts := &llm.CallOptions{AgentName: "coding"}
	resp, err := eng.GenerateContent(context.Background(), []llm.Message{{Role: llm.RoleUser, Content: "hi"}}, nil, opts)
	if err != nil {
		t.Fatalf("GenerateContent: %v", err)
	}
	if resp == nil || len(resp.Choices) != 1 || resp.Choices[0].Content != "hello" {
		t.Fatalf("返回值被改写: %+v", resp)
	}

	flushTelemetry(t)
	lines := readJSONLines(t, dir)

	// ── span ──
	spans := spanLines(t, lines)
	if len(spans) != 1 {
		t.Fatalf("span 行数 = %d, want 1", len(spans))
	}
	sp := spans[0]
	if sp["name"] != genai.SpanNameChat("scripted-mock") {
		t.Errorf("span name = %v, want %q", sp["name"], genai.SpanNameChat("scripted-mock"))
	}
	if sp["kind"] != "client" {
		t.Errorf("span kind = %v, want client", sp["kind"])
	}
	if sp["status"] == "error" || sp["error_type"] != "" {
		t.Errorf("成功调用不该带 error：status=%v error_type=%v", sp["status"], sp["error_type"])
	}

	attrs := attrsOf(t, sp)
	wantAttrs := map[string]any{
		genai.AttrOperationName:     genai.OperationChat,
		genai.AttrRequestModel:      "scripted-mock",
		genai.AttrProviderName:      "scripted",
		genai.AttrUsageInputTokens:  int64(12), // TotalInputTokens 优先于 PromptTokens(11)
		genai.AttrUsageOutputTokens: int64(7),
		// cache 命中只有 > 0 才写（这里是 3 / 2，两个都得落）。
		genai.AttrUsageCacheReadTokens:     int64(3),
		genai.AttrUsageCacheCreationTokens: int64(2),
		genai.AttrResponseFinishReasons:    []any{"stop"},
		// 扁平数组键（agx 读这一组）：本用例显式把内容档位拨到 full。
		genai.AttrPromptPrefix + "0" + genai.AttrRoleSuffix:        string(llm.RoleUser),
		genai.AttrPromptPrefix + "0" + genai.AttrContentSuffix:     "hi",
		genai.AttrCompletionPrefix + "0" + genai.AttrRoleSuffix:    string(llm.RoleAssistant),
		genai.AttrCompletionPrefix + "0" + genai.AttrContentSuffix: "hello",
	}
	for k, want := range wantAttrs {
		got, ok := attrs[k]
		if !ok {
			t.Errorf("span attrs 缺 %s（现有: %v）", k, attrs)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("attr %s = %#v, want %#v", k, got, want)
		}
	}

	// ── metrics ──
	dur := metricByName(t, lines, genai.MetricOperationDuration)
	if dur["kind"] != "histogram" {
		t.Errorf("%s kind = %v, want histogram", genai.MetricOperationDuration, dur["kind"])
	}
	if v, _ := dur["value"].(float64); v < 0 {
		t.Errorf("%s value = %v, want >= 0", genai.MetricOperationDuration, dur["value"])
	}
	durLabels := labelsOf(t, dur)
	for k, want := range map[string]any{
		genai.AttrOperationName: genai.OperationChat,
		genai.AttrProviderName:  "scripted",
		genai.AttrRequestModel:  "scripted-mock",
	} {
		if durLabels[k] != want {
			t.Errorf("duration 标签 %s = %v, want %v", k, durLabels[k], want)
		}
	}

	for _, name := range []string{
		genai.MetricUsageInputTokens,
		genai.MetricUsageOutputTokens,
		genai.MetricUsageCacheReadInputTokens,
		genai.MetricUsageCacheWriteInputTokens,
	} {
		m := metricByName(t, lines, name)
		if m["kind"] != "histogram" {
			t.Errorf("%s kind = %v, want histogram", name, m["kind"])
		}
	}
	if got := metricByName(t, lines, genai.MetricUsageInputTokens)["value"]; got != float64(12) {
		t.Errorf("input_tokens 指标 = %v, want 12", got)
	}

	inf := metricByName(t, lines, genai.MetricInvokeAgentInferenceCalls)
	if inf["kind"] != "counter" {
		t.Errorf("%s kind = %v, want counter", genai.MetricInvokeAgentInferenceCalls, inf["kind"])
	}
	if got := labelsOf(t, inf)[genai.AttrAgentName]; got != "coding" {
		t.Errorf("inference_calls 的 %s = %v, want coding（opts.AgentName 归一化后）", genai.AttrAgentName, got)
	}

	// 非流式不记 TTFT。
	if hasMetric(lines, genai.MetricTimeToFirstChunk) {
		t.Error("非流式调用不该出现 time_to_first_chunk")
	}

	// 关停后（span 为 nil）调用仍必须正常返回：遥测不得影响业务返回值。
	offResp, offErr := eng.GenerateContent(context.Background(), []llm.Message{{Role: llm.RoleUser, Content: "hi"}}, nil, opts)
	if offErr != nil {
		t.Fatalf("关停遥测后 GenerateContent: %v", offErr)
	}
	if offResp == nil || len(offResp.Choices) != 1 {
		t.Fatalf("关停遥测后返回值被改写: %+v", offResp)
	}
}

// errEngine 永远失败，用来钉错误路径的 span status / error.type。
type errEngine struct{ err error }

func (e *errEngine) GenerateContent(_ context.Context, _ []llm.Message, _ []llm.ToolDef, _ *llm.CallOptions) (*llm.Response, error) {
	return nil, e.err
}
func (e *errEngine) Model() string         { return "err-mock" }
func (e *errEngine) CloseIdleConnections() {}

// TestTracingEngine_ErrorPath：错误分类写进 span 的 error.type，状态置 error，错误本身原样返回。
func TestTracingEngine_ErrorPath(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantType string
	}{
		{
			name:     "provider 结构化错误取 type",
			err:      &llm.ProviderHTTPError{Provider: "anthropic", StatusCode: 429, Code: "rate_limit_error", Type: "rate_limit", Message: "slow down"},
			wantType: "rate_limit",
		},
		{
			name:     "type 为空退回 code",
			err:      &llm.ProviderHTTPError{Provider: "openai", StatusCode: 503, Code: "server_overloaded", Message: "busy"},
			wantType: "server_overloaded",
		},
		{
			name:     "ctx deadline 包装链",
			err:      fmt.Errorf("llm call: %w", context.DeadlineExceeded),
			wantType: "timeout",
		},
		{
			name:     "ctx canceled",
			err:      context.Canceled,
			wantType: "canceled",
		},
		{
			name:     "其他错误退到类型名",
			err:      errors.New("boom"),
			wantType: "*errors.errorString",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := setupTelemetry(t)
			eng := llm.NewTracingEngine(&errEngine{err: tc.err}, "scripted")

			resp, err := eng.GenerateContent(context.Background(), nil, nil, nil)
			if resp != nil {
				t.Errorf("失败调用的 resp = %+v, want nil", resp)
			}
			if !errors.Is(err, tc.err) {
				t.Fatalf("错误被改写: got %v, want %v", err, tc.err)
			}

			flushTelemetry(t)
			lines := readJSONLines(t, dir)

			spans := spanLines(t, lines)
			if len(spans) != 1 {
				t.Fatalf("span 行数 = %d, want 1", len(spans))
			}
			sp := spans[0]
			if sp["status"] != "error" {
				t.Errorf("span status = %v, want error", sp["status"])
			}
			if got := sp["error_type"]; got != tc.wantType {
				t.Errorf("span error_type = %v, want %q", got, tc.wantType)
			}
			// error.type 在 span 上是独立字段（spanJSON.error_type），不进 attrs 表。
			if _, ok := attrsOf(t, sp)[genai.AttrErrorType]; ok {
				t.Errorf("error.type 不该出现在 span attrs 里: %v", attrsOf(t, sp)[genai.AttrErrorType])
			}

			// opts 为 nil 时 agent 名兜底到 "unknown"。
			inf := metricByName(t, lines, genai.MetricInvokeAgentInferenceCalls)
			if got := labelsOf(t, inf)[genai.AttrAgentName]; got != "unknown" {
				t.Errorf("inference_calls 的 %s = %v, want unknown", genai.AttrAgentName, got)
			}
		})
	}
}

// streamEngine 在 GenerateContent 里按 opts.StreamHandler 回放分片，用来测 TTFT 路径。
type streamEngine struct {
	chunks  [][]byte
	gotOpts *llm.CallOptions
}

func (e *streamEngine) GenerateContent(ctx context.Context, _ []llm.Message, _ []llm.ToolDef, opts *llm.CallOptions) (*llm.Response, error) {
	e.gotOpts = opts
	if opts != nil && opts.StreamHandler != nil {
		// 保证首片与起始时刻之间确实有时间差（RecordChatMetrics 只在 ttft > 0 时记）。
		time.Sleep(2 * time.Millisecond)
		for _, c := range e.chunks {
			if err := opts.StreamHandler(ctx, c); err != nil {
				return nil, err
			}
		}
	}
	return &llm.Response{Choices: []llm.Choice{{Content: "streamed", FinishReason: llm.FinishStop}}}, nil
}
func (e *streamEngine) Model() string         { return "stream-mock" }
func (e *streamEngine) CloseIdleConnections() {}

// TestTracingEngine_TTFT：带 StreamHandler 时记 time_to_first_chunk，且不改调用者的 opts。
func TestTracingEngine_TTFT(t *testing.T) {
	dir := setupTelemetry(t)

	inner := &streamEngine{chunks: [][]byte{[]byte("he"), []byte("llo")}}
	eng := llm.NewTracingEngine(inner, "scripted")

	var gotChunks []string
	origHandler := func(_ context.Context, chunk []byte) error {
		gotChunks = append(gotChunks, string(chunk))
		return nil
	}
	opts := &llm.CallOptions{StreamHandler: origHandler, MaxTokens: 42}

	resp, err := eng.GenerateContent(context.Background(), []llm.Message{{Role: llm.RoleUser, Content: "hi"}}, nil, opts)
	if err != nil {
		t.Fatalf("GenerateContent: %v", err)
	}
	if resp == nil || len(resp.Choices) != 1 {
		t.Fatalf("返回值被改写: %+v", resp)
	}

	// 分片全部转发给原 handler。
	if got := strings.Join(gotChunks, ""); got != "hello" {
		t.Errorf("原 StreamHandler 收到的分片 = %q, want hello", got)
	}
	// opts 被复制：inner 拿到的是副本，调用者的 opts 与 handler 都原样不动。
	if inner.gotOpts == opts {
		t.Error("inner 收到了调用者的同一份 *CallOptions（应复制一份再改 StreamHandler）")
	}
	if inner.gotOpts == nil || inner.gotOpts.MaxTokens != 42 {
		t.Errorf("副本丢了其它字段: %+v", inner.gotOpts)
	}
	if reflect.ValueOf(opts.StreamHandler).Pointer() != reflect.ValueOf(origHandler).Pointer() {
		t.Error("调用者的 opts.StreamHandler 被改写")
	}

	flushTelemetry(t)
	lines := readJSONLines(t, dir)

	ttft := metricByName(t, lines, genai.MetricTimeToFirstChunk)
	if ttft["kind"] != "histogram" {
		t.Errorf("%s kind = %v, want histogram", genai.MetricTimeToFirstChunk, ttft["kind"])
	}
	if v, _ := ttft["value"].(float64); v <= 0 {
		t.Errorf("%s value = %v, want > 0", genai.MetricTimeToFirstChunk, ttft["value"])
	}
	labels := labelsOf(t, ttft)
	for k, want := range map[string]any{
		genai.AttrOperationName: genai.OperationChat,
		genai.AttrProviderName:  "scripted",
		genai.AttrRequestModel:  "stream-mock",
	} {
		if labels[k] != want {
			t.Errorf("ttft 标签 %s = %v, want %v", k, labels[k], want)
		}
	}
}
