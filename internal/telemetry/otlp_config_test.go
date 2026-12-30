package telemetry

// otlp_config_test.go — M1 配置面（docs/otel-remote-export-design.md §6.1/§6.2/§6.3/§9）：
// endpoint 优先级与路径归一、INSECURE 补 scheme、headers 解析与 signal 级覆盖、timeout、
// compression、resource 属性优先级，以及 mode=otlp 的装配判定（无 endpoint → 退化为 local）。
//
// 夹具（clearOTelEnv 等）在 otlp_export_test.go：宿主上残留的 OTEL_* 会经 resolveConfig
// 漏进断言，所以每个用例开头都先置空那 18 个变量。

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestResolveOTLPConfigEndpoint：通用 base 自动拼 /v1/traces|/v1/metrics；signal-specific
// 原样使用且优先于通用 base；Config 显式字段优先于 env（§6.2/§6.3）。
func TestResolveOTLPConfigEndpoint(t *testing.T) {
	cases := []struct {
		name        string
		generic     string
		traces      string
		metrics     string
		cfg         Config
		wantTraces  string
		wantMetrics string
	}{
		{
			name:       "通用 base 自动拼信号路径",
			generic:    "http://collector:9318",
			wantTraces: "http://collector:9318/v1/traces", wantMetrics: "http://collector:9318/v1/metrics",
		},
		{
			name:       "通用 base 末尾斜杠不产生双斜杠",
			generic:    "http://collector:9318/",
			wantTraces: "http://collector:9318/v1/traces", wantMetrics: "http://collector:9318/v1/metrics",
		},
		{
			name:       "通用 base 带路径前缀时拼在其后",
			generic:    "http://collector:9318/otlp",
			wantTraces: "http://collector:9318/otlp/v1/traces", wantMetrics: "http://collector:9318/otlp/v1/metrics",
		},
		{
			name:       "signal-specific 原样使用不拼路径",
			generic:    "http://collector:9318",
			traces:     "http://collector:9318/custom/traces",
			metrics:    "http://collector:9318/custom/metrics",
			wantTraces: "http://collector:9318/custom/traces", wantMetrics: "http://collector:9318/custom/metrics",
		},
		{
			name:       "只给 traces 专用时 metric 仍走通用 base",
			generic:    "http://collector:9318",
			traces:     "http://collector:9318/custom/traces",
			wantTraces: "http://collector:9318/custom/traces", wantMetrics: "http://collector:9318/v1/metrics",
		},
		{
			name:       "Config 显式字段优先于 env",
			generic:    "http://collector:9318",
			traces:     "http://env-traces/v1/traces",
			cfg:        Config{TraceEndpoint: "http://cfg-traces:1234/v1/traces"},
			wantTraces: "http://cfg-traces:1234/v1/traces", wantMetrics: "http://collector:9318/v1/metrics",
		},
		{
			name:       "没有任何 endpoint → 两个 URL 都是空（hasEndpoint false）",
			wantTraces: "", wantMetrics: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearOTelEnv(t)
			t.Setenv(envOTLPEndpoint, tc.generic)
			t.Setenv(envOTLPTracesEndpoint, tc.traces)
			t.Setenv(envOTLPMetricsEndpoint, tc.metrics)

			c := resolveOTLPConfig(tc.cfg)
			if c.tracesURL != tc.wantTraces {
				t.Errorf("tracesURL = %q, want %q", c.tracesURL, tc.wantTraces)
			}
			if c.metricsURL != tc.wantMetrics {
				t.Errorf("metricsURL = %q, want %q", c.metricsURL, tc.wantMetrics)
			}
			if got, want := c.hasEndpoint(), tc.wantTraces != "" || tc.wantMetrics != ""; got != want {
				t.Errorf("hasEndpoint() = %v, want %v", got, want)
			}
		})
	}
}

