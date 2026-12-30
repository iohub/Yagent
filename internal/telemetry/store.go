package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"yagent/internal/supervise"
	"yagent/internal/util"
)

const (
	// queueCapacity 是有界队列长度：满了就丢弃 + 计数，绝不阻塞调用方。
	queueCapacity = 4096
	// flushBatchSize 是批量落盘的阈值：攒够 256 条立刻 flush。
	flushBatchSize = 256
	// flushInterval 是定时落盘间隔：不足一批也每 500ms 刷一次。
	flushInterval = 500 * time.Millisecond
	// defaultRetentionDays 是 jsonl 保留天数（YAGENT_TELEMETRY_RETENTION_DAYS 可覆盖）。
	defaultRetentionDays = 7
	// serviceName 是 Resource 的 service.name（附录 C.5：至少设 service.name，
	// 否则后端分不清数据来自哪个 Agent）。每行 envelope 都带它。
	serviceName = "yagent"
	// metricKind* 是 metric 行里 kind 字段的三个取值。
	metricKindCounter   = "counter"
	metricKindHistogram = "histogram"
	metricKindGauge     = "gauge"
	// metricTelemetryDropped 是本包自己的丢弃计数指标名（§9：队列满时丢弃并计数）。
	// 它不属于 GenAI 语义约定，字面量留在本包即可。
	metricTelemetryDropped = "yagent.telemetry.dropped"
)

// record 是 jsonl 里的一行。
type record struct {
	TS      string      `json:"ts"`
	Service string      `json:"service,omitempty"`
	Type    string      `json:"type"` // "span" | "metric"
	Span    *spanJSON   `json:"span,omitempty"`
	Metric  *metricJSON `json:"metric,omitempty"`
	// Session 是这条 span 记录所属的 session_id（Start 时从 ctx 上抓的
	// telemetry.WithSessionID），只用于内存里分派到 <session_id>.jsonl。
	// json:"-" 保证落盘行形状不变：metric NDJSON 行不会多出字段，旧 NDJSON 的
	// span 行也照旧解析。空串 = 无 session（落盘回退为按日期命名）。
	Session string `json:"-"`
}

// spanJSON 是 Span 的序列化快照（字段名按设计文档 §5 / 契约固定）。
// Attrs/Events/Links 永远非 nil：保证每行字段齐全（空即 {} / []）。
type spanJSON struct {
	TraceID    string         `json:"trace_id"`
	SpanID     string         `json:"span_id"`
	ParentID   string         `json:"parent_id"`
	Name       string         `json:"name"`
	Kind       string         `json:"kind"`
	Start      string         `json:"start"`
	End        string         `json:"end"`
	DurationMS float64        `json:"duration_ms"`
	Status     string         `json:"status"`
	ErrorType  string         `json:"error_type"`
	Attrs      map[string]any `json:"attrs"`
	Events     []eventJSON    `json:"events"`
	Links      []linkJSON     `json:"links"`
}

