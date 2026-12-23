package llm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"yagent/internal/config"
)

// 「模型生成长工具参数」这段时间里 StreamHandler 一片正文都收不到（handler 只收
// delta.Content），界面于是长时间毫无动静 —— 看起来与卡死无法区分。OnToolArgsDelta
// 是那一窗口期唯一能拿到的信号，这里钉住两侧引擎都会按分片回调、且字节数对得上。

func TestOpenAIEngine_OnToolArgsDelta(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, sseChunks(t,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call-1","type":"function","function":{"name":"agent_exit","arguments":"{\"summary\":\"a"}}]}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"bc\"}"}}]}}]}`,
		))
	}))
	defer srv.Close()

	e := openAIEngine(srv.URL, config.LLMConfig{})

	var (
		mu      sync.Mutex
		indices []int
		total   atomic.Int64
	)
	_, err := e.GenerateContent(context.Background(), []Message{{Role: RoleUser, Content: "x"}}, nil,
		&CallOptions{
			StreamHandler: func(context.Context, []byte) error { return nil },
			OnToolArgsDelta: func(index int, deltaBytes int) {
				mu.Lock()
				indices = append(indices, index)
				mu.Unlock()
				total.Add(int64(deltaBytes))
			},
		})
	if err != nil {
		t.Fatalf("GenerateContent streaming: %v", err)
	}

	mu.Lock()
	gotIdx := append([]int(nil), indices...)
	mu.Unlock()
	if len(gotIdx) != 2 {
		t.Fatalf("回调次数 = %d, want 2（两片 arguments 各一次）", len(gotIdx))
	}
	for i, idx := range gotIdx {
		if idx != 0 {
			t.Errorf("第 %d 次回调的 index = %d, want 0", i, idx)
		}
	}
	// deltaBytes 是**这一片**的新增字节，不是累计值：两片加起来应等于完整 arguments。
	const wantArgs = `{"summary":"abc"}`
	if got := total.Load(); got != int64(len(wantArgs)) {
		t.Errorf("累计字节 = %d, want %d（deltaBytes 应是分片增量）", got, len(wantArgs))
	}
}

// nil 回调 = 关闭：老调用方（不关心进度）不该因为多了一个字段就 panic 或改变行为。
func TestOpenAIEngine_NilOnToolArgsDeltaIsHarmless(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sseChunks(t,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call-1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"a.go\"}"}}]}}]}`,
		))
	}))
	defer srv.Close()

	e := openAIEngine(srv.URL, config.LLMConfig{})
	resp, err := e.GenerateContent(context.Background(), []Message{{Role: RoleUser, Content: "x"}}, nil,
		&CallOptions{StreamHandler: func(context.Context, []byte) error { return nil }})
	if err != nil {
		t.Fatalf("GenerateContent streaming: %v", err)
	}
	if got := resp.Choices[0].ToolCalls[0].Function.Arguments; got != `{"path":"a.go"}` {
		t.Errorf("arguments = %q, want 完整 JSON（nil 回调不该影响聚合）", got)
	}
}

// Anthropic 侧的块索引不保证从 0 连续（text / thinking 块混在前面），回调要原样透传
// 实际 index，而不是"第几个 tool_call"。
func TestAnthropicStream_OnToolArgsDelta(t *testing.T) {
	e := anthropicEngine("http://127.0.0.1:1", config.LLMConfig{})
	sse := strings.Join([]string{
		"event: message_start",
		`data: {"type":"message_start","message":{"usage":{"input_tokens":10}}}`,
		"",
		"event: content_block_start",
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		"",
		"event: content_block_start",
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"tu-1","name":"agent_exit","input":{}}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"summary\":\"a"}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"bc\"}"}}`,
		"",
		"event: message_delta",
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}`,
		"",
		"event: message_stop",
		`data: {"type":"message_stop"}`,
		"",
	}, "\n")

	var (
		mu      sync.Mutex
		indices []int
		total   atomic.Int64
	)
	err := func() error {
		_, err := e.parseStreamResponse(context.Background(), strings.NewReader(sse),
			func(context.Context, []byte) error { return nil }, nil,
			func(index int, deltaBytes int) {
				mu.Lock()
				indices = append(indices, index)
				mu.Unlock()
				total.Add(int64(deltaBytes))
			})
		return err
	}()
	if err != nil {
		t.Fatalf("parseStreamResponse: %v", err)
	}

	mu.Lock()
	gotIdx := append([]int(nil), indices...)
	mu.Unlock()
	if len(gotIdx) != 2 {
		t.Fatalf("回调次数 = %d, want 2", len(gotIdx))
	}
	for i, idx := range gotIdx {
		if idx != 1 {
			t.Errorf("第 %d 次回调的 index = %d, want 1（实际块索引，不是 0）", i, idx)
		}
	}
	if got := total.Load(); got != int64(len(`{"summary":"abc"}`)) {
		t.Errorf("累计字节 = %d, want %d", got, len(`{"summary":"abc"}`))
	}
}

