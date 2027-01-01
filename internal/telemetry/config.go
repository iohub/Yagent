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

// ContentMode controls the collection level of opt-in content attributes (input/output message bodies, system prompts, tool definitions,
// tool call arguments and results) (design doc §9).
//
// The default is **ContentOff** (no message bodies are reported: they swell trace files fast). To see bodies
// you must opt in: config.toml [telemetry] content / the TUI settings panel, or the environment variable
// YAGENT_TELEMETRY_CONTENT (see the precedence comment on ContentModeValue).
type ContentMode int

const (
	// ContentOff: no content attributes are collected (the default).
	ContentOff ContentMode = iota
	// ContentRef writes only the artifact-store reference ID of the content (*_ref attributes).
	ContentRef
	// ContentFull inlines the body (directly on span attributes; the largest trace files).
	ContentFull
)

// String returns the env spelling (off / ref / full).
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

// ParseContentMode parses external text (env / config.toml / TUI selection) into a ContentMode:
// after trim + lowercase only off / ref / full are valid; anything else yields (0, false) — the caller
// treats that as "not set" and must not silently take a misspelled value as some tier.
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

// Config is the explicit configuration for Init; **zero-valued fields fall back to environment defaults**.
type Config struct {
	// Mode: off | local | otlp. "" → YAGENT_TELEMETRY, default local.
	// off = all tracers/meters become no-ops (no allocation, no goroutine);
	// local = write local JSONL only; otlp = local files + OTLP/HTTP remote export
	//   (the endpoint comes from OTEL_EXPORTER_OTLP_* env or the explicit fields below;
	//   with no endpoint at all it degrades to local semantics without error or panic).
	Mode string
	// Dir is the jsonl root directory. "" → YAGENT_TELEMETRY_DIR, then ~/.yagent/data/traces.
	Dir string
	// RetentionDays is the jsonl retention in days. <=0 → YAGENT_TELEMETRY_RETENTION_DAYS, then 7.
	RetentionDays int
	// Content is the content collection level. Zero value (ContentOff) → YAGENT_TELEMETRY_CONTENT, then off
	//   (no message bodies by default; only an explicit ref / full collects them, see the ContentMode comment).
	Content ContentMode

	// ── OTLP/HTTP remote export (design doc §6.1; zero fields also fall back to OTEL_EXPORTER_OTLP_* env) ──
	//
	// TraceEndpoint / MetricsEndpoint are full signal-specific URLs: **used as-is**, no /v1/traces
	//   path is appended (for automatic path building use the generic base env
	//   OTEL_EXPORTER_OTLP_ENDPOINT); signal-specific takes precedence over the generic base.
	TraceEndpoint   string
	MetricsEndpoint string
	// Headers are extra HTTP headers on export requests (e.g. Authorization). Requests only:
	// never written to local files, metric labels or any output (no secret leakage).
	Headers map[string]string
	// Timeout is the per-request export timeout (also the http.Client time limit).
	// <=0 → OTEL_EXPORTER_OTLP_TIMEOUT (milliseconds), then 10s.
	Timeout time.Duration
	// Compression is request body compression: gzip or "" (none). "" → OTEL_EXPORTER_OTLP_COMPRESSION.
	Compression string
	// Insecure only applies when the endpoint has **no scheme**: true adds http://, false adds https://;
	// when the endpoint already carries a scheme that scheme wins (Insecure is ignored under OTLP/HTTP).
	Insecure bool
	// CAPEM / ClientCertPEM / ClientKeyPEM are trusted CAs and mTLS client certs: either a PEM file
	// path (same meaning as the env) or inline PEM content (containing "-----BEGIN").
	// A read/parse failure only **disables the corresponding TLS setting** (no panic, no stdout).
	CAPEM         string
	ClientCertPEM string
	ClientKeyPEM  string
	// ResourceAttrs are extra resource attributes (the programmatic form of OTEL_RESOURCE_ATTRIBUTES,
	// with higher precedence than env). Effective order of service.name:
	// Config.ResourceAttrs["service.name"] > OTEL_SERVICE_NAME > env
	// OTEL_RESOURCE_ATTRIBUTES service.name > the default "yagent".
	ResourceAttrs map[string]string
}

