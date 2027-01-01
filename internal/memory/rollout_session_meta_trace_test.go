package memory

//

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestSessionMeta_TraceIDMarshalsWhenSet(t *testing.T) {
	raw, err := json.Marshal(SessionMeta{
		ID:        "s1",
		SessionID: "s1",
		TraceID:   "4bf92f3577b34da6a3ce929d0e0e4736",
	})
	if err != nil {
		t.Fatalf("marshal SessionMeta: %v", err)
	}
	if !strings.Contains(string(raw), `"trace_id":"4bf92f3577b34da6a3ce929d0e0e4736"`) {
		t.Errorf("SessionMeta JSON 缺 trace_id：%s", raw)
	}
}

func TestSessionMeta_EmptyTraceIDIsOmitted(t *testing.T) {
	raw, err := json.Marshal(SessionMeta{ID: "s1", SessionID: "s1", Cwd: "/repo"})
	if err != nil {
		t.Fatalf("marshal SessionMeta: %v", err)
	}
	if strings.Contains(string(raw), "trace_id") {
		t.Errorf("空 TraceID 不该落进 JSON（存量 rollout 会因此多一个字段）：%s", raw)
	}
}

func TestSessionMeta_LegacyJSONWithoutTraceIDUnmarshals(t *testing.T) {
	legacy := `{"id":"sess-1","session_id":"sess-1","task_id":"task-1","cwd":"/repo","delegation_id":"d1"}`
	var meta SessionMeta
	if err := json.Unmarshal([]byte(legacy), &meta); err != nil {
		t.Fatalf("旧 JSON 反序列化失败：%v", err)
	}
	if meta.TraceID != "" {
		t.Errorf("旧文件没有 trace_id，不该解出值：%q", meta.TraceID)
	}
	if meta.SessionID != "sess-1" || meta.TaskID != "task-1" || meta.DelegationID != "d1" {
		t.Errorf("旧字段解错了：%+v", meta)
	}
}

func TestWriteSessionMeta_BackfillsTraceID(t *testing.T) {
	isolateHome(t)
	w, err := NewRolloutWriter("director", "task-trace", "proj-trace")
	if err != nil || !w.Enabled() {
		t.Skipf("rollout writer unavailable: %v", err)
	}
	w.SetTraceID("trace-abc123")
	if err := w.WriteSessionMeta(SessionMeta{ID: w.SessionID(), SessionID: w.SessionID()}); err != nil {
		t.Fatalf("WriteSessionMeta: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close rollout writer: %v", err)
	}
	raw, err := os.ReadFile(w.FilePath())
	if err != nil {
		t.Fatalf("read rollout file: %v", err)
	}
	if !strings.Contains(string(raw), `"trace_id":"trace-abc123"`) {
		t.Errorf("session_meta 没带上绑定的 trace_id：%s", raw)
	}
}

func TestWriteSessionMeta_NoTraceIDWhenUnbound(t *testing.T) {
	isolateHome(t)
	w, err := NewRolloutWriter("director", "task-no-trace", "proj-no-trace")
	if err != nil || !w.Enabled() {
		t.Skipf("rollout writer unavailable: %v", err)
	}
	w.SetTraceID("")
	if err := w.WriteSessionMeta(SessionMeta{ID: w.SessionID(), SessionID: w.SessionID()}); err != nil {
		t.Fatalf("WriteSessionMeta: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close rollout writer: %v", err)
	}
	raw, err := os.ReadFile(w.FilePath())
	if err != nil {
		t.Fatalf("read rollout file: %v", err)
	}
	if strings.Contains(string(raw), "trace_id") {
		t.Errorf("没绑 trace 时不该写 trace_id：%s", raw)
	}
}