// TestResolveOTLPConfigInsecureScheme：无 scheme 的 endpoint 按 INSECURE 补 http/https；
// 已带 scheme 时 INSECURE 不生效（OTLP/HTTP 以 endpoint 的 scheme 为准，§6.1）。
func TestResolveOTLPConfigInsecureScheme(t *testing.T) {
	cases := []struct {
		name     string
		endpoint string
		insecure string
		want     string
	}{
		{name: "无 scheme 且 INSECURE 未设 → https", endpoint: "collector:9318", insecure: "", want: "https://collector:9318/v1/traces"},
		{name: "无 scheme 且 INSECURE=false → https", endpoint: "collector:9318", insecure: "false", want: "https://collector:9318/v1/traces"},
		{name: "无 scheme 且 INSECURE=true → http", endpoint: "collector:9318", insecure: "true", want: "http://collector:9318/v1/traces"},
		{name: "已带 http scheme 时 INSECURE=false 不生效", endpoint: "http://collector:9318", insecure: "false", want: "http://collector:9318/v1/traces"},
		{name: "已带 https scheme 时 INSECURE=true 不生效", endpoint: "https://collector:9318", insecure: "true", want: "https://collector:9318/v1/traces"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearOTelEnv(t)
			t.Setenv(envOTLPEndpoint, tc.endpoint)
			t.Setenv(envOTLPInsecure, tc.insecure)

			c := resolveOTLPConfig(Config{})
			if c.tracesURL != tc.want {
				t.Errorf("tracesURL = %q, want %q", c.tracesURL, tc.want)
			}
		})
	}
}

// TestResolveOTLPConfigHeaders：..._HEADERS 的 k=v,k=v 解析（含值里带 '='）；signal 级
// 变量非空时整组取代通用变量，否则沿用通用（§6.1）。
func TestResolveOTLPConfigHeaders(t *testing.T) {
	t.Run("通用 headers 解析出两个头并同时给两种信号", func(t *testing.T) {
		clearOTelEnv(t)
		t.Setenv(envOTLPHeaders, "Authorization=Bearer t0ken,x-tenant=yagent")

		c := resolveOTLPConfig(Config{})
		for _, sig := range []struct {
			name string
			h    map[string]string
		}{{"traces", c.tracesHeaders}, {"metrics", c.metricsHeaders}} {
			if len(sig.h) != 2 {
				t.Fatalf("%s headers = %v, want 2 项", sig.name, sig.h)
			}
			if sig.h["Authorization"] != "Bearer t0ken" {
				t.Errorf("%s Authorization = %q", sig.name, sig.h["Authorization"])
			}
			if sig.h["x-tenant"] != "yagent" {
				t.Errorf("%s x-tenant = %q", sig.name, sig.h["x-tenant"])
			}
		}
	})

	t.Run("signal 级 headers 整组取代通用，另一路仍用通用", func(t *testing.T) {
		clearOTelEnv(t)
		t.Setenv(envOTLPHeaders, "x-shared=1,x-tenant=yagent")
		t.Setenv(envOTLPTracesHeaders, "Authorization=Bearer traces-only")

		c := resolveOTLPConfig(Config{})
		if len(c.tracesHeaders) != 1 || c.tracesHeaders["Authorization"] != "Bearer traces-only" {
			t.Errorf("traces headers = %v, want 只有 Authorization=Bearer traces-only", c.tracesHeaders)
		}
		if c.metricsHeaders["x-tenant"] != "yagent" || len(c.metricsHeaders) != 2 {
			t.Errorf("metrics headers = %v, want 通用那组", c.metricsHeaders)
		}
	})

	t.Run("Config.Headers 优先于 env", func(t *testing.T) {
		clearOTelEnv(t)
		t.Setenv(envOTLPHeaders, "x-tenant=from-env")
		t.Setenv(envOTLPTracesHeaders, "x-tenant=from-traces-env")

		c := resolveOTLPConfig(Config{Headers: map[string]string{"x-tenant": "from-config"}})
		if c.tracesHeaders["x-tenant"] != "from-config" || c.metricsHeaders["x-tenant"] != "from-config" {
			t.Errorf("Config.Headers 没生效: traces=%v metrics=%v", c.tracesHeaders, c.metricsHeaders)
		}
	})
}

// TestParseKeyValues：k=v,k=v 的边界（空串、无 '=' 项、空键、值里带 '='、多余逗号）。
func TestParseKeyValues(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want map[string]string
	}{
		{name: "空串", raw: "", want: map[string]string{}},
		{name: "两个正常项", raw: "a=1,b=2", want: map[string]string{"a": "1", "b": "2"}},
		{name: "前后空白与多余逗号", raw: " a = 1 ,, b=2 ,", want: map[string]string{"a": "1", "b": "2"}},
		{name: "没有 '=' 的项被忽略", raw: "a=1,junk,b=2", want: map[string]string{"a": "1", "b": "2"}},
		{name: "空键被忽略", raw: "=1,b=2", want: map[string]string{"b": "2"}},
		{name: "值里带 '=' 时按首个 '=' 切", raw: "Authorization=Bearer abc==", want: map[string]string{"Authorization": "Bearer abc=="}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseKeyValues(tc.raw)
			if len(got) != len(tc.want) {
				t.Fatalf("parseKeyValues(%q) = %v, want %v", tc.raw, got, tc.want)
			}
			for k, v := range tc.want {
				if got[k] != v {
					t.Errorf("parseKeyValues(%q)[%q] = %q, want %q", tc.raw, k, got[k], v)
				}
			}
		})
	}
}

