package telemetry

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ContentMode 控制 Opt-In 内容属性（输入/输出消息正文、系统提示词、工具定义、
// 工具调用参数与结果）的采集级别（设计文档 §9）。
//
// 默认值是 **ContentOff**（不上报消息体：正文会让 trace 文件迅速膨胀）。要看正文
// 必须显式开启：config.toml 的 [telemetry] content / TUI 设置面板，或环境变量
// YAGENT_TELEMETRY_CONTENT（见 ContentModeValue 的优先级注释）。
type ContentMode int

const (
	// ContentOff：不采任何内容属性（默认值）。
	ContentOff ContentMode = iota
	// ContentRef 只写内容在 artifact store 里的引用 ID（*_ref 属性）。
	ContentRef
	// ContentFull 内联正文（正文直接落在 span 属性上，trace 文件最大）。
	ContentFull
)

// String 返回 env 里对应的写法（off / ref / full）。
func (m ContentMode) String() string {
	switch m {
	case ContentRef:
		return "ref"
	case ContentFull:
		return "full"
	default:
		return "off"
	}
}

// ParseContentMode 把外部文本（env / config.toml / TUI 选择）解析成 ContentMode：
// trim + 小写后命中 off / ref / full 才算合法，其余一律 (0, false) —— 调用方据此
// 按「没写」处理，不要把拼错的值静默当成某个档位。
func ParseContentMode(s string) (ContentMode, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "off":
		return ContentOff, true
	case "ref":
		return ContentRef, true
	case "full":
		return ContentFull, true
	default:
		return 0, false
	}
}

// Config 是 Init 的显式配置；**零值字段回落到环境变量默认**。
type Config struct {
	// Mode: off | local | otlp。"" → YAGENT_TELEMETRY，默认 local。
	// off = 所有 tracer/meter 变 no-op（零分配、零 goroutine）；
	// local = 只写本地 JSONL；otlp = 本地落盘 + OTLP/HTTP 远程上报
	// （endpoint 由 OTEL_EXPORTER_OTLP_* env 或下面 Config 的显式字段指定；
	// endpoint 全空时退化为 local 语义，不报错不 panic）。
	Mode string
	// Dir 是 jsonl 根目录。"" → YAGENT_TELEMETRY_DIR，再默认 ~/.yagent/data/traces。
	Dir string
	// RetentionDays 是 jsonl 保留天数。<=0 → YAGENT_TELEMETRY_RETENTION_DAYS，再默认 7。
	RetentionDays int
	// Content 是内容采集级别。零值（ContentOff）→ YAGENT_TELEMETRY_CONTENT，再默认 off
	// （默认不上报消息体；显式写 ref / full 才采集正文，见 ContentMode 的注释）。
	Content ContentMode

	// ── OTLP/HTTP 远程上报（设计文档 §6.1；零值字段同样回落到 OTEL_EXPORTER_OTLP_* env）──
	//
	// TraceEndpoint / MetricsEndpoint 是 signal-specific 的完整 URL：**原样使用**，不拼
	// /v1/traces 之类的路径（要自动拼路径请用通用 base 的 env
	// OTEL_EXPORTER_OTLP_ENDPOINT）；优先级 signal-specific > 通用 base。
	TraceEndpoint   string
	MetricsEndpoint string
	// Headers 是附加到导出请求上的 HTTP 头（如 Authorization）。只用于请求：
	// 绝不写入本地文件、metric 标签或任何输出（敏感信息不泄漏）。
	Headers map[string]string
	// Timeout 是单次导出请求的超时（同时也是 http.Client 的时间上限）。
	// <=0 → OTEL_EXPORTER_OTLP_TIMEOUT（毫秒），再默认 10s。
	Timeout time.Duration
	// Compression 是请求体压缩：gzip 或 ""（none）。"" → OTEL_EXPORTER_OTLP_COMPRESSION。
	Compression string
	// Insecure 只在 endpoint **未带 scheme** 时生效：true 补 http://，false 补 https://；
	// endpoint 已带 scheme 时以 scheme 为准（OTLP/HTTP 下忽略 Insecure）。
	Insecure bool
	// CAPEM / ClientCertPEM / ClientKeyPEM 是受信 CA 与 mTLS 客户端证书：可以是 PEM 文件
	// 路径（与 env 同义），也可以直接是内联 PEM 内容（含 "-----BEGIN"）。
	// 读取/解析失败只**禁用对应 TLS 配置**（不 panic、不写 stdout）。
	CAPEM         string
	ClientCertPEM string
	ClientKeyPEM  string
	// ResourceAttrs 是附加到 resource 上的属性（OTEL_RESOURCE_ATTRIBUTES 的程序化版本，
	// 优先级高于 env）。service.name 的生效顺序：
	// Config.ResourceAttrs["service.name"] > OTEL_SERVICE_NAME > env
	// OTEL_RESOURCE_ATTRIBUTES 里的 service.name > 默认 "yagent"。
	ResourceAttrs map[string]string
}

