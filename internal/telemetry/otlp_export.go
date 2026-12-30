package telemetry

// otlp_export.go — OTLP/HTTP 远程导出器（设计文档 §7.2，里程碑 M2）。
//
// 结构：有界队列（chan，容量 exportQueueBatches 批）+ 一条 supervise 管辖的 runner。
// writer goroutine（store.flush）只做「已编码字节 → 非阻塞入队」，**永不做网络 I/O**
// —— 否则 collector 故障会拖住本地落盘 → 4096 队列打满 → 全量丢。
//
// 纪律（与包内其它文件一致）：
//   - 零外部依赖：只用标准库 net/http / compress/gzip / crypto/tls；
//   - 绝不写 stdout/stderr：失败只计数（export_dropped），由 store.flush 纳入 metric；
//   - 不泄漏敏感信息：headers（含 token）只进请求头，不落盘、不进标签、不进错误串；
//   - 禁裸 goroutine：唯一的后台 runner 走
//     supervise.Root().Go("telemetry/otlp-export", …)（scripts/check_no_bare_go.sh）。

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"yagent/internal/supervise"
)

const (
	// exportQueueBatches 是导出队列的有界长度（批数）：满则丢弃并计入 export_dropped。
	exportQueueBatches = 16
	// exportMaxRetries 是单批的最大重试次数（首次尝试之外再试 3 次）。
	exportMaxRetries = 3
	// exportTimeout 是单次导出的默认超时（OTEL_EXPORTER_OTLP_TIMEOUT 可覆盖）。
	// http.Client.Timeout 必须设置：supervise 根域 ctx 永不取消，没有它一次挂死的
	// 连接会永远占住 runner（§7.2 的关键约束）。
	exportTimeout = 10 * time.Second
	// exportBackoffBase 是首次重试的退避时长，之后每次翻倍（500ms → 1s → 2s）。
	exportBackoffBase = 500 * time.Millisecond
	// exportDroppedMetric 是导出丢弃计数指标名（§7.4：走同一条 metric 上报路径）。
	exportDroppedMetric = "yagent.telemetry.export_dropped"
)

// exportItem 是投进导出队列的一批已编码数据。
type exportItem struct {
	kind    string // "traces" | "metrics"
	payload []byte // 已编码的 OTLP JSON 请求体
	n       int    // 批内数据点数（spans / metric 样本数；只作观测，不进请求体）
}

// exporter 是 OTLP/HTTP 导出器：一个有界队列 + 一条 supervise 管辖的 runner。
// 纯内存构造（newExporter 不建连接、不起 goroutine），start() 之后才开始工作。
type exporter struct {
	client         *http.Client
	tracesURL      string
	metricsURL     string
	tracesHeaders  map[string]string
	metricsHeaders map[string]string
	gzip           bool
	timeout        time.Duration

	ch     chan exportItem
	stopCh chan struct{}
	done   chan struct{}

	started  atomic.Bool
	stopOnce sync.Once
	// dropped 是导出最终失败的批数（队列满 / 重试耗尽 / 编码失败），由 store.flush
	// 作为 export_dropped counter 纳入 metric。
	dropped atomic.Int64
}

// newExporter 构造导出器（纯构造：不建立连接、不起 goroutine）。
func newExporter(cfg otlpConfig) *exporter {
	timeout := cfg.timeout
	if timeout <= 0 {
		timeout = exportTimeout
	}
	return &exporter{
		client: &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				MaxIdleConnsPerHost: 2,
				IdleConnTimeout:     30 * time.Second,
				TLSClientConfig:     buildTLSConfig(cfg),
			},
		},
		tracesURL:      cfg.tracesURL,
		metricsURL:     cfg.metricsURL,
		tracesHeaders:  cloneHeaders(cfg.tracesHeaders),
		metricsHeaders: cloneHeaders(cfg.metricsHeaders),
		gzip:           cfg.gzip,
		timeout:        timeout,
		ch:             make(chan exportItem, exportQueueBatches),
		stopCh:         make(chan struct{}),
		done:           make(chan struct{}),
	}
}

// buildTLSConfig 按配置装配客户端 TLS：受信 CA（RootCAs）与 mTLS 客户端证书。
// 证书读取或解析失败只**禁用对应那一项**（不 panic、不写 stdout —— 遥测是旁路观测）。
func buildTLSConfig(cfg otlpConfig) *tls.Config {
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if ca := readPEM(cfg.caCert); len(ca) > 0 {
		pool := x509.NewCertPool()
		if pool.AppendCertsFromPEM(ca) {
			tlsCfg.RootCAs = pool
		}
	}
	// mTLS 只在客户端证书与私钥两者齐备且能配成 key pair 时启用。
	if cert := readPEM(cfg.clientCert); len(cert) > 0 {
		if key := readPEM(cfg.clientKey); len(key) > 0 {
			if pair, err := tls.X509KeyPair(cert, key); err == nil {
				tlsCfg.Certificates = []tls.Certificate{pair}
			}
		}
	}
	return tlsCfg
}