// 进度 goroutine 必须：只在累计 > 0 时上报、上报的是累计值、stop 会等它退出且幂等。
func TestStartToolArgsProgress(t *testing.T) {
	var (
		mu   sync.Mutex
		seen []int64
	)
	progress, stop := StartToolArgsProgress(context.Background(), 5*time.Millisecond,
		func(bytes int64, _ time.Duration) {
			mu.Lock()
			seen = append(seen, bytes)
			mu.Unlock()
		})
	defer stop()

	// 还没字节：一次都不该上报。
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	if len(seen) != 0 {
		t.Errorf("累计为 0 时上报了 %v，want 一次都不报", seen)
	}
	mu.Unlock()

	progress.Add(0, 128)
	progress.Add(0, 128)
	progress.Add(0, 0) // 空分片忽略
	if got := progress.Bytes(); got != 256 {
		t.Errorf("Bytes() = %d, want 256", got)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(seen)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	got := append([]int64(nil), seen...)
	mu.Unlock()
	if len(got) < 2 {
		t.Fatalf("上报次数 = %d, want >= 2", len(got))
	}
	for i, b := range got {
		if b != 256 {
			t.Errorf("第 %d 次上报 bytes = %d, want 256（累计值）", i, b)
		}
	}

	// stop 幂等，且必须等 goroutine 退出后才返回 —— 否则调用方没法安全复用 opts。
	stop()
	stop()
	mu.Lock()
	after := len(seen)
	mu.Unlock()
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	if len(seen) != after {
		t.Errorf("stop 之后还在上报：%d → %d", after, len(seen))
	}
	mu.Unlock()
}

// report == nil / 非正间隔 = 明确的"关掉"语义，不是配置错误：既不起 goroutine，也不 panic。
func TestStartToolArgsProgressDisabled(t *testing.T) {
	if _, stop := StartToolArgsProgress(context.Background(), time.Second, nil); stop == nil {
		t.Error("nil report 返回的 stop 是 nil，调用方 defer 会炸")
	} else {
		stop()
	}
	if _, stop := StartToolArgsProgress(context.Background(), 0, func(int64, time.Duration) {}); stop == nil {
		t.Error("非正间隔返回的 stop 是 nil")
	} else {
		stop()
	}
}

// payload 形状与 opts 的挂/摘都只有这一处：事件名复用 status_update，phase 是消费侧判据。
func TestStartToolArgsStatusUpdate(t *testing.T) {
	var (
		mu       sync.Mutex
		payloads []map[string]interface{}
	)
	opts := &CallOptions{}
	stop := StartToolArgsStatusUpdate(context.Background(), opts, 5*time.Millisecond, "Coding-Agent",
		func(payload map[string]interface{}) {
			mu.Lock()
			payloads = append(payloads, payload)
			mu.Unlock()
		})
	if opts.OnToolArgsDelta == nil {
		t.Fatal("opts.OnToolArgsDelta 没挂上：引擎的分片分不出来")
	}
	opts.OnToolArgsDelta(0, 2048)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(payloads)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	stop()
	if opts.OnToolArgsDelta != nil {
		t.Error("stop 之后 opts.OnToolArgsDelta 必须摘回 nil（opts 跨步复用）")
	}

	mu.Lock()
	got := append([]map[string]interface{}(nil), payloads...)
	mu.Unlock()
	if len(got) == 0 {
		t.Fatal("一条 status_update 都没上报")
	}
	p := got[0]
	if p["phase"] != ToolArgsProgressPhase {
		t.Errorf("phase = %v, want %q", p["phase"], ToolArgsProgressPhase)
	}
	if ToolArgsProgressEventType != "status_update" {
		t.Errorf("事件名 = %q, want status_update（复用既有协议类型）", ToolArgsProgressEventType)
	}
	if b, ok := p["bytes"].(int64); !ok || b != 2048 {
		t.Errorf("bytes = %v, want 2048", p["bytes"])
	}
	if _, ok := p["elapsed_ms"].(int64); !ok {
		t.Errorf("elapsed_ms 缺了或类型不对：%v", p["elapsed_ms"])
	}
	if p["agent"] != "Coding-Agent" {
		t.Errorf("agent = %v, want Coding-Agent", p["agent"])
	}
}

// 没有收件人（Director 的 Publisher 可以为 nil）就不该起 goroutine，也不该碰 opts。
func TestStartToolArgsStatusUpdateWithoutPublisher(t *testing.T) {
	opts := &CallOptions{}
	stop := StartToolArgsStatusUpdate(context.Background(), opts, 5*time.Millisecond, "director", nil)
	defer stop()
	if opts.OnToolArgsDelta != nil {
		t.Error("publish 为 nil 时不该挂 OnToolArgsDelta")
	}
	if stop == nil {
		t.Error("stop 不该是 nil")
	}
	if stop := StartToolArgsStatusUpdate(context.Background(), nil, time.Second, "x", func(map[string]interface{}) {}); stop == nil {
		t.Error("opts 为 nil 时返回的 stop 不该是 nil")
	} else {
		stop()
	}
}