const (
	envMode          = "YAGENT_TELEMETRY"
	envDir           = "YAGENT_TELEMETRY_DIR"
	envRetentionDays = "YAGENT_TELEMETRY_RETENTION_DAYS"
	envContent       = "YAGENT_TELEMETRY_CONTENT"

	// OTLP/HTTP 远程上报的配置面：复用 OTel 标准环境变量名（设计文档 §6.1），不自造前缀。
	envOTLPEndpoint          = "OTEL_EXPORTER_OTLP_ENDPOINT"
	envOTLPTracesEndpoint    = "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"
	envOTLPMetricsEndpoint   = "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT"
	envOTLPHeaders           = "OTEL_EXPORTER_OTLP_HEADERS"
	envOTLPTracesHeaders     = "OTEL_EXPORTER_OTLP_TRACES_HEADERS"
	envOTLPMetricsHeaders    = "OTEL_EXPORTER_OTLP_METRICS_HEADERS"
	envOTLPTimeout           = "OTEL_EXPORTER_OTLP_TIMEOUT" // 毫秒
	envOTLPCompression       = "OTEL_EXPORTER_OTLP_COMPRESSION"
	envOTLPInsecure          = "OTEL_EXPORTER_OTLP_INSECURE"
	envOTLPCertificate       = "OTEL_EXPORTER_OTLP_CERTIFICATE"        // CA PEM 文件路径
	envOTLPClientCertificate = "OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE" // mTLS 客户端证书
	envOTLPClientKey         = "OTEL_EXPORTER_OTLP_CLIENT_KEY"         // mTLS 客户端私钥
	envServiceName           = "OTEL_SERVICE_NAME"
	envResourceAttributes    = "OTEL_RESOURCE_ATTRIBUTES"
)

// runtimeState 是当前生效的遥测装配（不可变快照，替换用 atomic.Pointer）。
type runtimeState struct {
	mode    string // "off" | "local" | "otlp"
	content ContentMode
	store   *store // off 模式为 nil
	// exporter 与 store.exp 指向同一实例；仅 mode=otlp 且至少有一个 endpoint 时非 nil
	// （endpoint 全空 → 退化为 local 语义，不装配 exporter）。
	exporter *exporter
}

var (
	global atomic.Pointer[runtimeState]
	initMu sync.Mutex
)

// contentOverride 是内容采集级别的**运行时覆盖**（config.toml 的 [telemetry] content
// 与 TUI 设置面板都写这里）。-1 = 未覆盖（回落到 state / env / 默认 off）：
// 必须显式初始化成 -1，否则 0 与 ContentOff 分不开，off 会永远被当成「用户显式设了」。
//
// 为什么不用 telemetry.Init 重建 state 来切换：Init 会 flush 并停掉旧 store/exporter，
// 而内容级别只影响 span 属性写入，改一个原子就够，不该动存储生命周期。
var contentOverride atomic.Int32

func init() { contentOverride.Store(-1) }

// SetContentMode 设置运行期内容采集级别（仅本进程，不写盘）。
func SetContentMode(m ContentMode) { contentOverride.Store(int32(m)) }

// ResetContentMode 清掉运行期覆盖，回落到 state / env / 默认 off。
func ResetContentMode() { contentOverride.Store(-1) }

// resolvedConfig 是 resolveConfig 的结果：Config 零值字段逐项回落到环境变量默认之后的
// **生效配置**（内部结构，不是 exported API）。
type resolvedConfig struct {
	mode          string // "off" | "local" | "otlp"
	dir           string
	retentionDays int
	content       ContentMode
	// resourceAttrs 是生效的 resource 属性（含 service.name）。本地信封
	// （encodeEnvelope）与远程 metric 编码共用同一份 —— 本地与远端 resource 必须一致。
	resourceAttrs map[string]string
	// otlp 只在 mode=="otlp" 时填充；endpoint 全空时 hasEndpoint()==false，
	// buildState 不装配 exporter（退化为 local 语义，§6.4）。
	otlp otlpConfig
}