const (
	envMode          = "YAGENT_TELEMETRY"
	envDir           = "YAGENT_TELEMETRY_DIR"
	envRetentionDays = "YAGENT_TELEMETRY_RETENTION_DAYS"
	envContent       = "YAGENT_TELEMETRY_CONTENT"

	// The OTLP/HTTP remote export surface: reuses the OTel standard environment variable names (design doc §6.1), no custom prefix.
	envOTLPEndpoint          = "OTEL_EXPORTER_OTLP_ENDPOINT"
	envOTLPTracesEndpoint    = "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"
	envOTLPMetricsEndpoint   = "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT"
	envOTLPHeaders           = "OTEL_EXPORTER_OTLP_HEADERS"
	envOTLPTracesHeaders     = "OTEL_EXPORTER_OTLP_TRACES_HEADERS"
	envOTLPMetricsHeaders    = "OTEL_EXPORTER_OTLP_METRICS_HEADERS"
	envOTLPTimeout           = "OTEL_EXPORTER_OTLP_TIMEOUT" // milliseconds
	envOTLPCompression       = "OTEL_EXPORTER_OTLP_COMPRESSION"
	envOTLPInsecure          = "OTEL_EXPORTER_OTLP_INSECURE"
	envOTLPCertificate       = "OTEL_EXPORTER_OTLP_CERTIFICATE"        // CA PEM file path
	envOTLPClientCertificate = "OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE" // mTLS client certificate
	envOTLPClientKey         = "OTEL_EXPORTER_OTLP_CLIENT_KEY"         // mTLS client private key
	envServiceName           = "OTEL_SERVICE_NAME"
	envResourceAttributes    = "OTEL_RESOURCE_ATTRIBUTES"
)

// runtimeState is the telemetry assembly in effect (an immutable snapshot, replaced via atomic.Pointer).
type runtimeState struct {
	mode    string // "off" | "local" | "otlp"
	content ContentMode
	store   *store // nil in off mode
	// exporter and store.exp point at the same instance; non-nil only when mode=otlp and at least one endpoint is set
	// (no endpoint → degrades to local semantics, no exporter is assembled).
	exporter *exporter
}

var (
	global atomic.Pointer[runtimeState]
	initMu sync.Mutex
)

// contentOverride is a **runtime override** of the content collection level (both config.toml [telemetry] content
// and the TUI settings panel write here). -1 = not overridden (fall back to state / env / default off):
// it must be initialized to -1 explicitly, otherwise 0 is indistinguishable from ContentOff and off would always count as "explicitly set".
//
// Why not rebuild state via telemetry.Init to switch: Init flushes and stops the old store/exporter,
// while the content level only affects span attribute writes; changing one atomic is enough and should not touch the storage lifecycle.
var contentOverride atomic.Int32

func init() { contentOverride.Store(-1) }

// SetContentMode sets the runtime content collection level (this process only, nothing written to disk).
func SetContentMode(m ContentMode) { contentOverride.Store(int32(m)) }

// ResetContentMode clears the runtime override and falls back to state / env / default off.
func ResetContentMode() { contentOverride.Store(-1) }

// resolvedConfig is the result of resolveConfig: the **effective configuration** after every zero-valued
// Config field has fallen back to the environment default (internal struct, not exported API).
type resolvedConfig struct {
	mode          string // "off" | "local" | "otlp"
	dir           string
	retentionDays int
	content       ContentMode
	// resourceAttrs are the effective resource attributes (including service.name). The local envelope
	// (encodeEnvelope) and remote metric encoding share the same copy — local and remote resources must match.
	resourceAttrs map[string]string
	// otlp is filled only when mode=="otlp"; with no endpoint hasEndpoint()==false and
	// buildState assembles no exporter (degrades to local semantics, §6.4).
	otlp otlpConfig
}

// otlpConfig is the effective remote export configuration for mode=otlp (a read-only snapshot after resolveConfig).
type otlpConfig struct {
	tracesURL      string
	metricsURL     string
	tracesHeaders  map[string]string
	metricsHeaders map[string]string
	timeout        time.Duration
	gzip           bool
	// caCert / clientCert / clientKey are PEM file paths or inline PEM (see the Config comment).
	caCert     string
	clientCert string
	clientKey  string
}

