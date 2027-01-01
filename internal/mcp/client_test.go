package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

type chunkedWriter struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	chunk int
}

func (w *chunkedWriter) Write(p []byte) (int, error) {
	written := 0
	for written < len(p) {
		n := min(w.chunk, len(p)-written)
		w.mu.Lock()
		w.buf.Write(p[written : written+n])
		w.mu.Unlock()
		written += n
		time.Sleep(50 * time.Microsecond)
	}
	return written, nil
}

func (w *chunkedWriter) Close() error { return nil }

func (w *chunkedWriter) Bytes() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]byte(nil), w.buf.Bytes()...)
}

func TestSendJSON_ConcurrentWritesStayAtomic(t *testing.T) {
	const (
		writers = 8
		payload = 8192
	)

	w := &chunkedWriter{chunk: 512}
	c := NewMCPClient(MCPClientConfig{})
	c.stdin = w

	var wg sync.WaitGroup
	wg.Add(writers)
	for i := 0; i < writers; i++ {
		go func(i int) {
			defer wg.Done()
			if err := c.sendJSON(map[string]interface{}{
				"jsonrpc": "2.0",
				"id":      i,
				"method":  "tools/call",
				"params":  strings.Repeat("x", payload),
			}); err != nil {
				t.Errorf("sendJSON(%d): %v", i, err)
			}
		}(i)
	}
	wg.Wait()

	scanner := bufio.NewScanner(bytes.NewReader(w.Bytes()))
	scanner.Buffer(make([]byte, payload*2), 1<<20)

	seen := map[int]bool{}
	lines := 0
	for scanner.Scan() {
		lines++
		var msg struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
			Params string `json:"params"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			t.Fatalf("line %d is not valid JSON — writes interleaved: %v", lines, err)
		}
		if msg.Method != "tools/call" {
			t.Fatalf("line %d method = %q, want tools/call", lines, msg.Method)
		}
		if len(msg.Params) != payload {
			t.Fatalf("line %d params length = %d, want %d — message corrupted", lines, len(msg.Params), payload)
		}
		if seen[msg.ID] {
			t.Fatalf("duplicate id %d", msg.ID)
		}
		seen[msg.ID] = true
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scanner: %v", err)
	}
	if lines != writers {
		t.Errorf("got %d complete messages, want %d", lines, writers)
	}
}

func TestNextID_UniqueUnderConcurrency(t *testing.T) {
	c := NewMCPClient(MCPClientConfig{})

	const n = 64
	ids := make(chan int, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			ids <- int(c.nextID.Add(1))
		}()
	}
	wg.Wait()
	close(ids)

	seen := map[int]bool{}
	for id := range ids {
		if seen[id] {
			t.Fatalf("nextID handed out duplicate id %d", id)
		}
		seen[id] = true
	}
	if len(seen) != n {
		t.Errorf("got %d unique ids, want %d", len(seen), n)
	}
}