// TestResolveOTLPConfigTimeout 覆盖 §6.1 的 timeout：OTEL_EXPORTER_OTLP_TIMEOUT 是毫秒，
// 默认 10000ms（exportTimeout），Config.Timeout 优先于 env，非法值回落默认。
func TestResolveOTLPConfigTimeout(t *testing.T) {
	clearOTelEnv(t)

	if got := resolveOTLPConfig(Config{}).timeout; got != exportTimeout {
		t.Errorf("默认 timeout = %v, want %v", got, exportTimeout)
	}
	t.Setenv(envOTLPTimeout, "2500")
	if got := resolveOTLPConfig(Config{}).timeout; got != 2500*time.Millisecond {
		t.Errorf("env timeout = %v, want 2.5s", got)
	}
	if got := resolveOTLPConfig(Config{Timeout: 3 * time.Second}).timeout; got != 3*time.Second {
		t.Errorf("Config.Timeout = %v, want 3s（应优先于 env）", got)
	}
	t.Setenv(envOTLPTimeout, "not-a-number")
	if got := resolveOTLPConfig(Config{}).timeout; got != exportTimeout {
		t.Errorf("非法 timeout 的值 = %v, want 回落 %v", got, exportTimeout)
	}
}

// TestResolveOTLPConfigCompression：只有显式 gzip 才压缩，其余（none/空/未知）一律不压缩。
func TestResolveOTLPConfigCompression(t *testing.T) {
	cases := []struct {
		name string
		env  string
		cfg  string
		want bool
	}{
		{name: "env gzip", env: "gzip", want: true},
		{name: "env GZIP 大写", env: "GZIP", want: true},
		{name: "env none", env: "none", want: false},
		{name: "env 未知值", env: "brotli", want: false},
		{name: "都未设", want: false},
		{name: "Config.Compression 优先于 env", env: "none", cfg: "gzip", want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearOTelEnv(t)
			t.Setenv(envOTLPCompression, tc.env)
			if got := resolveOTLPConfig(Config{Compression: tc.cfg}).gzip; got != tc.want {
				t.Errorf("gzip = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestResolveResourceAttrsPriority：service.name 的生效顺序是
// Config.ResourceAttrs > OTEL_SERVICE_NAME > OTEL_RESOURCE_ATTRIBUTES 的 service.name >
// 默认 yagent；OTEL_RESOURCE_ATTRIBUTES 的其它键一律进 resource。
func TestResolveResourceAttrsPriority(t *testing.T) {
	t.Run("默认 service.name=yagent", func(t *testing.T) {
		clearOTelEnv(t)
		attrs := resolveResourceAttrs(Config{})
		if attrs[otlpServiceNameKey] != serviceName {
			t.Errorf("默认 %s = %q, want %q", otlpServiceNameKey, attrs[otlpServiceNameKey], serviceName)
		}
	})

	t.Run("OTEL_RESOURCE_ATTRIBUTES 的 service.name 与其它键", func(t *testing.T) {
		clearOTelEnv(t)
		t.Setenv(envResourceAttributes, "service.name=from-attrs,deployment.environment=prod")
		attrs := resolveResourceAttrs(Config{})
		if attrs[otlpServiceNameKey] != "from-attrs" {
			t.Errorf("%s = %q, want from-attrs", otlpServiceNameKey, attrs[otlpServiceNameKey])
		}
		if attrs["deployment.environment"] != "prod" {
			t.Errorf("deployment.environment = %q, want prod", attrs["deployment.environment"])
		}
	})

	t.Run("OTEL_SERVICE_NAME 覆盖 RESOURCE_ATTRIBUTES 但保留其它键", func(t *testing.T) {
		clearOTelEnv(t)
		t.Setenv(envResourceAttributes, "service.name=from-attrs,deployment.environment=prod")
		t.Setenv(envServiceName, "from-service-name")
		attrs := resolveResourceAttrs(Config{})
		if attrs[otlpServiceNameKey] != "from-service-name" {
			t.Errorf("%s = %q, want from-service-name", otlpServiceNameKey, attrs[otlpServiceNameKey])
		}
		if attrs["deployment.environment"] != "prod" {
			t.Errorf("deployment.environment = %q, want 仍然在 prod", attrs["deployment.environment"])
		}
	})

	t.Run("Config.ResourceAttrs 最高优先", func(t *testing.T) {
		clearOTelEnv(t)
		t.Setenv(envServiceName, "from-service-name")
		attrs := resolveResourceAttrs(Config{ResourceAttrs: map[string]string{
			"service.name": "from-config", "custom.key": "v",
		}})
		if attrs[otlpServiceNameKey] != "from-config" {
			t.Errorf("%s = %q, want from-config", otlpServiceNameKey, attrs[otlpServiceNameKey])
		}
		if attrs["custom.key"] != "v" {
			t.Errorf("custom.key = %q, want v", attrs["custom.key"])
		}
	})
}

// TestResolveConfigModeAndOTLP：mode 取自 Config > env；未知 mode 静默降级 local；
// otlp 分支才填 otlpConfig（local/off 时保持零值）。
func TestResolveConfigModeAndOTLP(t *testing.T) {
	clearOTelEnv(t)

	t.Setenv(envMode, "otlp")
	t.Setenv(envOTLPEndpoint, "http://collector:9318")
	res := resolveConfig(Config{Dir: t.TempDir()})
	if res.mode != "otlp" {
		t.Errorf("mode = %q, want otlp（env 生效）", res.mode)
	}
	if !res.otlp.hasEndpoint() {
		t.Error("mode=otlp 时 otlpConfig 应填好 endpoint")
	}

	t.Setenv(envMode, "local")
	res = resolveConfig(Config{Dir: t.TempDir()})
	if res.mode != "local" {
		t.Errorf("mode = %q, want local", res.mode)
	}
	if res.otlp.hasEndpoint() || res.otlp.timeout != 0 {
		t.Errorf("local 模式不该装配 otlpConfig: %+v", res.otlp)
	}

	t.Setenv(envMode, "bogus-mode")
	if got := resolveConfig(Config{Dir: t.TempDir()}).mode; got != "local" {
		t.Errorf("未知 mode 应静默降级 local，得到 %q", got)
	}
}

// TestInitOTLPWithoutEndpointFallsBackToLocal：YAGENT_TELEMETRY=otlp 但一个 endpoint 都没配 →
// 不装配 exporter（§6.4：不报错、不 panic），本地落盘照旧，Enabled() 仍为 true。
func TestInitOTLPWithoutEndpointFallsBackToLocal(t *testing.T) {
	clearOTelEnv(t)
	t.Setenv(envMode, "otlp") // 走 env 这条路（YAGENT_TELEMETRY=otlp），不是 Config.Mode
	dir := t.TempDir()
	if err := Init(Config{Dir: dir}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = Shutdown(context.Background()) })

	st := global.Load()
	if st == nil || st.store == nil {
		t.Fatal("mode=otlp 无 endpoint 时应仍然装配 store（退化 local 语义）")
	}
	if st.exporter != nil || st.store.exp != nil {
		t.Errorf("没有 endpoint 不该装配 exporter: exporter=%v store.exp=%v", st.exporter, st.store.exp)
	}
	if !Enabled() {
		t.Error("Enabled() = false，want true（本地落盘仍然生效）")
	}

	_, span := Start(context.Background(), "fallback_local_span", SpanKindInternal)
	if span == nil {
		t.Fatal("span 为 nil")
	}
	span.End()
	AddCounter("test.fallback.counter", 1, nil)
	if err := Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	for _, path := range []string{todayTracePath(dir), todayMetricsPath(dir)} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("本地落盘没写 %s: %v", path, err)
		}
	}
}

// TestInitOTLPAttachesExporter：mode=otlp + 至少一个 endpoint → runtimeState 与 store 都挂上
// 同一个 exporter，URL 从通用 base 拼出来。
func TestInitOTLPAttachesExporter(t *testing.T) {
	clearOTelEnv(t)
	if err := Init(Config{Mode: "otlp", Dir: t.TempDir(), TraceEndpoint: "http://127.0.0.1:9/custom/traces"}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = Shutdown(context.Background()) })

	st := global.Load()
	if st == nil || st.store == nil {
		t.Fatal("Init 之后 runtimeState/store 都该在")
	}
	if st.exporter == nil || st.store.exp != st.exporter {
		t.Fatalf("exporter 没挂上: state=%v store.exp=%v", st.exporter, st.store.exp)
	}
	if st.exporter.tracesURL != "http://127.0.0.1:9/custom/traces" {
		t.Errorf("tracesURL = %q, want signal-specific 原样使用", st.exporter.tracesURL)
	}
	if st.exporter.metricsURL != "" {
		t.Errorf("metricsURL = %q，没有 metric endpoint 应为空", st.exporter.metricsURL)
	}
	if !Enabled() {
		t.Error("Enabled() = false，want true")
	}
}