// otlpConfig 是 mode=otlp 时生效的远程导出配置（resolveConfig 之后的只读快照）。
type otlpConfig struct {
	tracesURL      string
	metricsURL     string
	tracesHeaders  map[string]string
	metricsHeaders map[string]string
	timeout        time.Duration
	gzip           bool
	// caCert / clientCert / clientKey 是 PEM 文件路径或内联 PEM（见 Config 注释）。
	caCert     string
	clientCert string
	clientKey  string
}

// hasEndpoint 报告是否至少配了一个 signal 的 endpoint；都没有 → 退化为 local 语义。
func (c otlpConfig) hasEndpoint() bool {
	return c.tracesURL != "" || c.metricsURL != ""
}

// resolveConfig 把 Config 的零值字段逐项回落到环境变量默认（§6.2 的优先级：
// Config 显式字段 > env）。
func resolveConfig(cfg Config) resolvedConfig {
	var res resolvedConfig

	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	if mode == "" {
		mode = strings.ToLower(strings.TrimSpace(os.Getenv(envMode)))
	}
	if mode == "" {
		mode = "local"
	}
	switch mode {
	case "off":
		// 保持 off
	case "local":
		// 保持 local
	case "otlp":
		// 本地落盘 + OTLP/HTTP 远程上报；endpoint 全空时 buildState 退化为 local 语义。
	default:
		mode = "local"
	}
	res.mode = mode

	res.dir = strings.TrimSpace(cfg.Dir)
	if res.dir == "" {
		res.dir = strings.TrimSpace(os.Getenv(envDir))
	}
	if res.dir == "" {
		res.dir = defaultTracesDir()
	}

	res.retentionDays = cfg.RetentionDays
	if res.retentionDays <= 0 {
		res.retentionDays = envInt(envRetentionDays, defaultRetentionDays)
	}
	if res.retentionDays <= 0 {
		res.retentionDays = defaultRetentionDays
	}

	content := cfg.Content
	if content == ContentOff {
		if m, ok := ParseContentMode(os.Getenv(envContent)); ok {
			content = m
		} else {
			// 默认 off：不上报消息体 —— 正文（对话、系统提示词、工具参数/结果）会让
			// trace 文件迅速膨胀。要看正文必须显式写 YAGENT_TELEMETRY_CONTENT=ref|full，
			// 或在 config.toml 的 [telemetry] content / TUI 设置面板里选。
			content = ContentOff
		}
	}
	res.content = content

	// resource 属性与 mode 无关：本地信封也用同一份生效配置（§7.1）。
	res.resourceAttrs = resolveResourceAttrs(cfg)
	if mode == "otlp" {
		res.otlp = resolveOTLPConfig(cfg)
	}
	return res
}

// resolveResourceAttrs 算出生效的 resource 属性：默认 service.name=yagent；
// OTEL_RESOURCE_ATTRIBUTES 的其余键全部进 resource；OTEL_SERVICE_NAME 覆盖
// service.name；Config.ResourceAttrs 优先于 env（含其中的 service.name）。
func resolveResourceAttrs(cfg Config) map[string]string {
	attrs := parseKeyValues(os.Getenv(envResourceAttributes))
	if sn := strings.TrimSpace(os.Getenv(envServiceName)); sn != "" {
		attrs[otlpServiceNameKey] = sn
	}
	for k, v := range cfg.ResourceAttrs {
		if strings.TrimSpace(k) != "" {
			attrs[k] = v
		}
	}
	if attrs[otlpServiceNameKey] == "" {
		attrs[otlpServiceNameKey] = serviceName
	}
	return attrs
}

