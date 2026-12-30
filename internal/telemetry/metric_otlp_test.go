package telemetry

// metric_otlp_test.go — M3 metric 上报（docs/otel-remote-export-design.md §7.4 / §9）：
// encodeMetricsEnvelope 的纯函数断言（counter→Sum/DELTA、histogram→count=1、gauge→Gauge、
// labels→attributes、resource/scope 与 trace 信封同源）+ 端到端 POST 到 /v1/metrics。
//
// 断言钉的是**写出去的真实字节**（解成 map[string]any 再读），而不是内部 struct ——
// OTLP JSON 对 int64 用字符串（asInt/count/bucketCounts），struct 解码会把这件事藏起来。

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ── JSON 断言助手 ───────────────────────────────────────────────────────────

// requireObject 把一个 JSON 值断言成 object。
func requireObject(t *testing.T, v any, what string) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%s 不是 JSON object: %T (%v)", what, v, v)
	}
	return m
}

// requireArray 从 object 里取一个数组字段（字段必须存在且是数组）。
func requireArray(t *testing.T, m map[string]any, key, what string) []any {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("%s 缺字段 %q", what, key)
	}
	arr, ok := v.([]any)
	if !ok {
		t.Fatalf("%s.%s 不是数组: %T (%v)", what, key, v, v)
	}
	return arr
}

// requireSingle 取 object 里「恰好一项」的数组字段并返回那一项。
func requireSingle(t *testing.T, m map[string]any, key, what string) map[string]any {
	t.Helper()
	arr := requireArray(t, m, key, what)
	if len(arr) != 1 {
		t.Fatalf("%s.%s 应有 1 项，得到 %d 项", what, key, len(arr))
	}
	return requireObject(t, arr[0], what+"."+key+"[0]")
}

// otlpAttrOf 在 OTLP JSON 的 attributes 数组（[{key,value:{stringValue}}]）里取某键的字符串值。
func otlpAttrOf(t *testing.T, attrs []any, key string) (string, bool) {
	t.Helper()
	for _, a := range attrs {
		obj := requireObject(t, a, "attribute")
		if obj["key"] != key {
			continue
		}
		val := requireObject(t, obj["value"], "attribute.value")
		s, _ := val["stringValue"].(string)
		return s, true
	}
	return "", false
}

// decodeMetricsRequest 解出 ExportMetricsServiceRequest，返回 (resource, scope, metrics)。
func decodeMetricsRequest(t *testing.T, payload []byte) (resource, scope map[string]any, metrics []any) {
	t.Helper()
	var root map[string]any
	if err := json.Unmarshal(payload, &root); err != nil {
		t.Fatalf("metric 请求体不是合法 JSON: %v\n%s", err, payload)
	}
	rms := requireArray(t, root, "resourceMetrics", "ExportMetricsServiceRequest")
	if len(rms) != 1 {
		t.Fatalf("resourceMetrics 应有 1 项，得到 %d", len(rms))
	}
	rm := requireObject(t, rms[0], "resourceMetrics[0]")
	resource = requireObject(t, rm["resource"], "resource")
	sms := requireArray(t, rm, "scopeMetrics", "resourceMetrics[0]")
	if len(sms) != 1 {
		t.Fatalf("scopeMetrics 应有 1 项，得到 %d", len(sms))
	}
	sm := requireObject(t, sms[0], "scopeMetrics[0]")
	scope = requireObject(t, sm["scope"], "scope")
	metrics = requireArray(t, sm, "metrics", "scopeMetrics[0]")
	return resource, scope, metrics
}

// findMetric 按名找 metrics[] 里的一条。
func findMetric(t *testing.T, metrics []any, name string) map[string]any {
	t.Helper()
	for _, m := range metrics {
		obj := requireObject(t, m, "metric")
		if obj["name"] == name {
			return obj
		}
	}
	t.Fatalf("metrics 里没有名为 %q 的指标（共 %d 条）", name, len(metrics))
	return nil
}

// resetResourceAttrs 把包级 resource 快照恢复成默认（service.name=yagent），用例之间不串味。
func resetResourceAttrs(t *testing.T) {
	t.Helper()
	setResourceAttrs(nil)
	t.Cleanup(func() { setResourceAttrs(nil) })
}

// ── M3：metric 编码（纯函数） ────────────────────────────────────────────────

