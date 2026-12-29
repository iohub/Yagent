package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"yagent/internal/supervise"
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
	file            *os.File
	fileDate        string
	droppedReported int64
}

// newStore 创建 store，但**不启动** writer goroutine（由 start 显式启动，
// 这样测试可以构造一个「永不落盘」的 store 来确定性验证队列满语义）。
func newStore(dir string) *store {
	return &store{
		dir:    dir,
		ch:     make(chan record, queueCapacity),
		stopCh: make(chan struct{}),
		done:   make(chan struct{}),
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
	defer s.closeFile()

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

// flush 把一批记录写进当天的 jsonl 文件。
// 落盘失败只计数（writeErr）：遥测失败不能影响业务，也绝不写 stdout/stderr。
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

	f, err := s.openForToday()
	if err != nil {
		s.writeErr.Add(1)
		return
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for i := range batch {
		if err := enc.Encode(&batch[i]); err != nil {
			s.writeErr.Add(1)
			continue
		}
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		s.writeErr.Add(1)
	}
}

// openForToday 返回当天的 jsonl 文件句柄（日期口径与 ~/.yagent/logs/app-<date>.log 一致：
// time.Now().Format("2006-01-02") 的本地日期）。跨天时自动换文件。
func (s *store) openForToday() (*os.File, error) {
	date := time.Now().Format("2006-01-02")
	if s.file != nil && s.fileDate == date {
		return s.file, nil
	}
	if s.file != nil {
		_ = s.file.Close()
		s.file = nil
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(s.dir, date+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	s.file = f
	s.fileDate = date
	return f, nil
}

func (s *store) closeFile() {
	if s.file != nil {
		_ = s.file.Close()
		s.file = nil
	}
}

// shutdown 停止 writer goroutine：排空队列、flush 全部缓冲、关文件。
// 幂等；不启动过 writer 的 store（测试用）直接标记关闭返回。
func (s *store) shutdown(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.stopOnce.Do(func() {
		s.closed.Store(true)
		close(s.stopCh)
	})
	if !s.started.Load() {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// cleanOldFiles 是启动时的保留期清扫：删掉目录里日期早于「今天 - retentionDays」的
// <YYYY-MM-DD>.jsonl（设计文档 §9：轮转是必须的，不加保留期会在几个月内吃满磁盘）。
// 任何错误都忽略 —— 清扫失败不影响遥测写入，更不影响业务。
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
		if !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		dateStr := strings.TrimSuffix(name, ".jsonl")
		d, err := time.ParseInLocation("2006-01-02", dateStr, now.Location())
		if err != nil {
			continue
		}
		if d.Before(cutoff) {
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