type eventJSON struct {
	Name  string         `json:"name"`
	Time  string         `json:"time"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

type linkJSON struct {
	TraceID string `json:"trace_id"`
	SpanID  string `json:"span_id"`
}

// metricJSON 是指标行的载荷。
type metricJSON struct {
	Name   string            `json:"name"`
	Kind   string            `json:"kind"` // counter | histogram | gauge
	Value  float64           `json:"value"`
	Labels map[string]string `json:"labels"`
}

// store 是有界队列 + 批量落盘的实现。
//
// 队列满时的语义与 memory/rollout_writer.go **相反**：rollout 是恢复语义的一部分，
// 满了阻塞生产者、绝不丢记录；遥测是旁路观测，丢了最多是少一行诊断，绝不能因此把主循环
// 拖住 —— 所以这里的 enqueue 用非阻塞 select，满则丢弃并计数（yagent.telemetry.dropped），
// 调用方永远立即返回。
type store struct {
	dir string
	ch  chan record

	closed  atomic.Bool
	started atomic.Bool
	// dropped 是队列满丢弃的条数（Dropped() 读它）。
	dropped atomic.Int64
	// writeErr 是落盘失败次数（只计数，不写 stdout/stderr、不重试、不影响业务）。
	writeErr atomic.Int64

	stopCh   chan struct{}
	done     chan struct{}
	stopOnce sync.Once

	// 以下字段只在 writer goroutine 里访问（单线程，无需锁）。
	//
	// 落盘分两类文件（设计文档 §9）：
	//   - span 走 <key>.jsonl —— 单文件 OTLP JSON 信封（agx 只认这个形状），每次 flush
	//     原子重写；key 是净化后的 session_id，无 session 时回退为本地日期。
	//   - 指标走 <date>.metrics.jsonl —— NDJSON 追加，行形状与改造前完全一致。
	//     metricFile 是后者的追加句柄（跨天换文件）。
	metricFile *os.File
	metricDate string
	// spanFiles 按 key 累积已落盘的全部 span（OTLP 形状）。key = 净化后的 session_id，
	// 无 session 时是本地日期（见 traceFileKey）。信封整份重写，所以必须自己记住此前
	// 落了什么 —— 见 loadExistingSpans 的首次合并（同一 session 重启/恢复不丢 span）。
	spanFiles map[string][]otlpSpan
	// spanLoaded 记录哪些 key 已经做过首次「读回磁盘既有文件再合并」。
	spanLoaded map[string]bool
	// exp 是 OTLP/HTTP 远程导出器；nil = 不导出（local / off / otlp 无 endpoint）。
	// flush 只把**已编码字节**非阻塞投进它的有界队列 —— writer goroutine 永不做网络 I/O。
	exp *exporter
	// droppedReported 是已经作为 metric 写出过的丢弃计数（避免重复上报）。
	droppedReported int64
	// exportDroppedReported 是已经作为 metric 写出过的**导出**丢弃计数。
	exportDroppedReported int64
}

// newStore 创建 store，但**不启动** writer goroutine（由 start 显式启动，
// 这样测试可以构造一个「永不落盘」的 store 来确定性验证队列满语义）。
func newStore(dir string) *store {
	return &store{
		dir:        dir,
		ch:         make(chan record, queueCapacity),
		stopCh:     make(chan struct{}),
		done:       make(chan struct{}),
		spanFiles:  make(map[string][]otlpSpan),
		spanLoaded: make(map[string]bool),
	}
}

// start 启动后台 writer goroutine（每个 store 只能 start 一次）。
//
// 起 goroutine 走 supervise 根域（全仓硬禁裸 `go`，守卫是 scripts/check_no_bare_go.sh）：
// 这条 runner 是进程级后台工作，必须有名字、有 recover、退出时有人能等它。
// **生命周期语义不变**：仍然是 stopCh/Shutdown 说话 —— 根域 ctx 是 Background 且永不取消
// （本包不制造取消，见 internal/supervise 的约定），所以 fn 拿到 ctx 只是为了归属该域，
// 不参与退出判决；done 仍由 run 的 defer 关闭，Shutdown 仍等它。
func (s *store) start() {
	if s == nil || s.started.Swap(true) {
		return
	}
	supervise.Root().Go("telemetry/store-flush", func(context.Context) { s.run() })
	if s.exp != nil {
		s.exp.start()
	}
}

// enqueue 非阻塞入队：队列满 → 丢弃 + 计数，绝不阻塞调用方。
// Shutdown 之后 → 静默丢弃（退化为 no-op，绝不 panic：ch 从不 close）。
func (s *store) enqueue(rec record) {
	if s == nil || s.closed.Load() {
		return
	}
	select {
	case s.ch <- rec:
	default:
		s.dropped.Add(1)
	}
}

// run 是 writer goroutine 主体：攒批 + 定时 flush；收到 stopCh 后把队列里剩下的灌完再退出。
func (s *store) run() {
	defer close(s.done)
	defer s.closeOpenFiles()

	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()

	buf := make([]record, 0, flushBatchSize)
	flush := func() {
		if len(buf) == 0 {
			return
		}
		s.flush(buf)
		buf = buf[:0]
	}

	for {
		select {
		case rec := <-s.ch:
			buf = append(buf, rec)
			if len(buf) >= flushBatchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-s.stopCh:
			// 排空：把 shutdown 之前已经入队的记录全部 flush。
			for {
				select {
				case rec := <-s.ch:
					buf = append(buf, rec)
					if len(buf) >= flushBatchSize {
						flush()
					}
				default:
					flush()
					return
				}
			}
		}
	}
}

// flush 把一批记录分派到各自的落盘文件：span 按 key（净化后的 session_id，无 session 时
// 回退本地日期）分别进 <key>.jsonl（OTLP 信封，整份重写），metric 进 <date>.metrics.jsonl
// （NDJSON 追加）。落盘失败只计数（writeErr）：遥测失败不能影响业务，也绝不写 stdout/stderr。
func (s *store) flush(batch []record) {
	// 把这段时间累计的丢弃数作为一条 counter 附带写出，避免它被「丢弃」本身吃掉。
	if d := s.dropped.Load(); d > s.droppedReported {
		batch = append(batch, record{
			TS: nowTS(), Service: serviceName, Type: "metric",
			Metric: &metricJSON{
				Name: metricTelemetryDropped, Kind: metricKindCounter,
				Value: float64(d - s.droppedReported), Labels: map[string]string{},
			},
		})
		s.droppedReported = d
	}
	// 导出丢弃（exporter.dropped）同样作为 counter 补偿写出（export_dropped）：这条
	// metric 自己也走上报路径，但它再失败只会在下一批多一条增量，不会自激。
	if s.exp != nil {
		if d := s.exp.dropped.Load(); d > s.exportDroppedReported {
			batch = append(batch, record{
				TS: nowTS(), Service: serviceName, Type: "metric",
				Metric: &metricJSON{
					Name: exportDroppedMetric, Kind: metricKindCounter,
					Value: float64(d - s.exportDroppedReported), Labels: map[string]string{},
				},
			})
			s.exportDroppedReported = d
		}
	}

	// date 是 metric 文件的日期，也是无 session 的 span 的回退 key：口径与
	// ~/.yagent/logs/app-<date>.log 一致（time.Now().Format("2006-01-02") 的本地日期）。
	date := time.Now().Format("2006-01-02")
	if s.spanFiles == nil {
		s.spanFiles = make(map[string][]otlpSpan)
	}
	if s.spanLoaded == nil {
		s.spanLoaded = make(map[string]bool)
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	// touched 是本批真含 span 的 key（先收集、落盘前排序：输出稳定，磁盘 diff 无意义抖动
	// 更少）。同一个 key 同一批里的多条 span 合并进一次整份重写。
	var touched []string
	seen := make(map[string]bool)
	// newSpans / newMetrics 只收**本批新增**（远程上报用）：信封是整份重写，历史 span
	// 早先已上报过，绝不能再把整份 spanFiles POST 一遍。
	var newSpans []otlpSpan
	var newMetrics []metricSample
	for i := range batch {
		rec := &batch[i]
		if rec.Span != nil {
			key := traceFileKey(rec.Session, date)
			if !s.spanLoaded[key] {
				// 该 key 首次落盘：先把磁盘上已有的同 key 文件读回来合并 —— 信封是整份
				// 重写的，不先读回来就会把早先（含上一个进程）落的 span 覆盖掉；升级当天的
				// 旧 NDJSON 也在这一步被迁移成信封里的 span（见 loadExistingSpans）。
				s.spanLoaded[key] = true
				s.spanFiles[key] = loadExistingSpans(filepath.Join(s.dir, key+traceSuffix))
			}
			before := len(s.spanFiles[key])
			s.spanFiles[key] = append(s.spanFiles[key], spanToOTLP(rec.Span))
			if s.exp != nil {
				newSpans = append(newSpans, s.spanFiles[key][before:]...)
			}
			if !seen[key] {
				seen[key] = true
				touched = append(touched, key)
			}
			continue
		}
		if rec.Metric == nil {
			continue
		}
		if s.exp != nil {
			newMetrics = append(newMetrics, metricSample{ts: metricSampleTS(*rec), m: *rec.Metric})
		}
		if err := enc.Encode(rec); err != nil {
			s.writeErr.Add(1)
		}
	}
	if buf.Len() > 0 {
		s.appendMetrics(date, buf.Bytes())
	}
	// 只有 metric 的 flush **不**重写任何信封：信封是该 key 的 span 累积，整份重写是
	// O(该文件 span 数) 的代价，不能拿 500ms 一次的定时 flush 去重刷它。本批真给某个
	// key 添了 span 才重写那个 key 的文件（每个 key 一个 <key>.jsonl）。
	sort.Strings(touched)
	for _, key := range touched {
		s.writeEnvelope(key)
	}
	// 远程上报（仅 mode=otlp 且 endpoint 可用时 s.exp != nil）：编码是纯 CPU、微秒级，
	// 投递是非阻塞入队 —— 网络 I/O 全在 exporter 自己的 runner goroutine 里。
	// 本批所有 key 的新增 span 合并成一次请求（span 自带 traceId/spanId，与文件 key
	// 分组无关）；本批 metric 另成一次请求。编码失败只计数（export_dropped）。
	if s.exp != nil {
		if len(newSpans) > 0 {
			if payload, err := encodeEnvelope(newSpans); err == nil {
				s.exp.enqueue(exportItem{kind: "traces", payload: payload, n: len(newSpans)})
			} else {
				s.exp.dropped.Add(1)
			}
		}
		if len(newMetrics) > 0 {
			if payload, err := encodeMetricsEnvelope(newMetrics); err == nil {
				s.exp.enqueue(exportItem{kind: "metrics", payload: payload, n: len(newMetrics)})
			} else {
				s.exp.dropped.Add(1)
			}
		}
	}
}

// loadExistingSpans 在某个 key 首次写之前把已存在的 <key>.jsonl 读回来（信封是整份重写
// 的，不先读回来就会把早先落的 span 覆盖掉）：
//
//	有效 OTLP 信封 → 取出其中的 span 继续合并（进程重启不丢上一个进程落的 span）；
//	旧 NDJSON     → 把 type:"span" 的行迁移成 OTLP span（升级后当天的旧数据不丢）；
//	不存在/不可解析 → 空（随后那次原子重写把坏文件覆盖掉）。
//
// 旧 NDJSON 里解析失败的行逐行跳过（一条坏行不该吃掉其余 span）。
func loadExistingSpans(path string) []otlpSpan {
	data, err := os.ReadFile(path)
	if err != nil || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if bytes.Contains(data, []byte(`"resourceSpans"`)) {
		var env otlpEnvelope
		if err := json.Unmarshal(data, &env); err != nil {
			return nil
		}
		out := make([]otlpSpan, 0, len(env.ResourceSpans))
		for _, rs := range env.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				out = append(out, ss.Spans...)
			}
		}
		return out
	}
	var out []otlpSpan
	for _, line := range bytes.Split(data, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var rec record
		if err := json.Unmarshal(line, &rec); err != nil {
			continue
		}
		if rec.Span != nil {
			out = append(out, spanToOTLP(rec.Span))
		}
	}
	return out
}

// writeEnvelope 把某个 key 的全部 span 原子重写成单文件 OTLP JSON 信封（<key>.jsonl：
// key 是净化后的 session_id，无 session 时是本地日期）。
//
// 原子写走全仓唯一实现 util.AtomicWrite（写同目录临时文件再 rename：读者要么看到旧整份、
// 要么看到新整份，不会读到半份 JSON；棘轮 scripts/check_no_inline_atomic_write.sh）。
func (s *store) writeEnvelope(key string) {
	data, err := encodeEnvelope(s.spanFiles[key])
	if err != nil {
		s.writeErr.Add(1)
		return
	}
	data = append(data, '\n')
	if err := util.AtomicWrite(filepath.Join(s.dir, key+traceSuffix), data, util.AtomicWriteOptions{
		DirPerm:  0o755,
		FilePerm: 0o644,
		Label:    "telemetry: trace envelope",
	}); err != nil {
		s.writeErr.Add(1)
	}
}

// appendMetrics 把 metric 行追加进当天 <date>.metrics.jsonl（NDJSON，行形状不变）。
func (s *store) appendMetrics(date string, data []byte) {
	f, err := s.metricsFileFor(date)
	if err != nil {
		s.writeErr.Add(1)
		return
	}
	if _, err := f.Write(data); err != nil {
		s.writeErr.Add(1)
	}
}

// metricsFileFor 返回当天的 metric 追加句柄（跨天自动换文件）。
func (s *store) metricsFileFor(date string) (*os.File, error) {
	if s.metricFile != nil && s.metricDate == date {
		return s.metricFile, nil
	}
	if s.metricFile != nil {
		_ = s.metricFile.Close()
		s.metricFile = nil
		s.metricDate = ""
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(s.dir, date+metricsSuffix), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	s.metricFile = f
	s.metricDate = date
	return f, nil
}

func (s *store) closeOpenFiles() {
	if s.metricFile != nil {
		_ = s.metricFile.Close()
		s.metricFile = nil
	}
}

// shutdown 停止 writer goroutine：排空队列、flush 全部缓冲、关文件；随后停掉远程
// exporter（排空已入队批次，受同一个 ctx 约束）。幂等；不启动过 writer 的 store
// （测试用）直接标记关闭返回。
func (s *store) shutdown(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.stopOnce.Do(func() {
		s.closed.Store(true)
		close(s.stopCh)
	})
	if ctx == nil {
		ctx = context.Background()
	}
	var err error
	if s.started.Load() {
		select {
		case <-s.done:
		case <-ctx.Done():
			err = ctx.Err()
		}
	}
	// writer 已停（本地落盘完成）后再停 exporter：它只排空队列、不做新编码。
	if s.exp != nil {
		if eerr := s.exp.shutdown(ctx); eerr != nil && err == nil {
			err = eerr
		}
	}
	return err
}

// cleanOldFiles 是启动时的保留期清扫：按**文件 mtime** 删掉目录里早于「今天 - retentionDays」
// 的 .jsonl（span 信封，文件名是 session_id 或回退的日期）与 .metrics.jsonl（指标 NDJSON）——
// 两种文件同属一天的遥测，必须一起清（设计文档 §9：轮转是必须的，不加保留期会在几个月内
// 吃满磁盘）。任何错误都忽略 —— 清扫失败不影响遥测写入，更不影响业务。
//
// 为什么按 mtime 而不是文件名里的日期：trace 文件按 session_id 命名（<session_id>.jsonl），
// 名字里没有日期可解；mtime 对两种命名都成立（session 文件只要还在写，mtime 就不断刷新，
// 不会被误清）。
func cleanOldFiles(dir string, retentionDays int) {
	if retentionDays <= 0 {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	now := time.Now()
	cutoff := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, -retentionDays)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, metricsSuffix) && !strings.HasSuffix(name, traceSuffix) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

// nowTS 是每行的 ts 字段（RFC3339Nano，带本地时区偏移）。
func nowTS() string { return time.Now().Format(time.RFC3339Nano) }

// Shutdown 把缓冲全部 flush 并停掉后台 goroutine（测试读完文件前调用它）。
//
// 幂等；Shutdown 之后再调 Start/AddCounter/RecordHistogram/SetGauge 不会 panic 也不会阻塞 ——
// Start 返回 (ctx, nil)，meter 退化为 no-op（store 的 closed 标志挡住入队）。
// 需要重新开启遥测时再调一次 Init。
func Shutdown(ctx context.Context) (err error) {
	defer func() {
		if recover() != nil {
			err = nil
		}
	}()
	st := global.Load()
	if st == nil || st.store == nil {
		return nil
	}
	return st.store.shutdown(ctx)
}

// Dropped 返回当前 store 因队列满而丢弃的遥测条数（原子计数）。
func Dropped() (n int64) {
	defer func() {
		if recover() != nil {
			n = 0
		}
	}()
	if st := global.Load(); st != nil && st.store != nil {
		return st.store.dropped.Load()
	}
	return 0
}

// activeStore 返回当前生效的 store；off 模式 / 已 Shutdown / 未装配 → nil。
// 首次调用会触发惰性初始化（读 env、起后台 goroutine）。
func activeStore() *store {
	st := currentState()
	if st == nil || st.store == nil || st.store.closed.Load() {
		return nil
	}
	return st.store
}