// TestEncodeMetricsEnvelopeCounter：counter 存 delta → OTLP Sum{isMonotonic:true,
// aggregationTemporality:DELTA}，dataPoint.asInt 是十进制**字符串**。
func TestEncodeMetricsEnvelopeCounter(t *testing.T) {
	resetResourceAttrs(t)
	const ts = "2026-01-02T03:04:05Z"

	payload, err := encodeMetricsEnvelope([]metricSample{{
		ts: ts,
		m:  metricJSON{Name: "test.counter", Kind: metricKindCounter, Value: 7, Labels: map[string]string{}},
	}})
	if err != nil {
		t.Fatalf("encodeMetricsEnvelope: %v", err)
	}
	_, scope, metrics := decodeMetricsRequest(t, payload)
	if scope["name"] != otlpScopeName {
		t.Errorf("scope.name = %v, want %q", scope["name"], otlpScopeName)
	}
	m := requireObject(t, metrics[0], "metrics[0]")
	if m["name"] != "test.counter" {
		t.Errorf("metric name = %v, want test.counter", m["name"])
	}
	if _, ok := m["gauge"]; ok {
		t.Error("counter 不该同时带 gauge 字段")
	}
	if _, ok := m["histogram"]; ok {
		t.Error("counter 不该同时带 histogram 字段")
	}

	sum := requireObject(t, m["sum"], "counter.sum")
	if sum["isMonotonic"] != true {
		t.Errorf("sum.isMonotonic = %v, want true", sum["isMonotonic"])
	}
	if got := sum["aggregationTemporality"]; got != float64(otlpTemporalityDelta) {
		t.Errorf("sum.aggregationTemporality = %v, want %d（DELTA）", got, otlpTemporalityDelta)
	}
	dp := requireSingle(t, sum, "dataPoints", "counter.sum")
	if dp["asInt"] != "7" {
		t.Errorf("asInt = %v (%T), want 字符串 \"7\"（OTLP JSON 的 int64 口径）", dp["asInt"], dp["asInt"])
	}
	if _, ok := dp["asDouble"]; ok {
		t.Error("counter 的 dataPoint 不该带 asDouble")
	}
	wantTS := strconv.FormatInt(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).UnixNano(), 10)
	if dp["timeUnixNano"] != wantTS {
		t.Errorf("timeUnixNano = %v, want %s", dp["timeUnixNano"], wantTS)
	}
	if attrs := requireArray(t, dp, "attributes", "counter.sum.dataPoints[0]"); len(attrs) != 0 {
		t.Errorf("无标签时 attributes 应是空数组，得到 %v", attrs)
	}
}

// TestEncodeMetricsEnvelopeHistogram：单观测 histogram → count="1"、sum=value、
// 唯一 catch-all 桶（bucketCounts=["1"]、explicitBounds=[]）。
func TestEncodeMetricsEnvelopeHistogram(t *testing.T) {
	resetResourceAttrs(t)

	payload, err := encodeMetricsEnvelope([]metricSample{{
		ts: "2026-01-02T03:04:05Z",
		m:  metricJSON{Name: "test.histogram", Kind: metricKindHistogram, Value: 0.25},
	}})
	if err != nil {
		t.Fatalf("encodeMetricsEnvelope: %v", err)
	}
	_, _, metrics := decodeMetricsRequest(t, payload)
	m := requireObject(t, metrics[0], "metrics[0]")
	hist := requireObject(t, m["histogram"], "histogram")
	if got := hist["aggregationTemporality"]; got != float64(otlpTemporalityDelta) {
		t.Errorf("histogram.aggregationTemporality = %v, want %d（DELTA）", got, otlpTemporalityDelta)
	}
	dp := requireSingle(t, hist, "dataPoints", "histogram")
	if dp["count"] != "1" {
		t.Errorf("count = %v (%T), want 字符串 \"1\"", dp["count"], dp["count"])
	}
	if got, _ := dp["sum"].(float64); got != 0.25 {
		t.Errorf("sum = %v, want 0.25", dp["sum"])
	}
	buckets := requireArray(t, dp, "bucketCounts", "histogram.dataPoints[0]")
	if len(buckets) != 1 || buckets[0] != "1" {
		t.Errorf("bucketCounts = %v, want [\"1\"]", buckets)
	}
	raw, ok := dp["explicitBounds"]
	if !ok {
		t.Fatal("histogram 必须带 explicitBounds 字段（空数组也不能省）")
	}
	if bounds, ok := raw.([]any); !ok || len(bounds) != 0 {
		t.Errorf("explicitBounds = %v, want 空数组", raw)
	}
}

