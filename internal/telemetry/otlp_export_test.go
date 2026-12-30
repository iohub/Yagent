package telemetry

// otlp_export_test.go — OTLP/HTTP 远程上报的共享夹具 + M2（trace 上报）用例
// （docs/otel-remote-export-design.md §7.2 / §9）。
//
// 同一批测试分布在四个文件里：本文件（夹具 + M2 trace 上报）、otlp_config_test.go
// （M1 配置面）、otlp_lifecycle_test.go（M4 生命周期）、metric_otlp_test.go（M3 metric）。
//
// 环境隔离：CI/开发宿主上可能已经设了 OTEL_EXPORTER_OTLP_* / OTEL_SERVICE_NAME，它们会经
// resolveConfig 漏进断言，所以每个用例开头都调 clearOTelEnv 把 18 个相关变量显式置空
// （t.Setenv 在用例结束时恢复原值，不会污染同包其它用例）。

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// ── 共享夹具 ────────────────────────────────────────────────────────────────

// otelEnvVars 是 resolveConfig / resolveOTLPConfig / resolveResourceAttrs 会读到的全部
// 环境变量：YAGENT_TELEMETRY* 四个 + OTel 标准名十四个（常量定义在 config.go）。
var otelEnvVars = []string{
	envMode, envDir, envRetentionDays, envContent,
	envOTLPEndpoint, envOTLPTracesEndpoint, envOTLPMetricsEndpoint,
	envOTLPHeaders, envOTLPTracesHeaders, envOTLPMetricsHeaders,
	envOTLPTimeout, envOTLPCompression, envOTLPInsecure,
	envOTLPCertificate, envOTLPClientCertificate, envOTLPClientKey,
	envServiceName, envResourceAttributes,
}

// clearOTelEnv 把上面 18 个变量显式置空（宿主残留会让断言不可复现）。
func clearOTelEnv(t *testing.T) {
	t.Helper()
	for _, k := range otelEnvVars {
		t.Setenv(k, "")
	}
}

// capturedRequest 是 httptest 收到的一次导出请求（body 已读完）。
type capturedRequest struct {
	path   string
	header http.Header
	body   []byte
}

// exportRecorder 记录导出请求；ch 让用例可以「等下一批」而不是靠 sleep 猜时间。
type exportRecorder struct {
	mu   sync.Mutex
	reqs []capturedRequest
	ch   chan capturedRequest
}

func newExportRecorder() *exportRecorder {
	return &exportRecorder{ch: make(chan capturedRequest, 64)}
}

func (rc *exportRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	req := capturedRequest{path: r.URL.Path, header: r.Header.Clone(), body: body}
	rc.mu.Lock()
	rc.reqs = append(rc.reqs, req)
	rc.mu.Unlock()
	select {
	case rc.ch <- req:
	default:
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("{}"))
}

// snapshot 返回已收到的全部请求（拷贝，避免与 httptest goroutine 争用）。
func (rc *exportRecorder) snapshot() []capturedRequest {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	out := make([]capturedRequest, len(rc.reqs))
	copy(out, rc.reqs)
	return out
}

// wait 等一条满足 match 的请求（5s 上限，超时直接 Fatal：用例绝不无限等）。
func (rc *exportRecorder) wait(t *testing.T, what string, match func(capturedRequest) bool) capturedRequest {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case req := <-rc.ch:
			if match(req) {
				return req
			}
		case <-deadline:
			t.Fatalf("5s 内没等到 %s 的导出请求（已收到 %d 条）", what, len(rc.snapshot()))
			return capturedRequest{}
		}
	}
}

// decodeTraceRequest 把导出请求体解回内部信封结构（与本地落盘 encodeEnvelope 同一形状）。
func decodeTraceRequest(t *testing.T, body []byte) otlpEnvelope {
	t.Helper()
	var env otlpEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("导出请求体不是合法 OTLP trace 信封: %v\n%s", err, body)
	}
	if len(env.ResourceSpans) == 0 {
		t.Fatalf("导出请求体缺 resourceSpans: %s", body)
	}
	return env
}

// traceSpanNames 扁平化取出信封里的全部 span 名（跨 resourceSpans / scopeSpans）。
func traceSpanNames(env otlpEnvelope) []string {
	var out []string
	for _, rs := range env.ResourceSpans {
		for _, ss := range rs.ScopeSpans {
			for _, sp := range ss.Spans {
				out = append(out, sp.Name)
			}
		}
	}
	return out
}