// resolveOTLPConfig 装配 mode=otlp 的远程导出配置（§6.1 / §6.2 / §6.3）。
// 纯函数：只读 env 与 cfg，不建连接、不读证书文件（证书在 newExporter 里读）。
func resolveOTLPConfig(cfg Config) otlpConfig {
	insecure := cfg.Insecure || envBool(envOTLPInsecure)
	generic := strings.TrimSpace(os.Getenv(envOTLPEndpoint))

	var c otlpConfig
	// endpoint：signal-specific（Config 字段 > env）原样使用；否则通用 base 拼路径。
	c.tracesURL = resolveEndpointURL(generic,
		firstNonEmpty(cfg.TraceEndpoint, os.Getenv(envOTLPTracesEndpoint)), "/v1/traces", insecure)
	c.metricsURL = resolveEndpointURL(generic,
		firstNonEmpty(cfg.MetricsEndpoint, os.Getenv(envOTLPMetricsEndpoint)), "/v1/metrics", insecure)

	// headers：Config 显式 Headers 优先于 env（两套信号共用同一组）；否则按 signal 取 env
	//（..._TRACES_HEADERS / ..._METRICS_HEADERS 优先于通用 ..._HEADERS）。
	if len(cfg.Headers) > 0 {
		c.tracesHeaders = cloneHeaders(cfg.Headers)
		c.metricsHeaders = cloneHeaders(cfg.Headers)
	} else {
		base := parseKeyValues(os.Getenv(envOTLPHeaders))
		c.tracesHeaders = headersForSignal(base, os.Getenv(envOTLPTracesHeaders))
		c.metricsHeaders = headersForSignal(base, os.Getenv(envOTLPMetricsHeaders))
	}

	// timeout：Config.Timeout > OTEL_EXPORTER_OTLP_TIMEOUT（毫秒）> 10s。
	if cfg.Timeout > 0 {
		c.timeout = cfg.Timeout
	} else {
		ms := envInt(envOTLPTimeout, int(exportTimeout/time.Millisecond))
		c.timeout = time.Duration(ms) * time.Millisecond
	}

	// compression：只有显式 gzip 才压缩，其余（含 none/空/未知）一律不压缩。
	comp := strings.ToLower(strings.TrimSpace(cfg.Compression))
	if comp == "" {
		comp = strings.ToLower(strings.TrimSpace(os.Getenv(envOTLPCompression)))
	}
	c.gzip = comp == "gzip"

	c.caCert = firstNonEmpty(cfg.CAPEM, os.Getenv(envOTLPCertificate))
	c.clientCert = firstNonEmpty(cfg.ClientCertPEM, os.Getenv(envOTLPClientCertificate))
	c.clientKey = firstNonEmpty(cfg.ClientKeyPEM, os.Getenv(envOTLPClientKey))
	return c
}

// resolveEndpointURL 按 §6.2 的优先级算出某个 signal 的最终 URL：
// signal-specific **原样使用**（不拼路径，须自己写 /v1/traces）；否则用通用 base 拼上
// suffix（/v1/traces 或 /v1/metrics）。endpoint 未带 scheme 时按 insecure 补
// http://（true）或 https://（false）；已带 scheme 则以 scheme 为准。
func resolveEndpointURL(genericBase, signalEndpoint, suffix string, insecure bool) string {
	if ep := strings.TrimSpace(signalEndpoint); ep != "" {
		return withDefaultScheme(ep, insecure)
	}
	base := strings.TrimSpace(genericBase)
	if base == "" {
		return ""
	}
	return strings.TrimSuffix(withDefaultScheme(base, insecure), "/") + suffix
}

// withDefaultScheme 只给「未带 scheme」的 endpoint 补 scheme；已带 scheme 原样返回。
// 无端口时 http→80 / https→443 由 http.Client 默认处理，这里不显式补端口。
func withDefaultScheme(raw string, insecure bool) string {
	if strings.Contains(raw, "://") {
		return raw
	}
	if insecure {
		return "http://" + raw
	}
	return "https://" + raw
}

// headersForSignal：signal-specific headers（..._TRACES_HEADERS / ..._METRICS_HEADERS）
// 优先于通用 ..._HEADERS —— 与 OTel SDK 一致，signal 级变量一旦非空就整组取代通用变量。
func headersForSignal(generic map[string]string, signalEnv string) map[string]string {
	if s := strings.TrimSpace(signalEnv); s != "" {
		if h := parseKeyValues(s); len(h) > 0 {
			return h
		}
	}
	return generic
}

// parseKeyValues 解析 OTel 的 k1=v1,k2=v2 列表（W3C Baggage 风格：按逗号分隔，
// **不支持分号** —— 那是 gRPC metadata 的口径）。每项按**首个** '=' 切分，键/值都
// trim；没有 '=' 或键为空的项直接忽略。返回的 map 永不为 nil。
func parseKeyValues(raw string) map[string]string {
	out := make(map[string]string)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return out
	}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		out[k] = strings.TrimSpace(v)
	}
	return out
}

// cloneHeaders 复制 headers map（导出器持有自己的副本，避免与 Config 共享可变 map）。
func cloneHeaders(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// envBool 解析布尔 env（"1"/"true"/"TRUE" 等）；空或解析失败 → false。
func envBool(key string) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return false
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false
	}
	return b
}