// TestEncodeMetricsEnvelopeGauge：gauge → Gauge.dataPoints[].asDouble。
func TestEncodeMetricsEnvelopeGauge(t *testing.T) {
	resetResourceAttrs(t)

	payload, err := encodeMetricsEnvelope([]metricSample{{
		ts: "2026-01-02T03:04:05Z",
		m:  metricJSON{Name: "test.gauge", Kind: metricKindGauge, Value: 1.5},
	}})
	if err != nil {
		t.Fatalf("encodeMetricsEnvelope: %v", err)
	}
	_, _, metrics := decodeMetricsRequest(t, payload)
	m := requireObject(t, metrics[0], "metrics[0]")
	gauge := requireObject(t, m["gauge"], "gauge")
	dp := requireSingle(t, gauge, "dataPoints", "gauge")
	if got, _ := dp["asDouble"].(float64); got != 1.5 {
		t.Errorf("gauge asDouble = %v, want 1.5", dp["asDouble"])
	}
	if _, ok := dp["asInt"]; ok {
		t.Error("gauge 的 dataPoint 不该带 asInt")
	}
}

// TestEncodeMetricsEnvelopeLabelsAndResource：labels → dataPoint.attributes（按键名排序），
// resource 取包级生效属性（与本地 trace 信封同一份，跟随 OTEL_SERVICE_NAME）。
func TestEncodeMetricsEnvelopeLabelsAndResource(t *testing.T) {
	clearOTelEnv(t)
	t.Setenv(envServiceName, "svc-from-env")
	resetResourceAttrs(t)
	setResourceAttrs(resolveResourceAttrs(Config{}))

	payload, err := encodeMetricsEnvelope([]metricSample{{
		ts: "2026-01-02T03:04:05Z",
		m: metricJSON{Name: "test.labels", Kind: metricKindGauge, Value: 2,
			Labels: map[string]string{"yagent.tier": "high", "error.type": "timeout"}},
	}})
	if err != nil {
		t.Fatalf("encodeMetricsEnvelope: %v", err)
	}
	resource, _, metrics := decodeMetricsRequest(t, payload)
	resourceAttrs := requireArray(t, resource, "attributes", "resource")
	if got, ok := otlpAttrOf(t, resourceAttrs, otlpServiceNameKey); !ok || got != "svc-from-env" {
		t.Errorf("resource %s = %q (ok=%v), want svc-from-env", otlpServiceNameKey, got, ok)
	}

	gauge := requireObject(t, requireObject(t, metrics[0], "metrics[0]")["gauge"], "gauge")
	dp := requireSingle(t, gauge, "dataPoints", "gauge")
	attrs := requireArray(t, dp, "attributes", "gauge.dataPoints[0]")
	if len(attrs) != 2 {
		t.Fatalf("dataPoint attributes 应有 2 项，得到 %d 项: %v", len(attrs), attrs)
	}
	first := requireObject(t, attrs[0], "dataPoint.attributes[0]")
	if first["key"] != "error.type" {
		t.Errorf("标签未按键名排序：第一项是 %v，want error.type", first["key"])
	}
	if v, ok := otlpAttrOf(t, attrs, "yagent.tier"); !ok || v != "high" {
		t.Errorf("标签 yagent.tier = %q (ok=%v), want high", v, ok)
	}
}

// TestEncodeMetricsEnvelopeSkipsUnencodableSamples：未知 kind / 空名样本被静默跳过；
// 一条可用样本都没有时返回 error（调用方据此计 export_dropped，不做任何 I/O）。
func TestEncodeMetricsEnvelopeSkipsUnencodableSamples(t *testing.T) {
	resetResourceAttrs(t)

	if _, err := encodeMetricsEnvelope(nil); err == nil {
		t.Error("空样本批应返回 error")
	}
	if _, err := encodeMetricsEnvelope([]metricSample{
		{ts: "2026-01-02T03:04:05Z", m: metricJSON{Name: "x", Kind: "bogus", Value: 1}},
		{ts: "2026-01-02T03:04:05Z", m: metricJSON{Name: "", Kind: metricKindGauge, Value: 1}},
	}); err == nil {
		t.Error("全是不可编码样本时应返回 error")
	}

	payload, err := encodeMetricsEnvelope([]metricSample{
		{ts: "2026-01-02T03:04:05Z", m: metricJSON{Name: "test.keep", Kind: metricKindGauge, Value: 3}},
		{ts: "2026-01-02T03:04:05Z", m: metricJSON{Name: "test.drop", Kind: "bogus", Value: 1}},
		{ts: "2026-01-02T03:04:05Z", m: metricJSON{Name: "", Kind: metricKindGauge, Value: 1}},
	})
	if err != nil {
		t.Fatalf("混入不可编码样本时应仍能编码: %v", err)
	}
	_, _, metrics := decodeMetricsRequest(t, payload)
	if len(metrics) != 1 || requireObject(t, metrics[0], "metrics[0]")["name"] != "test.keep" {
		t.Errorf("不可编码样本没被跳过: %v", metrics)
	}
}