// hasEndpoint reports whether at least one signal endpoint is set; none → degrades to local semantics.
func (c otlpConfig) hasEndpoint() bool {
	return c.tracesURL != "" || c.metricsURL != ""
}

// resolveConfig falls back each zero-valued Config field to the environment default (§6.2 precedence:
// explicit Config fields > env).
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
		// stays off
	case "local":
		// stays local
	case "otlp":
		// local files + OTLP/HTTP remote export; with no endpoint buildState degrades to local semantics.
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
			// default off: no message bodies are reported — bodies (dialogue, system prompts, tool args/results) would
			// swell trace files fast. To see bodies, explicitly set YAGENT_TELEMETRY_CONTENT=ref|full,
			// or choose it in config.toml [telemetry] content / the TUI settings panel.
			content = ContentOff
		}
	}
	res.content = content

	// Resource attributes are independent of mode: the local envelope uses the same effective config (§7.1).
	res.resourceAttrs = resolveResourceAttrs(cfg)
	if mode == "otlp" {
		res.otlp = resolveOTLPConfig(cfg)
	}
	return res
}

// resolveResourceAttrs computes the effective resource attributes: default service.name=yagent;
// every other OTEL_RESOURCE_ATTRIBUTES key goes into the resource; OTEL_SERVICE_NAME overrides
// service.name; Config.ResourceAttrs takes precedence over env (including its service.name).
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

