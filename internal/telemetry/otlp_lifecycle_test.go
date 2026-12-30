package telemetry

// otlp_lifecycle_test.go — M4 生命周期（docs/otel-remote-export-design.md §7.5 / §9）：
// 有界 shutdown、幂等、满队列 drop、重试与重试耗尽。夹具在 otlp_export_test.go。

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestExporterShutdownIsBoundedWhenCollectorHangs：collector 挂住不响应时，shutdown 必须被
// 单请求 timeout 截断（§9 M4：退出不得超过 5s、进程不悬挂）。被打断的批次计一次丢弃。
func TestExporterShutdownIsBoundedWhenCollectorHangs(t *testing.T) {
	release := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 挂住不响应，直到客户端放弃（r.Context() 被取消）或用例收尾放行。
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() {
		once.Do(func() { close(release) })
		srv.Close()
	})

	exp := newExporter(otlpConfig{tracesURL: srv.URL + "/v1/traces", timeout: 150 * time.Millisecond})
	exp.start()
	exp.enqueue(exportItem{kind: "traces", payload: []byte(`{"resourceSpans":[]}`)})

	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	began := time.Now()
	err := exp.shutdown(ctx)
	elapsed := time.Since(began)
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown 返回了非预期错误: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Errorf("shutdown 用了 %v —— 阻塞的 collector 必须被单请求 timeout 截断", elapsed)
	}
	if exp.dropped.Load() == 0 {
		t.Error("被 timeout/stopCh 打断的批次应计入 export_dropped")
	}
}

// TestExporterShutdownIsIdempotent：Shutdown 只调一次、重复调用不 panic 也不阻塞；
// 未 start 的 exporter 与 nil receiver 同样是 no-op（§附录 A 生命周期规范）。
func TestExporterShutdownIsIdempotent(t *testing.T) {
	rc := newExportRecorder()
	srv := httptest.NewServer(rc)
	t.Cleanup(srv.Close)

	exp := newExporter(otlpConfig{tracesURL: srv.URL + "/v1/traces", timeout: 2 * time.Second})
	exp.start()
	exp.enqueue(exportItem{kind: "traces", payload: []byte(`{"resourceSpans":[]}`)})

	for i := 0; i < 3; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := exp.shutdown(ctx)
		cancel()
		if err != nil {
			t.Fatalf("第 %d 次 shutdown: %v", i+1, err)
		}
	}
	if err := newExporter(otlpConfig{tracesURL: srv.URL}).shutdown(context.Background()); err != nil {
		t.Errorf("未 start 的 exporter shutdown = %v, want nil", err)
	}
	var nilExp *exporter
	if err := nilExp.shutdown(context.Background()); err != nil {
		t.Errorf("nil exporter shutdown = %v, want nil", err)
	}
}

// TestExporterEnqueueDropsWhenQueueFull：队列（exportQueueBatches 批）灌满后多余批次被丢弃
// 并计数，且 enqueue 永不阻塞调用方（§7.2：否则 collector 故障会拖住本地落盘）。
func TestExporterEnqueueDropsWhenQueueFull(t *testing.T) {
	// 不 start runner：等价于 exporter 卡死，队列只进不出。
	exp := newExporter(otlpConfig{tracesURL: "http://127.0.0.1:9/v1/traces"})
	payload := []byte(`{"resourceSpans":[]}`)

	began := time.Now()
	for i := 0; i < exportQueueBatches+4; i++ {
		exp.enqueue(exportItem{kind: "traces", payload: payload, n: 1})
	}
	if elapsed := time.Since(began); elapsed > time.Second {
		t.Errorf("enqueue 用了 %v —— 投递必须是非阻塞 select", elapsed)
	}
	if got := exp.dropped.Load(); got != 4 {
		t.Errorf("dropped = %d, want 4（容量 %d 之外的 4 批）", got, exportQueueBatches)
	}
}

// TestExporterRetriesAfterServerError：首批 500、第二批 200 → 退避后重试成功，dropped 不增长
// （§7.2：首次 + 最多 exportMaxRetries 次重试）。
func TestExporterRetriesAfterServerError(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	exp := newExporter(otlpConfig{tracesURL: srv.URL + "/v1/traces", timeout: 2 * time.Second})
	exp.start()
	exp.enqueue(exportItem{kind: "traces", payload: []byte(`{"resourceSpans":[]}`)})

	deadline := time.Now().Add(5 * time.Second)
	for hits.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if hits.Load() < 2 {
		t.Fatalf("服务端只收到 %d 次请求，want ≥2（首次 500 后应重试）", hits.Load())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := exp.shutdown(ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if got := exp.dropped.Load(); got != 0 {
		t.Errorf("重试成功后 dropped = %d, want 0", got)
	}
}

// TestExporterGivesUpAfterMaxRetries：服务端一直 500 → 首次 + exportMaxRetries 次重试后
// 放弃，只计一次丢弃。退避 500ms→1s→2s 是包内常量（exportBackoffBase），所以这是本包最慢
// 的一个用例（约 3.5s）。
func TestExporterGivesUpAfterMaxRetries(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	exp := newExporter(otlpConfig{tracesURL: srv.URL + "/v1/traces", timeout: 2 * time.Second})
	exp.start()
	exp.enqueue(exportItem{kind: "traces", payload: []byte(`{"resourceSpans":[]}`)})

	deadline := time.Now().Add(8 * time.Second)
	for exp.dropped.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := exp.shutdown(ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if got := exp.dropped.Load(); got != 1 {
		t.Errorf("dropped = %d, want 1（重试耗尽后只计一次丢弃）", got)
	}
	if got, want := hits.Load(), int64(1+exportMaxRetries); got != want {
		t.Errorf("服务端收到 %d 次请求，want %d（首次 + %d 次重试）", got, want, exportMaxRetries)
	}
}