// readPEM 取 PEM 字节：值里含 "-----BEGIN" 视作内联 PEM，否则当文件路径读。
// 读不到返回 nil（调用方据此禁用该项 TLS 配置）。
func readPEM(value string) []byte {
	v := strings.TrimSpace(value)
	if v == "" {
		return nil
	}
	if strings.Contains(v, "-----BEGIN") {
		return []byte(v)
	}
	data, err := os.ReadFile(v)
	if err != nil {
		return nil
	}
	return data
}

// start 启动后台 runner（每个 exporter 只能 start 一次）。
//
// 走 supervise 根域（全仓硬禁裸 `go`）：根域 ctx 永不取消，退出由 stopCh/done 说话。
func (e *exporter) start() {
	if e == nil || e.started.Swap(true) {
		return
	}
	supervise.Root().Go("telemetry/otlp-export", func(context.Context) { e.run() })
}

// enqueue 非阻塞投递一批已编码数据：队列满 → 丢弃 + 计数（绝不阻塞 flush）。
func (e *exporter) enqueue(item exportItem) {
	if e == nil {
		return
	}
	select {
	case e.ch <- item:
	default:
		e.dropped.Add(1)
	}
}

// run 是导出 runner 主体：串行地取批 → POST → 失败退避重试；收到 stopCh 后把队列里
// 剩下的批次排空（每批仍受单请求 timeout 约束）再退出。
func (e *exporter) run() {
	defer close(e.done)
	for {
		select {
		case item := <-e.ch:
			e.export(item)
		case <-e.stopCh:
			// 排空：停止前已入队的批次尽力发完。stopCh 已关 → 退避重试会被立即打断，
			// 每批最多只剩一次 POST（受 timeout 约束），shutdown 因此有界。
			for {
				select {
				case item := <-e.ch:
					e.export(item)
				default:
					return
				}
			}
		}
	}
}

// export 发送一批数据：非 2xx 或网络错误按 500ms → 1s → 2s 指数退避重试，最多
// exportMaxRetries 次；最终仍失败 → dropped +1（绝不写 stdout/stderr、不上报错误内容）。
func (e *exporter) export(item exportItem) {
	for attempt := 0; ; attempt++ {
		if err := e.post(item); err == nil {
			return
		}
		if attempt >= exportMaxRetries {
			e.dropped.Add(1)
			return
		}
		timer := time.NewTimer(exportBackoffBase << attempt)
		select {
		case <-timer.C:
		case <-e.stopCh:
			// 停止信号：放弃剩余重试并计一次丢弃（否则 shutdown 无法在 ctx 内返回）。
			timer.Stop()
			e.dropped.Add(1)
			return
		}
	}
}

// post 做一次 OTLP/HTTP POST：Content-Type: application/json、可选 gzip、附加该信号的
// headers、每次请求独立 timeout ctx。响应体 drain + close（允许连接复用）。
func (e *exporter) post(item exportItem) error {
	url := e.tracesURL
	headers := e.tracesHeaders
	if item.kind == "metrics" {
		url = e.metricsURL
		headers = e.metricsHeaders
	}
	if url == "" {
		return errors.New("telemetry: export endpoint not configured")
	}
	body := item.payload
	if e.gzip {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		if _, err := zw.Write(item.payload); err != nil {
			return err
		}
		if err := zw.Close(); err != nil {
			return err
		}
		body = buf.Bytes()
	}
	ctx, cancel := context.WithTimeout(context.Background(), e.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if e.gzip {
		req.Header.Set("Content-Encoding", "gzip")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return err
	}
	// 响应体必须读完再关，否则连接无法复用；内容本身不关心，限长丢弃。
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("telemetry: export rejected with status %d", resp.StatusCode)
	}
	return nil
}

// shutdown 停止 runner：关 stopCh → 等 done（可被 ctx 打断）。幂等、nil-safe；
// 未 start 的 exporter 直接返回。返回值是 nil 或 ctx.Err()。
func (e *exporter) shutdown(ctx context.Context) error {
	if e == nil {
		return nil
	}
	e.stopOnce.Do(func() { close(e.stopCh) })
	if !e.started.Load() {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-e.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
