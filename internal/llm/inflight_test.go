package llm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"yagent/internal/config"
)

//

const overlapWindow = 150 * time.Millisecond

type overlapTracker struct {
	mu       sync.Mutex
	cur      int
	peak     int
	peer     chan struct{}
	peerSeen bool
}

func (p *overlapTracker) enter() {
	p.mu.Lock()
	p.cur++
	if p.cur > p.peak {
		p.peak = p.cur
	}
	if p.cur >= 2 && !p.peerSeen {
		p.peerSeen = true
		close(p.peer)
	}
	p.mu.Unlock()
}

func (p *overlapTracker) leave() {
	p.mu.Lock()
	p.cur--
	p.mu.Unlock()
}

func (p *overlapTracker) maxInFlight() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.peak
}

func newOverlapServer(t *testing.T) (*httptest.Server, *overlapTracker) {
	t.Helper()
	tr := &overlapTracker{peer: make(chan struct{})}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		body := okCompletion
		if strings.HasSuffix(r.URL.Path, "/messages") {
			body = okAnthropic
		}
		tr.enter()
		defer tr.leave()
		select {
		case <-tr.peer:
		case <-time.After(overlapWindow):
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, tr
}

func withLimit(t *testing.T, n int) {
	t.Helper()
	prev := InFlightLimit()
	t.Cleanup(func() { SetInFlightLimit(prev) })
	SetInFlightLimit(n)
}

func oneMessage() []Message {
	return []Message{{Role: RoleUser, Content: "hi"}}
}

func TestInFlightLimitCapsRequestsSeenByProvider(t *testing.T) {
	for _, arm := range []struct {
		name     string
		limit    int
		wantPeak int
	}{
		{"上限 1 → 两发排队", 1, 1},
		{"上限 2 → 两发重叠", 2, 2},
		{"0 = 不限 → 两发重叠", 0, 2},
	} {
		t.Run(arm.name, func(t *testing.T) {
			srv, tr := newOverlapServer(t)
			e := openAIEngine(srv.URL, config.LLMConfig{Timeout: 30 * time.Second})
			withLimit(t, arm.limit)

			var wg sync.WaitGroup
			errs := make([]error, 2)
			for i := range errs {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, errs[i] = e.GenerateContent(context.Background(), oneMessage(), nil, nil)
				}()
			}
			wg.Wait()
			for i, err := range errs {
				if err != nil {
					t.Fatalf("call %d: %v", i, err)
				}
			}
			if got := tr.maxInFlight(); got != arm.wantPeak {
				t.Errorf("假服务端见过的峰值并发 = %d, want %d（上限 %d）", got, arm.wantPeak, arm.limit)
			}
			if got := InFlightBusy(); got != 0 {
				t.Errorf("两发都返回之后仍占着 %d 个格子，want 0（释放漏了）", got)
			}
		})
	}
}

func TestInFlightGateIsSharedByBothEngines(t *testing.T) {
	for _, arm := range []struct {
		name     string
		limit    int
		wantPeak int
	}{
		{"上限 1 → 跨引擎也只有一个在飞", 1, 1},
		{"0 = 不限 → 两个引擎各发一发", 0, 2},
	} {
		t.Run(arm.name, func(t *testing.T) {
			srv, tr := newOverlapServer(t)
			openAI := openAIEngine(srv.URL, config.LLMConfig{Timeout: 30 * time.Second})
			anthropic := anthropicEngine(srv.URL, config.LLMConfig{Timeout: 30 * time.Second})
			withLimit(t, arm.limit)

			var wg sync.WaitGroup
			errs := make([]error, 2)
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, errs[0] = openAI.GenerateContent(context.Background(), oneMessage(), nil, nil)
			}()
			go func() {
				defer wg.Done()
				_, errs[1] = anthropic.GenerateContent(context.Background(), oneMessage(), nil, nil)
			}()
			wg.Wait()
			for i, err := range errs {
				if err != nil {
					t.Fatalf("call %d: %v", i, err)
				}
			}
			if got := tr.maxInFlight(); got != arm.wantPeak {
				t.Errorf("两个引擎合计的峰值并发 = %d, want %d（上限 %d）", got, arm.wantPeak, arm.limit)
			}
		})
	}
}

type heldServer struct {
	srv       *httptest.Server
	arrived   chan struct{}
	release   chan struct{}
	hits      atomic.Int32
	once      sync.Once
	closeCall func()
}

