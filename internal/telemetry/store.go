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
	// queueCapacity is the bounded queue length: when full, drop + count, never block the caller.
	queueCapacity = 4096
	// flushBatchSize is the batch flush threshold: flush as soon as 256 records accumulate.
	flushBatchSize = 256
	// flushInterval is the periodic flush interval: flush every 500ms even below a batch.
	flushInterval = 500 * time.Millisecond
	// defaultRetentionDays is the jsonl retention in days (overridable by YAGENT_TELEMETRY_RETENTION_DAYS).
	defaultRetentionDays = 7
	// serviceName is the Resource service.name (appendix C.5: at least set service.name,
	// otherwise backends cannot tell which Agent the data came from). Every envelope line carries it.
	serviceName = "yagent"
	// metricKind* are the three values of the kind field in a metric line.
	metricKindCounter   = "counter"
	metricKindHistogram = "histogram"
	metricKindGauge     = "gauge"
	// metricTelemetryDropped is this package's own drop counter metric name (§9: drop and count when the queue is full).
	// It is not part of the GenAI semantic conventions, so the literal stays in this package.
	metricTelemetryDropped = "yagent.telemetry.dropped"
)

// record is one line of jsonl.
type record struct {
	TS      string      `json:"ts"`
	Service string      `json:"service,omitempty"`
	Type    string      `json:"type"` // "span" | "metric"
	Span    *spanJSON   `json:"span,omitempty"`
	Metric  *metricJSON `json:"metric,omitempty"`
	// Session is the session_id this span record belongs to (captured from ctx at Start via
	// telemetry.WithSessionID), used only in memory to route to <session_id>.jsonl.
	// json:"-" keeps the on-disk line shape unchanged: metric NDJSON lines gain no field, and old NDJSON
	// span lines still parse. Empty string = no session (falls back to a date-based file name).
	Session string `json:"-"`
}

// spanJSON is the serialized snapshot of a Span (field names fixed by design doc §5 / contract).
// Attrs/Events/Links are always non-nil: every field is present in every line (empty means {} / []).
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

// metricJSON is the payload of a metric line.
type metricJSON struct {
	Name   string            `json:"name"`
	Kind   string            `json:"kind"` // counter | histogram | gauge
	Value  float64           `json:"value"`
	Labels map[string]string `json:"labels"`
}

// store is a bounded queue plus batch flush implementation.
//
// Semantics when the queue is full are **opposite** to memory/rollout_writer.go: rollout is part of recovery semantics,
// so it blocks the producer and never drops; telemetry is side-channel observation, and dropping at worst loses one
// diagnostic line — it must never stall the main loop — so enqueue uses a non-blocking select, drops and counts when full
// (yagent.telemetry.dropped), and the caller always returns immediately.
type store struct {
	dir string
	ch  chan record

	closed  atomic.Bool
	started atomic.Bool
	// dropped is the number of records dropped on a full queue (read by Dropped()).
	dropped atomic.Int64
	// writeErr is the number of failed writes (counted only: no stdout/stderr, no retry, no effect on the caller).
	writeErr atomic.Int64

	stopCh   chan struct{}
	done     chan struct{}
	stopOnce sync.Once

	// The fields below are touched only by the writer goroutine (single-threaded, no lock needed).
	//
	// Two kinds of files are written (design doc §9):
	//   - spans go to <key>.jsonl — a single-file OTLP JSON envelope (agx only accepts this shape), atomically
	//      rewritten on every flush; key is the sanitized session_id, falling back to the local date with no session.
	//   - metrics go to <date>.metrics.jsonl — NDJSON append, line shape identical to before the refactor.
	//      metricFile is the append handle for the latter (switches file across days).
	metricFile *os.File
	metricDate string
	// spanFiles accumulates, per key, every span already written (OTLP shape). key = the sanitized session_id,
	// or the local date with no session (see traceFileKey). The envelope is rewritten whole, so we must remember
	// what was written before — see the first merge in loadExistingSpans (no spans lost on session restart/resume).
	spanFiles map[string][]otlpSpan
	// spanLoaded records which keys have already done the first "read back the existing file and merge" step.
	spanLoaded map[string]bool
	// exp is the OTLP/HTTP remote exporter; nil = no export (local / off / otlp without an endpoint).
	// flush only puts **encoded bytes** into its bounded queue non-blockingly — the writer goroutine never does network I/O.
	exp *exporter
	// droppedReported is the drop count already emitted as a metric (to avoid double reporting).
	droppedReported int64
	// exportDroppedReported is the **export** drop count already emitted as a metric.
	exportDroppedReported int64
}