// firstNonEmpty 返回第一个 trim 后非空的字符串（用于 Config 显式字段 > env 的优先级）。
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// defaultTracesDir 是默认 jsonl 根目录 ~/.yagent/data/traces（与 ~/.yagent/logs 同级约定）。
func defaultTracesDir() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".yagent", "data", "traces")
	}
	return filepath.Join(os.TempDir(), "yagent", "data", "traces")
}

func envInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

// buildState 按 cfg 装配一个可用的 runtimeState（必要时新建并启动 store）。
func buildState(cfg Config) (*runtimeState, error) {
	res := resolveConfig(cfg)
	// resource 属性是包级生效快照：本地信封（encodeEnvelope）与远程 metric 编码都取它，
	// 保证本地与远端的 resource 一致（§7.1）。
	setResourceAttrs(res.resourceAttrs)
	if res.mode == "off" {
		return &runtimeState{mode: res.mode, content: res.content}, nil
	}
	if err := os.MkdirAll(res.dir, 0o755); err != nil {
		return nil, fmt.Errorf("telemetry: create dir %s: %w", res.dir, err)
	}
	// 保留期清扫在启动时做一次（§9）。
	cleanOldFiles(res.dir, res.retentionDays)
	st := newStore(res.dir)
	var exp *exporter
	if res.mode == "otlp" && res.otlp.hasEndpoint() {
		// 纯构造（不建连接、不起 goroutine）；endpoint 全空 → 不装配 exporter，
		// 退化为 local 语义（§6.4：不报错、不 panic）。
		exp = newExporter(res.otlp)
		st.exp = exp
	}
	st.start()
	return &runtimeState{mode: res.mode, content: res.content, store: st, exporter: exp}, nil
}

// currentState 惰性初始化：首次使用读 env、起后台 goroutine（off 模式不起）。
func currentState() *runtimeState {
	if st := global.Load(); st != nil {
		return st
	}
	initMu.Lock()
	defer initMu.Unlock()
	if st := global.Load(); st != nil {
		return st
	}
	st, err := buildState(Config{})
	if err != nil {
		// 连目录都建不起来：退化为 off，永不 panic、永不阻塞业务。
		st = &runtimeState{mode: "off", content: ContentOff}
	}
	global.Store(st)
	return st
}

// Init 显式（可重入）初始化遥测：重建 store，旧的 flush 后停掉。
//
// 测试用它把 Dir 指到 t.TempDir()；app 装配可用它在启动期一次性配置。
// 可重复调用；off 模式下不启动任何 goroutine。
func Init(cfg Config) (err error) {
	defer func() {
		if recover() != nil {
			err = fmt.Errorf("telemetry: init panicked (recovered)")
		}
	}()
	initMu.Lock()
	defer initMu.Unlock()

	old := global.Load()
	st, berr := buildState(cfg)
	if berr != nil {
		res := resolveConfig(cfg)
		global.Store(&runtimeState{mode: "off", content: res.content})
		shutdownStore(old)
		return berr
	}
	// 先切到新状态，再停旧 store —— 并发写入立刻落到新 store 上。
	global.Store(st)
	shutdownStore(old)
	return nil
}

// shutdownStore 停掉旧 store（最多等 5s，避免 Init 被卡住）。
func shutdownStore(st *runtimeState) {
	if st == nil || st.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = st.store.shutdown(ctx)
}

// Enabled 报告遥测当前是否生效（off 模式或已 Shutdown → false）。
// 不会触发惰性初始化（不在这里起 goroutine）。
func Enabled() (on bool) {
	defer func() {
		if recover() != nil {
			on = false
		}
	}()
	if st := global.Load(); st != nil {
		return st.store != nil && !st.store.closed.Load()
	}
	return resolveConfig(Config{}).mode != "off"
}

// ContentModeValue 返回生效的内容采集级别（每次调用动态求值，写入点只查这一个函数）。
//
// 优先级：运行期显式值（config.toml [telemetry] content / TUI 设置面板 → 原子 override）
// > env YAGENT_TELEMETRY_CONTENT（显式设置了 off / ref / full 时）
// > 默认 off（不上报消息体）。
func ContentModeValue() (m ContentMode) {
	defer func() {
		if recover() != nil {
			m = ContentOff
		}
	}()
	if v := contentOverride.Load(); v >= 0 {
		return ContentMode(v)
	}
	if st := global.Load(); st != nil {
		return st.content
	}
	return resolveConfig(Config{}).content
}