func newHeldServer(t *testing.T) *heldServer {
	t.Helper()
	h := &heldServer{arrived: make(chan struct{}), release: make(chan struct{})}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		if h.hits.Add(1) == 1 {
			close(h.arrived)
		}
		select {
		case <-h.release:
		case <-time.After(5 * time.Second):
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, okCompletion)
	}))
	h.closeCall = func() { h.once.Do(func() { close(h.release) }) }
	t.Cleanup(func() { h.closeCall(); h.srv.Close() })
	return h
}

func (h *heldServer) releaseNow() { h.closeCall() }

func TestQueuedRequestHonoursContextWithoutTakingSlot(t *testing.T) {
	h := newHeldServer(t)
	e := openAIEngine(h.srv.URL, config.LLMConfig{Timeout: 30 * time.Second})
	withLimit(t, 1)

	firstErr := make(chan error, 1)
	go func() {
		_, err := e.GenerateContent(context.Background(), oneMessage(), nil, nil)
		firstErr <- err
	}()
	select {
	case <-h.arrived:
	case <-time.After(5 * time.Second):
		t.Fatalf("第一发没能到达假服务端")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := e.GenerateContent(ctx, oneMessage(), nil, nil)
	if err == nil {
		t.Fatalf("闸门上没有格子时第二发竟然成功了（服务端共收到 %d 发）", h.hits.Load())
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want errors.Is(context.DeadlineExceeded)", err)
	}
	if !strings.Contains(err.Error(), "in-flight") {
		t.Errorf("err = %v, want 点名是在等在飞格子 —— 否则它其实是发出去之后才被打断的", err)
	}
	if got := h.hits.Load(); got != 1 {
		t.Errorf("服务端收到 %d 发, want 1 —— 排队的那一发不该被发出去", got)
	}
	if got := InFlightBusy(); got != 1 {
		t.Errorf("第二发排队失败后占用格子数 = %d, want 1（只有第一发）", got)
	}

	h.releaseNow()
	if err := <-firstErr; err != nil {
		t.Errorf("第一发返回错误: %v", err)
	}
	if got := InFlightBusy(); got != 0 {
		t.Errorf("全部返回之后占用格子数 = %d, want 0", got)
	}
}

func TestSetInFlightLimitSameValueDoesNotResetGate(t *testing.T) {
	h := newHeldServer(t)
	e := openAIEngine(h.srv.URL, config.LLMConfig{Timeout: 30 * time.Second})
	withLimit(t, 1)

	firstErr := make(chan error, 1)
	go func() {
		_, err := e.GenerateContent(context.Background(), oneMessage(), nil, nil)
		firstErr <- err
	}()
	select {
	case <-h.arrived:
	case <-time.After(5 * time.Second):
		t.Fatalf("第一发没能到达假服务端")
	}

	SetInFlightLimit(1)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := e.GenerateContent(ctx, oneMessage(), nil, nil); err == nil {
		h.releaseNow()
		<-firstErr
		t.Fatalf("重复设置同一个上限把闸门清空了：服务端共收到 %d 发, want 1", h.hits.Load())
	}

	h.releaseNow()
	if err := <-firstErr; err != nil {
		t.Errorf("第一发返回错误: %v", err)
	}
	if got := h.hits.Load(); got != 1 {
		t.Errorf("服务端收到 %d 发, want 1", got)
	}
}

func TestLoadConfigAppliesInFlightLimit(t *testing.T) {
	for _, arm := range []struct {
		name string
		body string
		want int
	}{
		{"写了 3", "max_in_flight_requests = 3", 3},
		{"写了 0 = 不限", "max_in_flight_requests = 0", 0},
		{"没写 → 默认", "", config.DefaultMaxInFlightRequests},
	} {
		t.Run(arm.name, func(t *testing.T) {
			prev := InFlightLimit()
			t.Cleanup(func() { SetInFlightLimit(prev) })

			path := filepath.Join(t.TempDir(), "config.toml")
			text := "[llm]\nuse_provider = \"main\"\n" + arm.body + "\n\n" +
				"[llm.providers.main]\nmodel = \"m-main\"\napi_base_url = \"http://127.0.0.1:1\"\napi_key = \"k\"\n"
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatalf("write fixture: %v", err)
			}
			if _, err := LoadConfig(path); err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			if got := InFlightLimit(); got != arm.want {
				t.Errorf("配置 %q → InFlightLimit() = %d, want %d", arm.body, got, arm.want)
			}
		})
	}
}
