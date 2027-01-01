package telemetry

//
//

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

var otelEnvVars = []string{
	envMode, envDir, envRetentionDays, envContent,
	envOTLPEndpoint, envOTLPTracesEndpoint, envOTLPMetricsEndpoint,
	envOTLPHeaders, envOTLPTracesHeaders, envOTLPMetricsHeaders,
	envOTLPTimeout, envOTLPCompression, envOTLPInsecure,
	envOTLPCertificate, envOTLPClientCertificate, envOTLPClientKey,
	envServiceName, envResourceAttributes,
}

func clearOTelEnv(t *testing.T) {
	t.Helper()
	for _, k := range otelEnvVars {
		t.Setenv(k, "")
	}
}

type capturedRequest struct {
	path   string
	header http.Header
	body   []byte
}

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

func (rc *exportRecorder) snapshot() []capturedRequest {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	out := make([]capturedRequest, len(rc.reqs))
	copy(out, rc.reqs)
	return out
}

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

func TestOTLPExportsSpanBatchToTracesEndpoint(t *testing.T) {
	rc := newExportRecorder()
	srv := httptest.NewServer(rc)
	t.Cleanup(srv.Close)

	clearOTelEnv(t)
	t.Setenv(envMode, "otlp")
	t.Setenv(envOTLPEndpoint, srv.URL)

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
	if _, err := os.Stat(todayTracePath(dir)); err != nil {
		t.Errorf("本地 trace 文件没写（双写被破坏）: %v", err)
	}
}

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
