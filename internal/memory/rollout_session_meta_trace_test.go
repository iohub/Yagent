package memory

// rollout_session_meta_trace_test.go — 设计文档 §7 #9 的闸门：SessionMeta 多了一个 trace_id。
//
// 它必须是"加了但绝不伤到存量"的那一种，所以四条各自钉一件事：
//   ① 有值 → JSON 里出现 trace_id（rollout 与 traces 两份流才能靠它对上号）；
//   ② 空值 → 整个 key 不出现在 JSON 里（遥测 off 时与改动前逐字节一致，存量断言不会红）；
//   ③ 旧文件没有这个字段 → 反序列化不报错、字段为零值（§11 风险表的"回放/恢复兼容性"）；
//   ④ 兜底路径：writer 上绑一次，两个 SessionMeta 写入点都不必各自记得传。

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

// 旧 rollout 文件（写于本字段之前）必须照旧解析成零值 —— 回放/恢复读的就地是这种文件。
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

// 兜底：writer 上绑一次 trace，WriteSessionMeta 就把它填进 SessionMeta；
// 不绑（遥测 off / 没有 span）时文件里不出现 trace_id。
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
	// 空值不能让 writer 记下任何东西（遥测 off 时 createRolloutWriter 传的就是空串）。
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