// attrValueOf 从 OTLP KeyValue 列表里取某个键的字符串值（取不到返回 ""）。
func attrValueOf(attrs []otlpKeyValue, key string) string {
	for _, kv := range attrs {
		if kv.Key != key {
			continue
		}
		if kv.Value.StringValue != nil {
			return *kv.Value.StringValue
		}
		if kv.Value.IntValue != nil {
			return *kv.Value.IntValue
		}
	}
	return ""
}

// testSpanRecord 造一条可直接喂给 store.flush 的 span 记录（不经过全局 store，
// 用例之间不会互相影响）。
func testSpanRecord(name string) record {
	ts := nowTS()
	return record{
		TS: ts, Service: serviceName, Type: "span",
		Span: &spanJSON{
			TraceID: randomHex(16), SpanID: randomHex(8), Name: name, Kind: "internal",
			Start: ts, End: ts, Status: "ok",
			Attrs: map[string]any{"yagent.test.name": name}, Events: []eventJSON{}, Links: []linkJSON{},
		},
	}
}

// ── M2：trace 上报 ──────────────────────────────────────────────────────────

// TestOTLPExportsSpanBatchToTracesEndpoint：mode=otlp 下 span 除了本地落盘，还会作为
// OTLP ExportTraceServiceRequest POST 到 <base>/v1/traces（§9 M2）。
func TestOTLPExportsSpanBatchToTracesEndpoint(t *testing.T) {
	rc := newExportRecorder()
	srv := httptest.NewServer(rc)
	t.Cleanup(srv.Close)

	clearOTelEnv(t)
	t.Setenv(envMode, "otlp")
	t.Setenv(envOTLPEndpoint, srv.URL) // 通用 base → 自动拼 /v1/traces

	dir := t.TempDir()
	if err := Init(Config{Dir: dir, Timeout: 2 * time.Second}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = Shutdown(context.Background()) })

	_, span := Start(context.Background(), "otlp_export_span", SpanKindClient,
		WithAttrs(map[string]any{"yagent.test.op": "chat"}))
	if span == nil {
		t.Fatal("span 为 nil")
	}
	span.End()

	// Shutdown 排空：store 落盘 → 本批新增编码入队 → exporter 排空队列 → POST。
	if err := Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	req := rc.wait(t, "traces", func(c capturedRequest) bool { return c.path == "/v1/traces" })
	if got := req.header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	if enc := req.header.Get("Content-Encoding"); enc != "" {
		t.Errorf("未开压缩时不该带 Content-Encoding，得到 %q", enc)
	}
	env := decodeTraceRequest(t, req.body)
	names := traceSpanNames(env)
	if len(names) != 1 || names[0] != "otlp_export_span" {
		t.Fatalf("请求体里的 span = %v, want [otlp_export_span]", names)
	}
	ss := env.ResourceSpans[0].ScopeSpans[0]
	if ss.Scope.Name != otlpScopeName {
		t.Errorf("scope.name = %q, want %q", ss.Scope.Name, otlpScopeName)
	}
	if got := attrValueOf(env.ResourceSpans[0].Resource.Attributes, otlpServiceNameKey); got != serviceName {
		t.Errorf("resource %s = %q, want %q", otlpServiceNameKey, got, serviceName)
	}
	if len(ss.Spans[0].Attributes) == 0 {
		t.Error("导出的 span 丢了属性")
	}
	// 双写：本地 <date>.jsonl 信封照旧落盘。
	if _, err := os.Stat(todayTracePath(dir)); err != nil {
		t.Errorf("本地 trace 文件没写（双写被破坏）: %v", err)
	}
}