// newStore creates a store but does **not start** the writer goroutine (start does that explicitly,
// so a test can build a "never writes to disk" store and deterministically verify the full-queue semantics).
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

// start starts the background writer goroutine (each store may be started only once).
//
// The goroutine is started in the supervise root (bare `go` is banned repo-wide, guarded by scripts/check_no_bare_go.sh):
// this runner is process-level background work and must have a name, a recover, and someone able to wait for it.
// **Lifetime semantics unchanged**: stopCh/Shutdown still decide — the root ctx is Background and never cancelled
// (this package creates no cancellation, see the internal/supervise convention), so fn receives ctx only for domain
// membership, not for exit decisions; done is still closed by run's defer and Shutdown still waits for it.
func (s *store) start() {
	if s == nil || s.started.Swap(true) {
		return
	}
	supervise.Root().Go("telemetry/store-flush", func(context.Context) { s.run() })
	if s.exp != nil {
		s.exp.start()
	}
}

// enqueue is a non-blocking enqueue: full queue → drop + count, never block the caller.
// After Shutdown → silently dropped (a no-op, never panics: ch is never closed).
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

// run is the writer goroutine body: batch accumulation plus timed flush; on stopCh it drains the queue then exits.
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
			// Drain: flush every record that was enqueued before shutdown.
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