// resolveOTLPConfig assembles the remote export configuration for mode=otlp (§6.1 / §6.2 / §6.3).
// Pure function: reads only env and cfg, opens no connection and reads no cert files (certs are read in newExporter).
func resolveOTLPConfig(cfg Config) otlpConfig {
	insecure := cfg.Insecure || envBool(envOTLPInsecure)
	generic := strings.TrimSpace(os.Getenv(envOTLPEndpoint))

	var c otlpConfig
	// endpoint: signal-specific (Config field > env) is used as-is; otherwise the generic base plus the path.
	c.tracesURL = resolveEndpointURL(generic,
		firstNonEmpty(cfg.TraceEndpoint, os.Getenv(envOTLPTracesEndpoint)), "/v1/traces", insecure)
	c.metricsURL = resolveEndpointURL(generic,
		firstNonEmpty(cfg.MetricsEndpoint, os.Getenv(envOTLPMetricsEndpoint)), "/v1/metrics", insecure)

	// headers: explicit Config.Headers beats env (both signals share one set); otherwise per-signal env
	//   (..._TRACES_HEADERS / ..._METRICS_HEADERS beat the generic ..._HEADERS).
	if len(cfg.Headers) > 0 {
		c.tracesHeaders = cloneHeaders(cfg.Headers)
		c.metricsHeaders = cloneHeaders(cfg.Headers)
	} else {
		base := parseKeyValues(os.Getenv(envOTLPHeaders))
		c.tracesHeaders = headersForSignal(base, os.Getenv(envOTLPTracesHeaders))
		c.metricsHeaders = headersForSignal(base, os.Getenv(envOTLPMetricsHeaders))
	}

	// timeout: Config.Timeout > OTEL_EXPORTER_OTLP_TIMEOUT (milliseconds) > 10s.
	if cfg.Timeout > 0 {
		c.timeout = cfg.Timeout
	} else {
		ms := envInt(envOTLPTimeout, int(exportTimeout/time.Millisecond))
		c.timeout = time.Duration(ms) * time.Millisecond
	}

	// compression: only an explicit gzip compresses; everything else (none/empty/unknown) is uncompressed.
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

// resolveEndpointURL computes the final URL for a signal per the §6.2 precedence:
// signal-specific is **used as-is** (no path appended, you must write /v1/traces yourself); otherwise the generic base plus
// suffix (/v1/traces or /v1/metrics). When the endpoint has no scheme, insecure decides
// http:// (true) or https:// (false); an existing scheme wins.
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

// withDefaultScheme only adds a scheme to endpoints "without one"; one that has a scheme is returned as-is.
// Without a port, http→80 / https→443 is handled by the http.Client default; no explicit port is added here.
func withDefaultScheme(raw string, insecure bool) string {
	if strings.Contains(raw, "://") {
		return raw
	}
	if insecure {
		return "http://" + raw
	}
	return "https://" + raw
}

// headersForSignal: signal-specific headers (..._TRACES_HEADERS / ..._METRICS_HEADERS)
// beat the generic ..._HEADERS — as in the OTel SDK, a non-empty signal-level variable replaces the whole generic set.
func headersForSignal(generic map[string]string, signalEnv string) map[string]string {
	if s := strings.TrimSpace(signalEnv); s != "" {
		if h := parseKeyValues(s); len(h) > 0 {
			return h
		}
	}
	return generic
}

// parseKeyValues parses the OTel k1=v1,k2=v2 list (W3C Baggage style: comma separated,
// **no semicolons** — that is the gRPC metadata form). Each item is split on the **first** '='; keys and values
// are trimmed; items without '=' or with an empty key are ignored. The returned map is never nil.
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

// cloneHeaders copies the headers map (the exporter keeps its own copy, not sharing a mutable map with Config).
func cloneHeaders(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// envBool parses a boolean env ("1"/"true"/"TRUE" etc.); empty or unparsable → false.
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

// firstNonEmpty returns the first string that is non-empty after trimming (for the Config field > env precedence).
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// defaultTracesDir is the default jsonl root ~/.yagent/data/traces (same convention as ~/.yagent/logs).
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

// buildState assembles a usable runtimeState from cfg (creating and starting a store when needed).
func buildState(cfg Config) (*runtimeState, error) {
	res := resolveConfig(cfg)
	// Resource attributes are a package-level effective snapshot: the local envelope (encodeEnvelope) and remote metric
	// encoding both read it, keeping local and remote resources consistent (§7.1).
	setResourceAttrs(res.resourceAttrs)
	if res.mode == "off" {
		return &runtimeState{mode: res.mode, content: res.content}, nil
	}
	if err := os.MkdirAll(res.dir, 0o755); err != nil {
		return nil, fmt.Errorf("telemetry: create dir %s: %w", res.dir, err)
	}
	// The retention sweep runs once at startup (§9).
	cleanOldFiles(res.dir, res.retentionDays)
	st := newStore(res.dir)
	var exp *exporter
	if res.mode == "otlp" && res.otlp.hasEndpoint() {
		// Pure construction (no connection, no goroutine); with no endpoint no exporter is assembled and
		// it degrades to local semantics (§6.4: no error, no panic).
		exp = newExporter(res.otlp)
		st.exp = exp
	}
	st.start()
	return &runtimeState{mode: res.mode, content: res.content, store: st, exporter: exp}, nil
}

// currentState is lazily initialized: the first use reads env and starts the background goroutine (off mode starts none).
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
		// The directory cannot even be created: degrade to off, never panic and never block the caller.
		st = &runtimeState{mode: "off", content: ContentOff}
	}
	global.Store(st)
	return st
}

// Init explicitly (re-entrantly) initializes telemetry: rebuilds the store and flushes then stops the old one.
//
// Tests use it to point Dir at t.TempDir(); app assembly can use it to configure once at startup.
// Safe to call repeatedly; off mode starts no goroutine.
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
	// Switch to the new state first, then stop the old store — concurrent writers land on the new store at once.
	global.Store(st)
	shutdownStore(old)
	return nil
}

// shutdownStore stops the old store (waits at most 5s so Init does not hang).
func shutdownStore(st *runtimeState) {
	if st == nil || st.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = st.store.shutdown(ctx)
}

// Enabled reports whether telemetry is currently active (off mode or already Shutdown → false).
// Does not trigger lazy initialization (no goroutine is started here).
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

// ContentModeValue returns the effective content collection level (evaluated on every call; write points check only this function).
//
// Precedence: the explicit runtime value (config.toml [telemetry] content / TUI settings panel → atomic override)
// > env YAGENT_TELEMETRY_CONTENT (when explicitly set to off / ref / full)
// > default off (no message bodies reported).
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