// TestOTLPTraceExportDoesNotResendHistoricalSpans：信封是整份重写，但远程只发**本批新增**
// （§9 M2：旧历史 span 不得重复发送）。两次 flush → 两次请求，各自只带自己那一条。
func TestOTLPTraceExportDoesNotResendHistoricalSpans(t *testing.T) {
	clearOTelEnv(t)
	rc := newExportRecorder()
	srv := httptest.NewServer(rc)
	t.Cleanup(srv.Close)

	exp := newExporter(otlpConfig{tracesURL: srv.URL + "/v1/traces", timeout: 2 * time.Second})
	exp.start()
	dir := t.TempDir()
	st := newStore(dir)
	st.exp = exp

	st.flush([]record{testSpanRecord("first_batch_span")})
	st.flush([]record{testSpanRecord("second_batch_span")})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := exp.shutdown(ctx); err != nil {
		t.Fatalf("exporter shutdown: %v", err)
	}

	reqs := rc.snapshot()
	if len(reqs) != 2 {
		t.Fatalf("期望 2 次 trace 请求（两次 flush），得到 %d 次", len(reqs))
	}
	want := []string{"first_batch_span", "second_batch_span"}
	for i, req := range reqs {
		names := traceSpanNames(decodeTraceRequest(t, req.body))
		if len(names) != 1 || names[0] != want[i] {
			t.Errorf("第 %d 次请求的 span = %v, want [%s]（历史 span 不得重发）", i+1, names, want[i])
		}
	}

	// 本地信封是整份重写：两批 span 都在（只有远程是增量）。
	raw, err := os.ReadFile(todayTracePath(dir))
	if err != nil {
		t.Fatalf("读本地信封: %v", err)
	}
	spans, err := DecodeSpans(raw)
	if err != nil {
		t.Fatalf("DecodeSpans: %v", err)
	}
	if len(spans) != 2 {
		t.Errorf("本地信封里应有 2 条 span，得到 %d 条", len(spans))
	}
}

// TestOTLPExportSendsConfiguredHeadersAndKeepsThemOutOfFiles：headers 只进请求头（含 token），
// 绝不落进本地文件（§3.7 / §7.2）。
func TestOTLPExportSendsConfiguredHeadersAndKeepsThemOutOfFiles(t *testing.T) {
	rc := newExportRecorder()
	srv := httptest.NewServer(rc)
	t.Cleanup(srv.Close)

	clearOTelEnv(t)
	t.Setenv(envMode, "otlp")
	t.Setenv(envOTLPEndpoint, srv.URL)
	t.Setenv(envOTLPHeaders, "Authorization=Bearer t0ken,x-tenant=yagent")

	dir := t.TempDir()
	if err := Init(Config{Dir: dir, Timeout: 2 * time.Second}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = Shutdown(context.Background()) })

	_, span := Start(context.Background(), "header_span", SpanKindInternal)
	if span == nil {
		t.Fatal("span 为 nil")
	}
	span.End()
	AddCounter("test.header.counter", 1, nil)
	if err := Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	req := rc.wait(t, "traces", func(c capturedRequest) bool { return c.path == "/v1/traces" })
	if got := req.header.Get("Authorization"); got != "Bearer t0ken" {
		t.Errorf("Authorization = %q, want %q", got, "Bearer t0ken")
	}
	if got := req.header.Get("X-Tenant"); got != "yagent" {
		t.Errorf("x-tenant = %q, want yagent", got)
	}

	// 本地文件（trace 信封 + metric NDJSON）里不得出现 token。
	for _, path := range []string{todayTracePath(dir), todayMetricsPath(dir)} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("读 %s: %v", path, err)
			continue
		}
		if strings.Contains(string(raw), "t0ken") || strings.Contains(string(raw), "Bearer") {
			t.Errorf("%s 里出现了请求头（敏感信息泄漏）: %s", path, raw)
		}
	}
}

// TestOTLPExportGzipsRequestBody：OTEL_EXPORTER_OTLP_COMPRESSION=gzip → 请求带
// Content-Encoding: gzip，解压后仍是合法 JSON（§6.1）。
func TestOTLPExportGzipsRequestBody(t *testing.T) {
	rc := newExportRecorder()
	srv := httptest.NewServer(rc)
	t.Cleanup(srv.Close)

	clearOTelEnv(t)
	t.Setenv(envOTLPEndpoint, srv.URL)
	t.Setenv(envOTLPCompression, "gzip")

	exp := newExporter(resolveOTLPConfig(Config{}))
	exp.start()
	payload := []byte(`{"resourceSpans":[]}`)
	exp.enqueue(exportItem{kind: "traces", payload: payload})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := exp.shutdown(ctx); err != nil {
		t.Fatalf("exporter shutdown: %v", err)
	}

	req := rc.wait(t, "traces", func(c capturedRequest) bool { return c.path == "/v1/traces" })
	if got := req.header.Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	zr, err := gzip.NewReader(bytes.NewReader(req.body))
	if err != nil {
		t.Fatalf("请求体不是合法 gzip: %v", err)
	}
	defer func() { _ = zr.Close() }()
	got, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gzip 解压失败: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("解压后 = %q, want %q", got, payload)
	}
	var probe map[string]any
	if err := json.Unmarshal(got, &probe); err != nil {
		t.Errorf("解压后的内容不是合法 JSON: %v", err)
	}
}