// flush routes a batch of records to their files: spans by key (the sanitized session_id, or the local date
// without one) into <key>.jsonl (OTLP envelope, rewritten whole), metrics into <date>.metrics.jsonl
// (NDJSON append). Write failures are only counted (writeErr): telemetry failure must not affect the caller, and never writes to stdout/stderr.
func (s *store) flush(batch []record) {
	// The dropped count accumulated in this interval is written out as an extra counter so it is not swallowed by the drop itself.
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
	// Export drops (exporter.dropped) are compensated the same way as a counter (export_dropped): this
	// metric also goes through the report path, and a further failure only adds one more increment to the next batch, no self-amplification.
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

	// date is the metric file's date and the fallback key for a session-less span: the same convention as
	// ~/.yagent/logs/app-<date>.log (the local date of time.Now().Format("2006-01-02")).
	date := time.Now().Format("2006-01-02")
	if s.spanFiles == nil {
		s.spanFiles = make(map[string][]otlpSpan)
	}
	if s.spanLoaded == nil {
		s.spanLoaded = make(map[string]bool)
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	// touched are the keys that really got spans in this batch (collected first and sorted before writing: stable output,
	//   less meaningless churn in disk diffs). Multiple spans for one key in a batch are merged into a single whole rewrite.
	var touched []string
	seen := make(map[string]bool)
	// newSpans / newMetrics hold only what was **added in this batch** (for remote reporting): the envelope is rewritten
	//   whole, and earlier spans were already reported, so spanFiles must never be POSTed again in full.
	var newSpans []otlpSpan
	var newMetrics []metricSample
	for i := range batch {
		rec := &batch[i]
		if rec.Span != nil {
			key := traceFileKey(rec.Session, date)
			if !s.spanLoaded[key] {
				// First write for this key: read back the existing file for the same key and merge — the envelope is rewritten
				//   whole, so without reading first, earlier spans (including from a previous process) would be overwritten; on the
				//   upgrade day old NDJSON is also migrated into the envelope's spans here (see loadExistingSpans).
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
	// A metrics-only flush does **not** rewrite any envelope: the envelope accumulates a key's spans and a whole rewrite
	//   costs O(spans in this file), so the 500ms timer must not redo it. A key's file is rewritten only when this batch
	//   really added spans to that key (one <key>.jsonl per key).
	sort.Strings(touched)
	for _, key := range touched {
		s.writeEnvelope(key)
	}
	// Remote reporting (only with mode=otlp and an endpoint available, s.exp != nil): encoding is pure CPU, microseconds,
	//   and delivery is a non-blocking enqueue — all network I/O lives in the exporter's own runner goroutine.
	//   The new spans of every key in this batch are merged into one request (spans carry traceId/spanId, unrelated to
	//   the file key grouping); this batch's metrics go in another request. Encoding failures are only counted (export_dropped).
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

// loadExistingSpans reads back an existing <key>.jsonl before the first write for that key (the envelope is rewritten
// whole, so not reading first would overwrite earlier spans):
//
//	valid OTLP envelope → take its spans and keep merging (a process restart loses nothing from the previous one);
//	old NDJSON        → migrate type:"span" lines into OTLP spans (no data lost on the upgrade day);
//	missing/unparsable → empty (the following atomic rewrite overwrites the bad file).
//
// Lines that fail to parse in old NDJSON are skipped one by one (one bad line must not eat the other spans).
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

// writeEnvelope atomically rewrites all spans of one key into a single-file OTLP JSON envelope (<key>.jsonl:
// key is the sanitized session_id, or the local date with no session).
//
// The atomic write uses the repo's only implementation, util.AtomicWrite (temp file in the same dir then rename: a reader
// sees either the old whole file or the new whole file, never half a JSON; ratchet scripts/check_no_inline_atomic_write.sh).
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

// appendMetrics appends metric lines to today's <date>.metrics.jsonl (NDJSON, same line shape).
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

// metricsFileFor returns today's metric append handle (switches file automatically across days).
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

// shutdown stops the writer goroutine: drain the queue, flush all buffers, close files; then stop the remote
// exporter (drains already-queued batches under the same ctx). Idempotent; a store that never started a writer
// (test use) is simply marked closed and returns.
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
	// Stop the exporter only after the writer stopped (local writes done): it only drains the queue, no new encoding.
	if s.exp != nil {
		if eerr := s.exp.shutdown(ctx); eerr != nil && err == nil {
			err = eerr
		}
	}
	return err
}

// cleanOldFiles is the retention sweep at startup: by **file mtime** it deletes .jsonl files older than
// "today - retentionDays" (span envelopes, named by session_id or the date fallback) and .metrics.jsonl (metric NDJSON) —
// both hold the same day's telemetry and must go together (design doc §9: rotation is required, or in a few months
// the disk fills up). Every error is ignored — a failed sweep affects neither telemetry writes nor the caller.
//
// Why mtime and not a date in the file name: trace files are named by session_id (<session_id>.jsonl) and
// the name carries no date; mtime holds for both naming schemes (while a session file is being written its mtime
// keeps refreshing, so it is not cleaned by mistake).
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

// nowTS is the ts field of each line (RFC3339Nano, with the local timezone offset).
func nowTS() string { return time.Now().Format(time.RFC3339Nano) }

// Shutdown flushes all buffers and stops the background goroutine (tests call it before reading the files).
//
// Idempotent; after Shutdown, Start/AddCounter/RecordHistogram/SetGauge neither panic nor block —
// Start returns (ctx, nil), the meter degrades to a no-op (the store's closed flag blocks enqueueing).
// Call Init again to turn telemetry back on.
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

// Dropped returns how many telemetry records this store dropped on a full queue (atomic counter).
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

// activeStore returns the store currently in effect; off mode / already Shutdown / not assembled → nil.
// The first call triggers lazy initialization (reads env, starts the background goroutine).
func activeStore() *store {
	st := currentState()
	if st == nil || st.store == nil || st.store.closed.Load() {
		return nil
	}
	return st.store
}