// ── M3：metric 端到端 ───────────────────────────────────────────────────────

// collectMetricsRequests 把所有 /v1/metrics 请求体里的 metrics[] 合并（定时器先到会让同一批
// metric 拆成两次 flush），并返回第一份请求的 resource / scope。
func collectMetricsRequests(t *testing.T, reqs []capturedRequest) (resource, scope map[string]any, metrics []any) {
	t.Helper()
	for _, r := range reqs {
		if r.path != "/v1/metrics" {
			continue
		}
		res, sc, ms := decodeMetricsRequest(t, r.body)
		if resource == nil {
			resource, scope = res, sc
		}
		metrics = append(metrics, ms...)
	}
	if len(metrics) == 0 {
		t.Fatalf("没收到任何 /v1/metrics 请求（共收到 %d 条请求）", len(reqs))
	}
	return resource, scope, metrics
}

// TestOTLPExportsMetricsEndToEnd：AddCounter / RecordHistogram / SetGauge → flush 把本批
// metric 编成 ExportMetricsServiceRequest POST 到 <base>/v1/metrics（§9 M3）。
func TestOTLPExportsMetricsEndToEnd(t *testing.T) {
	rc := newExportRecorder()
	srv := httptest.NewServer(rc)
	t.Cleanup(srv.Close)

	clearOTelEnv(t)
	t.Setenv(envMode, "otlp")
	t.Setenv(envOTLPEndpoint, srv.URL) // 通用 base → 自动拼 /v1/metrics
	t.Setenv(envServiceName, "yagent-otlp-metrics-test")

	dir := t.TempDir()
	if err := Init(Config{Dir: dir, Timeout: 2 * time.Second}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = Shutdown(context.Background()) })

	AddCounter("test.e2e.counter", 5, map[string]string{"yagent.tier": "high"})
	RecordHistogram("test.e2e.histogram", 0.25, nil)
	SetGauge("test.e2e.gauge", 1.5, nil)

	if err := Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	resource, scope, metrics := collectMetricsRequests(t, rc.snapshot())
	if scope["name"] != otlpScopeName {
		t.Errorf("scope.name = %v, want %q", scope["name"], otlpScopeName)
	}
	resourceAttrs := requireArray(t, resource, "attributes", "resource")
	if got, ok := otlpAttrOf(t, resourceAttrs, otlpServiceNameKey); !ok || got != "yagent-otlp-metrics-test" {
		t.Errorf("resource %s = %q (ok=%v), want yagent-otlp-metrics-test", otlpServiceNameKey, got, ok)
	}

	counter := findMetric(t, metrics, "test.e2e.counter")
	sum := requireObject(t, counter["sum"], "counter.sum")
	if sum["isMonotonic"] != true {
		t.Errorf("counter sum.isMonotonic = %v, want true", sum["isMonotonic"])
	}
	counterDP := requireSingle(t, sum, "dataPoints", "counter.sum")
	if counterDP["asInt"] != "5" {
		t.Errorf("counter asInt = %v, want 字符串 \"5\"", counterDP["asInt"])
	}
	counterAttrs := requireArray(t, counterDP, "attributes", "counter.dataPoint")
	if v, ok := otlpAttrOf(t, counterAttrs, "yagent.tier"); !ok || v != "high" {
		t.Errorf("counter 标签 yagent.tier = %q (ok=%v), want high", v, ok)
	}

	histDP := requireSingle(t, requireObject(t, findMetric(t, metrics, "test.e2e.histogram")["histogram"], "histogram"),
		"dataPoints", "histogram")
	if histDP["count"] != "1" {
		t.Errorf("histogram count = %v, want 字符串 \"1\"", histDP["count"])
	}

	gaugeDP := requireSingle(t, requireObject(t, findMetric(t, metrics, "test.e2e.gauge")["gauge"], "gauge"),
		"dataPoints", "gauge")
	if got, _ := gaugeDP["asDouble"].(float64); got != 1.5 {
		t.Errorf("gauge asDouble = %v, want 1.5", gaugeDP["asDouble"])
	}

	// 双写：本地 <date>.metrics.jsonl 照旧落盘。
	raw, err := os.ReadFile(todayMetricsPath(dir))
	if err != nil {
		t.Fatalf("读本地 metric 文件: %v", err)
	}
	if !strings.Contains(string(raw), "test.e2e.counter") {
		t.Errorf("本地 metric 文件缺 test.e2e.counter: %s", raw)
	}
}
